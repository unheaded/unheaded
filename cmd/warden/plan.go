// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"unheaded/pkg/expectations"
)

// How a row is looked at.
const (
	viaUnit      = "unit"       // systemctl show
	viaTimer     = "timer"      // systemctl show of the timer and of its service
	viaUserUnit  = "user-unit"  // the operator's user-units textfile
	viaUserTimer = "user-timer" // the same
	viaContainer = "container"  // host_state.prom
	viaLXD       = "lxd"        // the container's cgroup
	viaFile      = "file"       // stat
	viaReady     = "ready"      // GET /ready
	viaPage      = "page"       // GET the page
	viaScrape    = "scrape"     // GET /metrics
	viaRelay     = "relay"      // the syslog relay's last-seen gauge
	viaJob       = "job"        // a scheduler's own /metrics
)

// item is one row the host's warden answers for, and how.
type item struct {
	row expectations.Row
	// disposition is set for a row the warden does not look at, with why.
	disposition, why string
	via              string
	// root and rel are a file row's path, split at the root that holds it.
	root, rel string
	// uid is the account a file row says must own its file; nil when the
	// row names none.
	uid *uint32
}

// unitName is what may reach systemctl's argv: the registry's own pattern,
// held here again because this is the line where a name becomes an argument.
// A name cannot begin with a dash, and "--" stands before the first one.
var unitName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@:._-]{0,255}$`)

// buildPlan goes through the rows a host's warden answers for and refuses
// what it could not judge honestly: a row whose kind it has no evaluator
// for, a unit name that is no unit name, a file outside the roots it was
// given, an address that is not this host's. Every refusal is named, in one
// error.
func buildPlan(f *expectations.File, cfg config) ([]item, error) {
	h, ok := f.Hosts[cfg.host]
	if !ok || h.Warden == expectations.WardenNone {
		return nil, fmt.Errorf("host %q has no warden in the registry", cfg.host)
	}
	var plan []item
	var errs []error
	judged := 0
	for _, r := range f.WatchedFrom(cfg.host) {
		it := item{row: r}
		switch {
		case !r.Owed():
			it.disposition, it.why = r.State(), r.Reason()
		case !f.ForWarden(r):
			it.disposition = stateElsewhere
			for _, e := range expectations.EvaluatedBy(r.Kind) {
				if e.Where != expectations.InWarden {
					it.why = "judged in " + e.Where
					break
				}
			}
		default:
			if err := route(&it, cfg); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", r.Signal, err))
			}
			judged++
		}
		plan = append(plan, it)
	}
	if judged == 0 {
		errs = append(errs, fmt.Errorf("the registry holds no row for the warden of %s to judge: a warden that checks nothing must not look healthy", cfg.host))
	}
	return plan, errors.Join(errs...)
}

// route picks the evaluator of a row that is the warden's to judge.
func route(it *item, cfg config) error {
	r := it.row
	user := func() error {
		if cfg.userUnits == "" {
			return errors.New("a user unit is read from the operator's user-units textfile, and none is set (--user-units)")
		}
		return nil
	}
	switch r.Kind {
	case expectations.KindUnit, expectations.KindTimer:
		if !unitName.MatchString(r.Match) {
			return fmt.Errorf("match %q is not a unit name", r.Match)
		}
		// systemd fails a whole call over one bare template, and a template
		// cannot run: only an instance of it can.
		if strings.Contains(r.Match, "@.") {
			return fmt.Errorf("match %q is a template: name an instance of it", r.Match)
		}
		it.via = map[string]string{expectations.KindUnit: viaUnit, expectations.KindTimer: viaTimer}[r.Kind]
		if r.Scope == "user" {
			it.via = map[string]string{expectations.KindUnit: viaUserUnit, expectations.KindTimer: viaUserTimer}[r.Kind]
			return user()
		}
	case expectations.KindContainer:
		it.via = viaContainer
		if r.Runtime == "lxd" {
			it.via = viaLXD
			if !filepath.IsLocal("lxc.payload." + r.Match) {
				return fmt.Errorf("match %q is no container name", r.Match)
			}
		}
	case expectations.KindFile:
		it.via = viaFile
		root, rel, err := inRoots(r.Match, cfg.fileRoots)
		if err != nil {
			return err
		}
		it.root, it.rel = root, rel
		if r.Account != "" {
			uid, err := accountUID(r.Account)
			if err != nil {
				return err
			}
			it.uid = &uid
		}
	case expectations.KindReady, expectations.KindPage, expectations.KindScrape:
		it.via = map[string]string{expectations.KindReady: viaReady, expectations.KindPage: viaPage, expectations.KindScrape: viaScrape}[r.Kind]
		return localURL(r.URL, cfg)
	case expectations.KindLogSource:
		it.via = viaRelay
		if cfg.relayMetrics == "" {
			return errors.New("a relay's source is read from the relay's own /metrics, and none is set (--relay-metrics)")
		}
		return localURL(cfg.relayMetrics, cfg)
	case expectations.KindJob:
		it.via = viaJob
		return localURL(r.URL, cfg)
	default:
		return fmt.Errorf("kind %s: this warden has no evaluator for it", r.Kind)
	}
	return nil
}

// localURL refuses an address that is not this host's own: the warden asks
// its own host only. Loopback always is; any other address has to be listed.
func localURL(raw string, cfg config) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("url %q is not scheme, address, port and path", raw)
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil || u.Port() == "" {
		return fmt.Errorf("url %q does not name an IP address and a port", raw)
	}
	if !cfg.local(addr) {
		return fmt.Errorf("url %q is not on this host: %s is neither loopback nor in --local-addrs", raw, addr)
	}
	if u.Scheme == "https" && cfg.caFile == "" {
		return fmt.Errorf("url %q is https, and no deployment CA is set (--ca)", raw)
	}
	return nil
}

// accountUID is the number of an account a file row names: a number as it
// stands, a name from this host's own list of accounts. An account the host
// does not have cannot own a file on it.
func accountUID(account string) (uint32, error) {
	id := account
	if _, err := strconv.ParseUint(account, 10, 32); err != nil {
		u, err := user.Lookup(account)
		if err != nil {
			return 0, fmt.Errorf("account %q: no such account on this host", account)
		}
		id = u.Uid
	}
	n, err := strconv.ParseUint(id, 10, 32)
	if err != nil || n == 1<<32-1 {
		return 0, fmt.Errorf("account %q has no number an account can have", account)
	}
	return uint32(n), nil
}

// local reports whether an address is this host's own.
func (c config) local(addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return true
	}
	for _, a := range c.localAddrs {
		if a == addr {
			return true
		}
	}
	return false
}

// inRoots splits a path at the root that holds it, and refuses one that no
// root holds: by its words, and by where its links lead. A link must be
// relative and stay inside the root: the cycle opens the file through its
// root (os.Root), which follows no other. The registry has already refused a
// path that is relative or not clean, so one with ".." never arrives; it is
// refused here all the same.
func inRoots(path string, roots []string) (root, rel string, err error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", "", fmt.Errorf("path %q is not absolute and clean", path)
	}
	for _, r := range roots {
		if in, err := filepath.Rel(r, path); err == nil && filepath.IsLocal(in) && in != "." {
			root, rel = r, in
			break
		}
	}
	if root == "" {
		return "", "", fmt.Errorf("path %q is under none of the file roots (--file-roots)", path)
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return root, rel, nil // the root is not there, or not ours to see: the cycle says so
	}
	defer func() { _ = dir.Close() }()
	if _, err := dir.Stat(rel); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		return "", "", fmt.Errorf("path %q is, or lies behind, a link that leaves its root %s or is not relative", path, root)
	}
	return root, rel, nil
}

// splitList reads a list of a flag or a variable, separated by sep.
func splitList(s, sep string) []string {
	var out []string
	for _, p := range strings.Split(s, sep) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

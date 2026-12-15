// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/vmquery"
)

// reconcile compares the TLS links the services counted in the last day
// (unheaded_tls_handshakes_total) with what the inventory says the code
// negotiates (ADR-160, S-CNSA-NOW Step 152). The inventory is made from the
// repository, the series from what is running: they differ when a host runs
// another build than the repository's, or when a link exists that no row
// describes.

const (
	reconcileQuery   = `sum by (job, profile, version, group, verdict) (increase(unheaded_tls_handshakes_total[1d])) > 0`
	reconcileTimeout = 30 * time.Second
)

// liveLink is one kind of link a job has made.
type liveLink struct{ job, profile, version, group, verdict string }

// claims is what the inventory says of each class of link: the groups of the
// strict and browser rows, and whether outbound clients are described at all.
type claims struct {
	groups   map[string][]string
	outbound bool
}

// readClaims takes the claims out of a CBOM.
func readClaims(cbom []byte) (claims, error) {
	var doc struct {
		Components []struct {
			Properties []struct{ Name, Value string } `json:"properties"`
		} `json:"components"`
	}
	if err := json.Unmarshal(cbom, &doc); err != nil {
		return claims{}, fmt.Errorf("the inventory: %w", err)
	}
	c := claims{groups: map[string][]string{}}
	for _, comp := range doc.Components {
		p := map[string]string{}
		for _, x := range comp.Properties {
			p[strings.TrimPrefix(x.Name, "unheaded:")] = x.Value
		}
		switch {
		case p["pq-status"] == pqHybridStrict && p["owner"] == ownerFirstParty && p["kex-groups"] != "":
			class := "browser"
			if p["cnsa2"] == "yes" {
				class = "strict"
			}
			for _, g := range strings.Split(p["kex-groups"], ",") {
				if !slices.Contains(c.groups[class], g) {
					c.groups[class] = append(c.groups[class], g)
				}
			}
		case p["owner"] != ownerFirstParty && (p["pq-status"] == pqHybridOpp || p["pq-status"] == pqHybrid):
			c.outbound = true
		}
	}
	if len(c.groups["strict"]) == 0 || len(c.groups["browser"]) == 0 {
		return claims{}, errors.New("the inventory has no strict or no browser row with key-exchange groups: not a CBOM of this repository")
	}
	return c, nil
}

// expected says what the inventory has for a link like l, and whether l is
// it. Strict and browser rows are TLS 1.3 by construction.
func (c claims) expected(l liveLink) (string, bool) {
	if l.verdict == "excepted" {
		// Declared, dated and judged by the process itself: the policy file
		// of that service says so (Vector's, for logstore-writer).
		return "a dated exception", true
	}
	if l.profile == "outbound" {
		return "an outbound client row", c.outbound
	}
	groups, ok := c.groups[l.profile]
	if !ok {
		return "no row for this profile", false
	}
	return "TLS 1.3, " + strings.Join(groups, " or "), l.version == "1.3" && slices.Contains(groups, l.group)
}

// queryLinks asks a Prometheus-compatible server for the links of the last
// day.
func queryLinks(ctx context.Context, base string) ([]liveLink, error) {
	c, err := vmquery.New(base, nil)
	if err != nil {
		return nil, err
	}
	samples, err := c.Instant(ctx, reconcileQuery)
	if err != nil {
		return nil, err
	}
	var out []liveLink
	for _, s := range samples {
		l := liveLink{s.Metric["job"], s.Metric["profile"], s.Metric["version"], s.Metric["group"], s.Metric["verdict"]}
		if !reJob.MatchString(l.job) {
			return nil, fmt.Errorf("the metrics server: a link of job %q", l.job)
		}
		out = append(out, l)
	}
	return out, nil
}

// reconcile writes the report to w and returns, per job seen, how many kinds
// of link no row explains.
func reconcile(c claims, links []liveLink, w io.Writer) map[string]int {
	drift := map[string]int{}
	sort.Slice(links, func(i, j int) bool { return fmt.Sprint(links[i]) < fmt.Sprint(links[j]) })
	for _, l := range links {
		want, ok := c.expected(l)
		if _, seen := drift[l.job]; !seen {
			drift[l.job] = 0
		}
		if !ok {
			drift[l.job]++
			fmt.Fprintf(w, "DRIFT %s: a %s link with TLS %s, %s; the inventory has %s\n", l.job, l.profile, l.version, l.group, want)
		}
	}
	fmt.Fprintf(w, "%d kinds of link in %d jobs, %d not in the inventory\n", len(links), len(drift), sum(drift))
	return drift
}

func sum(m map[string]int) (n int) {
	for _, v := range m {
		n += v
	}
	return n
}

func driftText(drift map[string]int, now time.Time) string {
	var b strings.Builder
	b.WriteString("# HELP unheaded_crypto_inventory_drift Kinds of live TLS link of this service that the crypto inventory does not have\n# TYPE unheaded_crypto_inventory_drift gauge\n")
	jobs := make([]string, 0, len(drift))
	for j := range drift {
		jobs = append(jobs, j)
	}
	slices.Sort(jobs)
	for _, j := range jobs {
		fmt.Fprintf(&b, "unheaded_crypto_inventory_drift{service=%q} %d\n", j, drift[j])
	}
	b.WriteString("# HELP unheaded_crypto_inventory_checked_seconds When the live links were last compared with the inventory, as Unix time\n# TYPE unheaded_crypto_inventory_checked_seconds gauge\n")
	b.WriteString("unheaded_crypto_inventory_checked_seconds " + strconv.FormatInt(now.Unix(), 10) + "\n")
	return b.String()
}

// cmdReconcile exits 0 when every live link is in the inventory, 1 on drift,
// 2 when it could not tell; then nothing is written, so the last answer grows
// old instead of reading as "no drift".
func cmdReconcile(cbomPath, prom, out string, stdout, stderr io.Writer) int {
	bad := func(err error) int {
		fmt.Fprintln(stderr, "reconcile:", err)
		return 2
	}
	cbom, err := readNamed(cbomPath)
	if err != nil {
		return bad(err)
	}
	c, err := readClaims(cbom)
	if err != nil {
		return bad(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), reconcileTimeout)
	defer cancel()
	links, err := queryLinks(ctx, prom)
	if err != nil {
		return bad(err)
	}
	if len(links) == 0 {
		return bad(errors.New("the metrics server has no TLS link of the last day: nothing to compare"))
	}
	drift := reconcile(c, links, stdout)
	if out != "" {
		if err := replaceFile(out, driftText(drift, time.Now())); err != nil {
			return bad(err)
		}
	}
	if sum(drift) > 0 {
		return 1
	}
	return 0
}

// readNamed reads the file at path, opened inside its own directory.
func readNamed(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }() // read-only
	return root.ReadFile(filepath.Base(path))
}

// replaceFile writes a textfile through one beside it, inside its directory,
// so huginn never reads half of it.
func replaceFile(path, text string) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(path)
	// One daily oneshot writes it, so a fixed name is enough; a run that died
	// leaves one file, which the next replaces.
	tmp := "." + name + ".new"
	if err := root.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	err = errors.Join(err, f.Chmod(0o644), f.Close()) // huginn reads it as its own user
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

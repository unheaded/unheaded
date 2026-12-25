// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const maxConfig = 64 << 10

var (
	nameRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`) // an nft identifier with room for a prefix
	rateRE  = regexp.MustCompile(`^[1-9][0-9]{0,5}/(second|minute|hour)$`)
	ifaceRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}$`)
	// A login name as useradd takes it; nft looks it up when the table loads.
	accountRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

const maxAccounts = 16

// Flow is a protocol, its ports and, outbound, where to.
type Flow struct {
	Proto string   `yaml:"proto"` // tcp, udp or icmp (both ICMPs)
	Ports []int    `yaml:"ports"`
	To    []string `yaml:"to"` // addresses or prefixes; none means any
	// Accounts, outbound only: the flow counts only when a socket of one of
	// them starts it (nft meta skuid). None means any account.
	Accounts []string `yaml:"accounts"`
}

// Peer is an expected neighbour.
type Peer struct {
	Name    string `yaml:"name"`
	Address string `yaml:"address"`
	In      []Flow `yaml:"in"` // what it may start flows to
}

// Profile is a standing outbound flow.
type Profile struct {
	Name string `yaml:"name"`
	Out  []Flow `yaml:"out"`
}

// Window is an outbound flow allowed for a while.
type Window struct {
	Name    string        `yaml:"name"`
	Default time.Duration `yaml:"default"`
	Max     time.Duration `yaml:"max"`
	OpenOn  []string      `yaml:"open_on"`
	// Accounts whose flows the open window allows; none means any account.
	Accounts []string `yaml:"accounts"`
	Out      []Flow   `yaml:"out"`
}

// Config is /etc/unheaded/watch.yaml.
type Config struct {
	Mode    string        `yaml:"mode"`
	Every   time.Duration `yaml:"every"`
	LogRate string        `yaml:"log_rate"`
	// LogAllowed logs each new flow a profile or a window allows, with its
	// account (indicators to look back on). Peers and established flows are
	// counted only.
	LogAllowed bool      `yaml:"log_allowed"`
	Textfile   string    `yaml:"textfile"`
	Interfaces []string  `yaml:"interfaces"`
	Peers      []Peer    `yaml:"peers"`
	Profiles   []Profile `yaml:"profiles"`
	Windows    []Window  `yaml:"windows"`
}

func defaults() Config {
	tcp := []int{22, 179, 16671, 16699, 17000, 18000, 18001, 19001, 19002, 19003, 19012, 19100, 19120, 19150, 20000, 20001, 9100, 9110}
	resolvers := []string{"10.10.20.252", "1.1.1.1", "8.8.8.8"}
	canonical := []string{"185.125.188.0/22", "91.189.88.0/21", "2001:67c:1360::/48", "2001:67c:1560::/46", "2620:2d:4000::/44"}
	return Config{
		Mode: "learn", Every: 10 * time.Second, LogRate: "10/minute", LogAllowed: true, Textfile: "/var/lib/unheaded/textfile/watch.prom", Interfaces: []string{},
		Peers: []Peer{
			{Name: "west-p2p", Address: "192.168.13.2", In: []Flow{{Proto: "tcp", Ports: tcp}, {Proto: "udp", Ports: []int{3784, 4784, 51820}}, {Proto: "icmp"}}},
			{Name: "west-wg", Address: "fd00:dead:beef::1", In: []Flow{{Proto: "tcp", Ports: tcp}, {Proto: "udp", Ports: []int{3784, 4784}}, {Proto: "icmp"}}},
			{Name: "link-local", Address: "fe80::/10", In: []Flow{{Proto: "tcp", Ports: []int{179}}, {Proto: "udp", Ports: []int{3784}}, {Proto: "icmp"}}},
		},
		Profiles: []Profile{
			{Name: "dns", Out: []Flow{{Proto: "udp", Ports: []int{53}, To: resolvers}, {Proto: "tcp", Ports: []int{53}, To: resolvers}}},
			{Name: "ntp", Out: []Flow{{Proto: "udp", Ports: []int{123}}, {Proto: "tcp", Ports: []int{4460}}}},
			{Name: "neighbors", Out: []Flow{{Proto: "icmp", To: []string{"ff02::/16"}}}},
			// The KEV poller's own account (ADR-055); CISA's CDN moves.
			{Name: "kev", Out: []Flow{{Proto: "tcp", Ports: []int{443}, Accounts: []string{"unheaded-kev-poller"}}}},
			// Canonical's own networks (AS41231, RIPE, 2026-11-26): the release
			// check at login, apt's metadata.
			{Name: "canonical", Out: []Flow{{Proto: "tcp", Ports: []int{80, 443}, To: canonical}}},
		},
		Windows: []Window{
			// Stevie 2026-11-26 (R5): apt's own account, 10 minutes.
			{Name: "apt", Default: 10 * time.Minute, Max: 2 * time.Hour, OpenOn: []string{"apt"}, Accounts: []string{"_apt"},
				Out: []Flow{{Proto: "tcp", Ports: []int{80, 443}}, {Proto: "tcp", Ports: []int{18888}, To: []string{"192.168.13.2"}}}},
			{Name: "fwupd", Default: 15 * time.Minute, Max: time.Hour, Out: []Flow{{Proto: "tcp", Ports: []int{443}}}},
		},
	}
}

// Load reads and checks a configuration file.
func Load(path string) (Config, error) {
	f, err := os.Open(path) // #nosec G304 G703 -- the operator names the file
	if err != nil {
		return Config{}, err
	}
	defer func() { _ = f.Close() }()
	c, err := parseConfig(f)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func parseConfig(r io.Reader) (Config, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxConfig+1))
	if err != nil {
		return Config{}, err
	}
	if len(b) > maxConfig {
		return Config{}, fmt.Errorf("larger than %d bytes", maxConfig)
	}
	c := defaults()
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, err
	}
	var more yaml.Node
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("more than one document")
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// prefix reads an address or a prefix without host bits.
func prefix(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p != p.Masked() || p.Addr().Is4In6() {
		return netip.Prefix{}, fmt.Errorf("%q is not an address or a prefix", s)
	}
	return p, nil
}

func checkAccounts(where string, as []string) error {
	if len(as) > maxAccounts {
		return fmt.Errorf("%s: more than %d accounts", where, maxAccounts)
	}
	seen := map[string]bool{}
	for _, a := range as {
		if !accountRE.MatchString(a) || seen[a] {
			return fmt.Errorf("%s: account %q is not a login name, or given twice", where, a)
		}
		seen[a] = true
	}
	return nil
}

func checkFlows(where string, fl []Flow, icmp, to bool) error {
	if len(fl) > 64 {
		return fmt.Errorf("%s: more than 64 entries", where)
	}
	for i, f := range fl {
		w := fmt.Sprintf("%s[%d]", where, i)
		switch f.Proto {
		case "tcp", "udp":
			if len(f.Ports) == 0 || len(f.Ports) > 64 {
				return fmt.Errorf("%s: 1 to 64 ports are needed", w)
			}
		case "icmp":
			if !icmp {
				return fmt.Errorf("%s: icmp is not possible here", w)
			}
			if len(f.Ports) != 0 {
				return fmt.Errorf("%s: icmp has no ports", w)
			}
		default:
			return fmt.Errorf("%s: proto %q is not tcp, udp or icmp", w, f.Proto)
		}
		seen := map[int]bool{}
		for _, p := range f.Ports {
			if p < 1 || p > 65535 || seen[p] {
				return fmt.Errorf("%s: port %d is outside 1..65535 or given twice", w, p)
			}
			seen[p] = true
		}
		if !to && len(f.To) > 0 {
			return fmt.Errorf("%s: to is only for outbound flows", w)
		}
		if !to && len(f.Accounts) > 0 {
			return fmt.Errorf("%s: accounts are only for outbound flows", w)
		}
		if err := checkAccounts(w+".accounts", f.Accounts); err != nil {
			return err
		}
		for _, s := range f.To {
			if _, err := prefix(s); err != nil {
				return fmt.Errorf("%s: to: %w", w, err)
			}
		}
	}
	return nil
}

func (c Config) validate() error {
	switch {
	case c.Mode != "learn" && c.Mode != "alert":
		return fmt.Errorf("mode: %q is not learn or alert", c.Mode)
	case c.Every < 2*time.Second || c.Every > 5*time.Minute:
		return fmt.Errorf("every: %v is outside 2s..5m", c.Every)
	case !rateRE.MatchString(c.LogRate):
		return fmt.Errorf("log_rate: %q is not a number per second, minute or hour", c.LogRate)
	case !filepath.IsAbs(c.Textfile) || filepath.Ext(c.Textfile) != ".prom":
		return fmt.Errorf("textfile: %q is not an absolute .prom path", c.Textfile)
	case len(c.Interfaces) > 32 || len(c.Peers) > 64 || len(c.Profiles) > 64 || len(c.Windows) > 32:
		return errors.New("too many entries")
	}
	ifs := map[string]bool{}
	for _, i := range c.Interfaces {
		if !ifaceRE.MatchString(i) || ifs[i] {
			return fmt.Errorf("interfaces: %q is not a name, or given twice", i)
		}
		ifs[i] = true
	}
	names := map[string]bool{}
	name := func(where, n string) error {
		if !nameRE.MatchString(n) {
			return fmt.Errorf("%s: name %q must match %s", where, n, nameRE)
		}
		if names[n] {
			return fmt.Errorf("%s: the name is taken", where+" "+n)
		}
		names[n] = true
		return nil
	}
	for i, p := range c.Peers {
		where := fmt.Sprintf("peers[%d]", i)
		if err := name(where, p.Name); err != nil {
			return err
		}
		pf, err := prefix(p.Address)
		if err != nil || pf.Bits() == 0 {
			return fmt.Errorf("%s: address %q is not an address or a prefix, or is everyone", where, p.Address)
		}
		if err := checkFlows(where+".in", p.In, true, false); err != nil {
			return err
		}
	}
	names = map[string]bool{}
	for i, p := range c.Profiles {
		where := fmt.Sprintf("profiles[%d]", i)
		if err := name(where, p.Name); err != nil {
			return err
		}
		if len(p.Out) == 0 {
			return fmt.Errorf("%s: no flows", where)
		}
		if err := checkFlows(where+".out", p.Out, true, true); err != nil {
			return err
		}
	}
	for i, w := range c.Windows {
		where := fmt.Sprintf("windows[%d]", i)
		if err := name(where, w.Name); err != nil {
			return err
		}
		if w.Default < time.Second || w.Default > w.Max || w.Max > 24*time.Hour {
			return fmt.Errorf("%s: want 1s <= default <= max <= 24h", where)
		}
		for _, o := range w.OpenOn {
			if o != "apt" {
				return fmt.Errorf("%s: open_on: %q is not apt", where, o)
			}
		}
		if len(w.Out) == 0 {
			return fmt.Errorf("%s: no flows", where)
		}
		if err := checkFlows(where+".out", w.Out, false, true); err != nil {
			return err
		}
		for j, f := range w.Out {
			if len(f.Accounts) > 0 {
				return fmt.Errorf("%s.out[%d]: a window's accounts are the window's, not a flow's", where, j)
			}
		}
		if err := checkAccounts(where+".accounts", w.Accounts); err != nil {
			return err
		}
	}
	return nil
}

// loadDecoys reads the enabled decoys' ports from the honeypot's file. Only
// what is needed here is read; `honeypot check` judges the rest.
func loadDecoys(path string) ([]int, error) {
	f, err := os.Open(path) // #nosec G304 G703 -- the operator names the file
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxConfig+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxConfig {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, maxConfig)
	}
	var hp struct {
		Decoys *[]struct {
			Port    int   `yaml:"port"`
			Enabled *bool `yaml:"enabled"`
		} `yaml:"decoys"`
	}
	if err := yaml.Unmarshal(b, &hp); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// No decoys key: the honeypot runs its own defaults, which this cannot
	// see. A list, even empty or all off (ADR-154 D3), says exactly which.
	if hp.Decoys == nil {
		return nil, fmt.Errorf("%s: no decoys key; the honeypot's defaults must be written out for the watch to know them", path)
	}
	out := []int{}
	for _, d := range *hp.Decoys {
		if d.Port < 1 || d.Port > 65535 {
			return nil, fmt.Errorf("%s: port %d", path, d.Port)
		}
		if d.Enabled == nil || *d.Enabled {
			out = append(out, d.Port)
		}
	}
	return out, nil
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"net/netip"
	"os/user"
	"slices"
	"sort"
	"strings"
)

// hasAccount says whether a login name exists on this host. nft refuses a
// whole table that names an unknown account, so a rule whose accounts are all
// missing is left out instead: its flows stay unexpected (fails closed), and
// the rest of the watch still loads. Tests replace it.
var hasAccount = func(name string) bool {
	_, err := user.Lookup(name)
	return err == nil
}

// present keeps the accounts this host has; ok is false when some were named
// and none is here.
func present(as []string) (kept []string, ok bool) {
	for _, a := range as {
		if hasAccount(a) {
			kept = append(kept, a)
		}
	}
	return kept, len(as) == 0 || len(kept) > 0
}

const table = "unheaded_watch"

// The fixed classes; profiles and windows add their own.
var fixed = []string{"established_in", "established_out", "invalid_in", "invalid_out", "decoy_in", "peer_in", "peer_out", "probe_in", "unexpected_in", "unexpected_out"}

// counterNames lists every counter of the table.
func counterNames(c Config) []string {
	out := slices.Clone(fixed)
	for _, p := range c.Profiles {
		out = append(out, "profile_"+p.Name+"_out")
	}
	for _, w := range c.Windows {
		out = append(out, "window_"+w.Name+"_out")
	}
	return out
}

// classOf turns a counter's name into the class and direction labels.
func classOf(counter string) (class, dir string, ok bool) {
	i := strings.LastIndexByte(counter, '_')
	if i < 0 {
		return "", "", false
	}
	class, dir = counter[:i], counter[i+1:]
	if dir != "in" && dir != "out" {
		return "", "", false
	}
	for _, p := range []string{"profile", "window"} {
		if n, found := strings.CutPrefix(class, p+"_"); found && nameRE.MatchString(n) {
			return p + ":" + n, dir, true
		}
	}
	if slices.Contains(fixed, counter) {
		if class == "unexpected" || class == "probe" {
			class = counter // unexpected_in and unexpected_out page: say which
		}
		return class, dir, true
	}
	return "", "", false
}

// render makes the watch's nft table. Every rule counts, logs or returns;
// none decides what happens to a packet (T11, TestRenderGolden).
func render(c Config, decoys []int) string {
	var b strings.Builder
	b.WriteString("# Made by `unheaded-watch render` (ADR-153). Do not edit.\n")
	fmt.Fprintf(&b, "table inet %s\ndelete table inet %s\ntable inet %s {\n", table, table, table)
	for _, n := range counterNames(c) {
		fmt.Fprintf(&b, "\tcounter %s {\n\t}\n", n)
	}
	for _, w := range c.Windows {
		for _, f := range []struct{ suffix, typ string }{{"v4", "ipv4_addr"}, {"v6", "ipv6_addr"}} {
			fmt.Fprintf(&b, "\tset window_%s_%s {\n\t\ttype %s . inet_proto . inet_service\n\t\tflags interval,timeout\n\t}\n", w.Name, f.suffix, f.typ)
		}
	}

	// count ends a packet's walk through the chain.
	count := func(match, counter string) {
		fmt.Fprintf(&b, "\t\t%scounter name %s return\n", match, counter)
	}
	logged := func(match, counter, flags string) {
		fmt.Fprintf(&b, "\t\t%slimit rate %s log prefix \"unheaded-watch: %s \"%s\n", match, c.LogRate, counter, flags)
		count(match, counter)
	}
	noticed := func(match, counter string) { logged(match, counter, "") }
	// Outbound, the kernel can say which account's socket started the flow.
	allowed := func(match, counter string) {
		if c.LogAllowed {
			logged(match, counter, " flags skuid")
			return
		}
		count(match, counter)
	}
	open := func(name, dir string) {
		fmt.Fprintf(&b, "\tchain %s {\n\t\ttype filter hook %s priority filter + 10; policy accept;\n", name, name)
		key := map[string]string{"in": "iif", "out": "oif"}[dir]
		if len(c.Interfaces) > 0 {
			fmt.Fprintf(&b, "\t\t%sname != { %s } return\n", key, quoted(c.Interfaces))
		} else {
			fmt.Fprintf(&b, "\t\t%s \"lo\" return\n", key)
		}
		count("ct state established,related ", "established_"+dir)
		count("ct state invalid ", "invalid_"+dir)
	}

	open("input", "in")
	if len(decoys) > 0 {
		ds := slices.Clone(decoys)
		sort.Ints(ds)
		// The port asked for: the honeypot's redirect has already happened.
		count("meta l4proto tcp ct original proto-dst "+set(ds)+" ", "decoy_in")
	}
	for _, p := range c.Peers {
		for _, f := range p.In {
			count(addr("saddr", p.Address)+flow(f), "peer_in")
		}
	}
	for _, p := range c.Peers {
		noticed(addr("saddr", p.Address), "probe_in")
	}
	noticed("", "unexpected_in")
	b.WriteString("\t}\n")

	open("output", "out")
	for _, p := range c.Peers {
		count(addr("daddr", p.Address), "peer_out")
	}
	for _, p := range c.Profiles {
		for _, f := range p.Out {
			as, ok := present(f.Accounts)
			if !ok {
				fmt.Fprintf(&b, "\t\t# profile %s: none of %v is on this host; left out\n", p.Name, f.Accounts)
				continue
			}
			for _, to := range dests(f.To) {
				allowed(accounts(as)+to+flow(f), "profile_"+p.Name+"_out")
			}
		}
	}
	for _, w := range c.Windows {
		as, ok := present(w.Accounts)
		if !ok {
			fmt.Fprintf(&b, "\t\t# window %s: none of %v is on this host; left out\n", w.Name, w.Accounts)
			continue
		}
		allowed(accounts(as)+"ip daddr . meta l4proto . th dport @window_"+w.Name+"_v4 ", "window_"+w.Name+"_out")
		allowed(accounts(as)+"ip6 daddr . meta l4proto . th dport @window_"+w.Name+"_v6 ", "window_"+w.Name+"_out")
	}
	logged("", "unexpected_out", " flags skuid")
	b.WriteString("\t}\n}\n")
	return b.String()
}

// accounts matches the account of the socket that starts the flow; checked
// names only (accountRE), which nft looks up when it loads the table.
func accounts(as []string) string {
	if len(as) == 0 {
		return ""
	}
	return "meta skuid { " + quoted(as) + " } "
}

func quoted(v []string) string {
	q := make([]string, len(v))
	for i, s := range v {
		q[i] = `"` + s + `"`
	}
	return strings.Join(q, ", ")
}

func set(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = fmt.Sprint(n)
	}
	return "{ " + strings.Join(s, ", ") + " }"
}

// addr matches one checked address or prefix.
func addr(field, s string) string {
	p, err := prefix(s)
	if err != nil {
		panic(err) // validate refused it already
	}
	if p.Addr().Is4() {
		return "ip " + field + " " + text(p) + " "
	}
	return "ip6 " + field + " " + text(p) + " "
}

func text(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}

// dests gives one match per address family in to; one empty match for any.
func dests(to []string) []string {
	if len(to) == 0 {
		return []string{""}
	}
	var out []string
	for _, s := range to {
		out = append(out, addr("daddr", s))
	}
	return out
}

func flow(f Flow) string {
	if f.Proto == "icmp" {
		return "meta l4proto { icmp, ipv6-icmp } "
	}
	ps := slices.Clone(f.Ports)
	sort.Ints(ps)
	return f.Proto + " dport " + set(ps) + " "
}

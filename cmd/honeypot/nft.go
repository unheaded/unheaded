// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

// account is the only process owner the table names.
const account = "unheaded-honeypot"

// renderNft makes the honeypot's nft table: the redirects of decoy ports
// below 1024, the per-address rate of new connections to decoy ports, and
// the drop of every connection the honeypot's account would start itself.
// Names and numbers come from the checked configuration only.
func renderNft(c Config) string {
	var b strings.Builder
	var low, bound []int
	for _, d := range c.active() {
		bound = append(bound, c.bindPort(d.Port))
		if d.Port < 1024 {
			low = append(low, d.Port)
		}
	}
	sort.Ints(low)
	sort.Ints(bound)
	b.WriteString("# Made by `honeypot render-nft` (ADR-153). Do not edit.\n")
	b.WriteString("table inet unheaded_honeypot\ndelete table inet unheaded_honeypot\ntable inet unheaded_honeypot {\n")
	if len(bound) > 0 {
		fmt.Fprintf(&b, "\tset decoy_ports {\n\t\ttype inet_service\n\t\telements = { %s }\n\t}\n", ints(bound))
		for _, f := range []struct{ name, typ string }{{"rate4", "ipv4_addr"}, {"rate6", "ipv6_addr"}} {
			fmt.Fprintf(&b, "\tset %s {\n\t\ttype %s\n\t\tsize 4096\n\t\tflags dynamic,timeout\n\t\ttimeout 1m\n\t}\n", f.name, f.typ)
		}
	}
	if len(low) > 0 {
		b.WriteString("\tchain prerouting {\n\t\ttype nat hook prerouting priority dstnat; policy accept;\n")
		for _, to := range matches(c.Listen) {
			for _, p := range low {
				fmt.Fprintf(&b, "\t\t%stcp dport %d redirect to :%d\n", to, p, c.bindPort(p))
			}
		}
		b.WriteString("\t}\n")
	}
	if len(bound) > 0 {
		// After the redirect, so the ports are the bound ones.
		b.WriteString("\tchain input {\n\t\ttype filter hook input priority filter; policy accept;\n")
		for _, f := range []struct{ set, key string }{{"rate4", "ip saddr"}, {"rate6", "ip6 saddr"}} {
			fmt.Fprintf(&b, "\t\ttcp dport @decoy_ports ct state new update @%s { %s limit rate over %d/second burst %d packets } counter drop\n",
				f.set, f.key, c.Limits.NewConnsPerSecond, c.Limits.NewConnsPerSecond)
		}
		b.WriteString("\t}\n")
	}
	fmt.Fprintf(&b, "\tchain output {\n\t\ttype filter hook output priority filter; policy accept;\n\t\tmeta skuid %q ct state new counter drop\n\t}\n}\n", account)
	return b.String()
}

// matches gives one destination match per family for the listen addresses. When
// the decoys listen everywhere it is every address of this host, and only
// those: the chain also sees what the host forwards, and a container's or a
// guest's way to port 80 elsewhere is no touch of a decoy.
func matches(listen []string) []string {
	var v4, v6 []string
	for _, s := range listen {
		a, err := netip.ParseAddr(s)
		if err != nil {
			continue // validate refused it already
		}
		if a = a.Unmap(); a.Is4() {
			v4 = append(v4, a.String())
		} else {
			v6 = append(v6, a.String())
		}
	}
	if len(v4)+len(v6) == 0 {
		return []string{"fib daddr type local "}
	}
	var out []string
	if len(v4) > 0 {
		out = append(out, "ip daddr { "+strings.Join(v4, ", ")+" } ")
	}
	if len(v6) > 0 {
		out = append(out, "ip6 daddr { "+strings.Join(v6, ", ")+" } ")
	}
	return out
}

func ints(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = fmt.Sprint(n)
	}
	return strings.Join(s, ", ")
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// A persona's network (ADR-154 P3): a namespace hp-<name> holding its
// address, reached from the host over a veth (routed) or a macvlan/ipvlan on
// the host's LAN (host_subnet), with an nft table that lets no new flow out.
// `persona-net render` prints the steps; `up` and `down` run them as root,
// each an argv for ip, sysctl or nft, never through a shell.

const (
	ipBin     = "/usr/sbin/ip"
	nftBin    = "/usr/sbin/nft"
	sysctlBin = "/usr/sbin/sysctl"
	hopV4     = "169.254.13.1" // the host side of every routed persona's veth
	hopV6     = "fe80::1"
)

// step is one program run.
type step struct {
	argv      []string
	stdin     string
	ignoreErr bool // down: what is already gone is fine
}

func (s step) String() string {
	out := strings.Join(s.argv, " ")
	if s.stdin != "" {
		out += " < egress.nft"
	}
	return out
}

// hostNet is what host_subnet mode needs from the host's own LAN.
type hostNet struct {
	prefix4, prefix6   int
	gateway4, gateway6 netip.Addr
	wireless           bool
}

// linkName is a persona's interface name: short enough for the kernel
// (IFNAMSIZ), stable, and unlike any other persona's.
func linkName(name string, side byte) string {
	h := sha256.Sum256([]byte(name))
	return "hp" + hex.EncodeToString(h[:4]) + string(side)
}

func nsName(name string) string { return "hp-" + name }

func egressTable() string {
	return `table inet hp-egress {
	chain out {
		type filter hook output priority 0; policy drop;
		ct state established,related accept
		oifname "lo" accept
		icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert, nd-router-solicit } accept
	}
}
`
}

func findPersona(c Config, name string) (Persona, Addrs, error) {
	addrs, err := c.PersonaNet.Assign(c.Personas)
	if err != nil {
		return Persona{}, Addrs{}, err
	}
	for _, p := range c.Personas {
		if p.Name == name {
			if !p.on() {
				return Persona{}, Addrs{}, fmt.Errorf("persona %s is switched off", name)
			}
			return p, addrs[name], nil
		}
	}
	return Persona{}, Addrs{}, fmt.Errorf("no persona named %q", name)
}

func ipc(args ...string) step { return step{argv: append([]string{ipBin}, args...)} }

func renderUp(c Config, name string, h hostNet) ([]step, error) {
	_, a, err := findPersona(c, name)
	if err != nil {
		return nil, err
	}
	ns, hl, nl := nsName(name), linkName(name, 'h'), linkName(name, 'n')
	s := []step{ipc("netns", "add", ns)}
	switch c.PersonaNet.Mode {
	case netRouted:
		s = append(s,
			ipc("link", "add", hl, "type", "veth", "peer", "name", nl, "netns", ns),
			ipc("link", "set", hl, "up"),
			// The host forwards the persona's replies; forwarding stays off
			// on every other interface but the uplink, which the host sets
			// itself (wiki/Tripwire.md).
			step{argv: []string{sysctlBin, "-qw", "net.ipv4.conf." + hl + ".forwarding=1"}},
			ipc("addr", "add", hopV4+"/32", "dev", hl),
			ipc("route", "add", a.V4.String()+"/32", "dev", hl),
			ipc("-n", ns, "link", "set", "lo", "up"),
			ipc("-n", ns, "link", "set", nl, "up"),
			ipc("-n", ns, "addr", "add", a.V4.String()+"/32", "dev", nl),
			ipc("-n", ns, "route", "add", hopV4, "dev", nl),
			ipc("-n", ns, "route", "add", "default", "via", hopV4, "dev", nl))
		if a.V6.IsValid() {
			s = append(s,
				ipc("-6", "addr", "add", hopV6+"/64", "dev", hl, "nodad"),
				ipc("-6", "route", "add", a.V6.String()+"/128", "dev", hl),
				ipc("-n", ns, "-6", "addr", "add", a.V6.String()+"/128", "dev", nl, "nodad"),
				ipc("-n", ns, "-6", "route", "add", "default", "via", hopV6, "dev", nl))
		}
	case netSubnet:
		if h.prefix4 == 0 || !h.gateway4.IsValid() {
			return nil, fmt.Errorf("persona_net: %s has no IPv4 prefix and default gateway to share", c.PersonaNet.Parent)
		}
		kind := []string{"macvlan", "mode", "bridge"}
		if h.wireless { // one MAC per Wi-Fi station: ipvlan shares the parent's
			kind = []string{"ipvlan", "mode", "l2"}
		}
		s = append(s,
			ipc(append([]string{"link", "add", nl, "link", c.PersonaNet.Parent, "type"}, kind...)...),
			ipc("link", "set", nl, "netns", ns),
			ipc("-n", ns, "link", "set", "lo", "up"),
			ipc("-n", ns, "link", "set", nl, "up"),
			ipc("-n", ns, "addr", "add", a.V4.String()+"/"+strconv.Itoa(h.prefix4), "dev", nl),
			ipc("-n", ns, "route", "add", "default", "via", h.gateway4.String(), "dev", nl))
		if a.V6.IsValid() {
			if h.prefix6 == 0 || !h.gateway6.IsValid() {
				return nil, fmt.Errorf("persona_net: %s has no IPv6 prefix and gateway; set v6: \"\" or give the LAN one", c.PersonaNet.Parent)
			}
			s = append(s,
				ipc("-n", ns, "-6", "addr", "add", a.V6.String()+"/"+strconv.Itoa(h.prefix6), "dev", nl, "nodad"),
				ipc("-n", ns, "-6", "route", "add", "default", "via", h.gateway6.String(), "dev", nl))
		}
	}
	return append(s,
		ipc("netns", "exec", ns, sysctlBin, "-qw", "net.ipv4.ip_unprivileged_port_start=0"),
		step{argv: []string{ipBin, "netns", "exec", ns, nftBin, "-f", "/dev/stdin"}, stdin: egressTable()}), nil
}

// renderDown takes away what an up left, whatever the configuration says of
// the persona now: one that is switched off or gone from the file still has
// its namespace. The routes go with the link; they are named where they are
// known.
func renderDown(c Config, name string, _ hostNet) ([]step, error) {
	if !personaNameRE.MatchString(name) {
		return nil, fmt.Errorf("%q is not a persona's name", name)
	}
	addrs, err := c.PersonaNet.Assign(c.Personas)
	if err != nil {
		return nil, err
	}
	a := addrs[name]
	ns, hl := nsName(name), linkName(name, 'h')
	var s []step
	if c.PersonaNet.Mode == netRouted {
		if a.V4.IsValid() {
			s = append(s, ipc("route", "del", a.V4.String()+"/32", "dev", hl))
		}
		if a.V6.IsValid() {
			s = append(s, ipc("-6", "route", "del", a.V6.String()+"/128", "dev", hl))
		}
		s = append(s, ipc("link", "del", hl))
	}
	s = append(s, ipc("netns", "del", ns)) // takes the persona's link and its table with it
	for i := range s {
		s[i].ignoreErr = true
	}
	return s, nil
}

// runSteps runs the steps in order and stops at the first failure that
// counts; the caller undoes what was done.
func runSteps(steps []step, w io.Writer) error {
	for _, s := range steps {
		cmd := exec.Command(s.argv[0], s.argv[1:]...) // #nosec G204 -- argv rendered from checked names and addresses, no shell
		cmd.Stdout, cmd.Stderr = w, w
		if s.stdin != "" {
			cmd.Stdin = strings.NewReader(s.stdin)
		}
		if err := cmd.Run(); err != nil && !s.ignoreErr {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

// discoverHostNet reads the parent interface's prefix and default gateway,
// and whether it is Wi-Fi, for host_subnet mode.
func discoverHostNet(parent string) (hostNet, error) {
	var h hostNet
	if _, err := os.Stat("/sys/class/net/" + parent + "/wireless"); err == nil {
		h.wireless = true
	}
	type addrInfo struct {
		Family    string `json:"family"`
		Local     string `json:"local"`
		Prefixlen int    `json:"prefixlen"`
		Scope     string `json:"scope"`
	}
	var ifs []struct {
		AddrInfo []addrInfo `json:"addr_info"`
	}
	out, err := exec.Command(ipBin, "-j", "addr", "show", "dev", parent).Output() // #nosec G204 -- parent matches ifNameRE
	if err != nil {
		return h, fmt.Errorf("%s: %w", parent, err)
	}
	if err := json.Unmarshal(out, &ifs); err != nil || len(ifs) != 1 {
		return h, fmt.Errorf("%s: cannot read its addresses", parent)
	}
	for _, a := range ifs[0].AddrInfo {
		switch {
		case a.Family == "inet" && h.prefix4 == 0:
			h.prefix4 = a.Prefixlen
		case a.Family == "inet6" && a.Scope == "global" && h.prefix6 == 0:
			h.prefix6 = a.Prefixlen
		}
	}
	for fam, gw := range map[string]*netip.Addr{"-4": &h.gateway4, "-6": &h.gateway6} {
		var routes []struct {
			Gateway string `json:"gateway"`
		}
		out, err := exec.Command(ipBin, "-j", fam, "route", "show", "default", "dev", parent).Output() // #nosec G204 -- fixed words and a checked name
		if err != nil || json.Unmarshal(out, &routes) != nil {
			continue
		}
		for _, r := range routes {
			if a, err := netip.ParseAddr(r.Gateway); err == nil {
				*gw = a
				break
			}
		}
	}
	if h.prefix4 == 0 || !h.gateway4.IsValid() {
		return h, errors.New(parent + ": no IPv4 address or default gateway on it")
	}
	return h, nil
}

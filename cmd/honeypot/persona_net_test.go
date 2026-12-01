// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/netip"
	"os"
	"regexp"
	"strings"
	"testing"
)

func netPlan(t *testing.T, src, name string, h hostNet) (up, down []step) {
	t.Helper()
	c, err := parseConfig(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	up, err = renderUp(c, name, h)
	if err != nil {
		t.Fatal(err)
	}
	down, err = renderDown(c, name, h)
	if err != nil {
		t.Fatal(err)
	}
	return up, down
}

func text(steps []step) string {
	var b strings.Builder
	for _, s := range steps {
		b.WriteString(s.String() + "\n")
	}
	return b.String()
}

func TestPersonaNetRouted(t *testing.T) {
	up, down := netPlan(t, threePersonas, "web", hostNet{})
	got := text(up) + "--- down\n" + text(down)
	const golden = "testdata/persona-net-routed.golden"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile(golden); err != nil || got != string(want) {
		t.Fatalf("differs from %s (go test -run PersonaNet -update): %v\n%s", golden, err, got)
	}
}

func TestPersonaNetHostSubnet(t *testing.T) {
	src := "persona_net: {mode: host_subnet, v4: \"10.10.20.200-10.10.20.207\", v6: \"\", parent: enp5s0}\n" + threePersonas
	h := hostNet{prefix4: 24, gateway4: netip.MustParseAddr("10.10.20.1")}
	up, down := netPlan(t, src, "router", h)
	got := text(up) + "--- down\n" + text(down)
	const golden = "testdata/persona-net-subnet.golden"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile(golden); err != nil || got != string(want) {
		t.Fatalf("differs from %s (go test -run PersonaNet -update): %v\n%s", golden, err, got)
	}
	h.wireless = true
	up, _ = netPlan(t, src, "router", h)
	if !strings.Contains(text(up), "type ipvlan mode l2") || strings.Contains(text(up), "macvlan") {
		t.Fatalf("Wi-Fi takes ipvlan:\n%s", text(up))
	}
	if _, err := renderUp(mustConfig(t, src), "router", hostNet{}); err == nil {
		t.Fatal("host_subnet without the host's prefix and gateway")
	}
}

func mustConfig(t *testing.T, src string) Config {
	t.Helper()
	c, err := parseConfig(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every argument is a name, an address or a fixed word: nothing a shell
// would read differently, and no argv is run through a shell.
func TestPersonaNetArgs(t *testing.T) {
	safe := regexp.MustCompile(`^[A-Za-z0-9_.:/=,+-]+$`)
	for _, src := range []string{threePersonas, "persona_net: {mode: host_subnet, v4: \"10.10.20.200-10.10.20.207\", parent: wlan0}\n" + threePersonas} {
		c := mustConfig(t, src)
		for _, p := range c.Personas {
			if !p.on() {
				continue
			}
			up, err := renderUp(c, p.Name, hostNet{prefix4: 24, gateway4: netip.MustParseAddr("10.10.20.1"), prefix6: 64, gateway6: netip.MustParseAddr("fe80::1")})
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range up {
				if !strings.HasPrefix(s.argv[0], "/") {
					t.Errorf("%v: not an absolute program", s.argv)
				}
				for _, a := range s.argv[1:] {
					if !safe.MatchString(a) {
						t.Errorf("%v: argument %q", s.argv, a)
					}
				}
			}
		}
	}
	if len(linkName("abcdefghijklmnop", 'h')) > 15 {
		t.Fatal("a link name longer than IFNAMSIZ")
	}
	if linkName("a", 'h') == linkName("b", 'h') {
		t.Fatal("two personas share a link name")
	}
}

// Inside each persona's namespace: no new flow leaves (ADR-154 P3); replies,
// loopback and neighbour discovery do.
func TestPersonaNetEgress(t *testing.T) {
	e := egressTable()
	for _, want := range []string{"hook output priority 0; policy drop;", "ct state established,related accept", `oifname "lo" accept`, "nd-neighbor-solicit"} {
		if !strings.Contains(e, want) {
			t.Errorf("egress table lacks %q:\n%s", want, e)
		}
	}
	for _, bad := range []string{"ct state new accept", "policy accept;\n\t\ttype filter hook output"} {
		if strings.Contains(e, bad) {
			t.Errorf("egress table has %q", bad)
		}
	}
	// up loads it in the namespace, down removes the namespace and with it
	// the table, the persona's links and its routes on the host.
	up, down := netPlan(t, threePersonas, "bastion", hostNet{})
	if !strings.Contains(text(up), "netns exec hp-bastion /usr/sbin/nft -f /dev/stdin") {
		t.Fatalf("no egress table:\n%s", text(up))
	}
	if !strings.Contains(text(up), "/usr/sbin/sysctl -qw net.ipv4.conf."+linkName("bastion", 'h')+".forwarding=1") {
		t.Fatalf("the host side does not forward the replies:\n%s", text(up))
	}
	for _, want := range []string{"route del 10.99.13.2/32", "route del fd00:dead:beef:13::2/128", "link del " + linkName("bastion", 'h'), "netns del hp-bastion"} {
		if !strings.Contains(text(down), want) {
			t.Errorf("down lacks %q:\n%s", want, text(down))
		}
	}
}

func TestPersonaNetRefuses(t *testing.T) {
	c := mustConfig(t, threePersonas)
	if _, err := renderUp(c, "spare", hostNet{}); err == nil {
		t.Fatal("a persona switched off")
	}
	if _, err := renderUp(c, "nobody", hostNet{}); err == nil {
		t.Fatal("no such persona")
	}
}

// Forwarding is read per interface: the uplink counts, loopback, the
// templates and a persona's own veth do not.
func TestForwardingUplinks(t *testing.T) {
	dir := t.TempDir()
	for n, v := range map[string]string{"all": "1", "default": "1", "lo": "1", "enp2s0": "1\n", "wlp7s0": "0", linkName("web", 'h'): "1"} {
		if err := os.MkdirAll(dir+"/"+n, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+n+"/forwarding", []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := forwardingUplinks(dir); len(got) != 1 || got[0] != "enp2s0" {
		t.Fatalf("%v", got)
	}
	if forwardingUplinks(dir+"/none") != nil {
		t.Fatal("a missing directory")
	}
}

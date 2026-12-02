// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/netip"
	"strings"
	"testing"
)

// The shipped file and an empty one both mean: no personas, the default pool
// (ADR-154 D9 and the addresses ruled 2026-11-28).
func TestPersonaDefaults(t *testing.T) {
	for _, src := range []string{"", "personas: []\n"} {
		c, err := parseConfig(strings.NewReader(src))
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Personas) != 0 || c.PersonaNet.Mode != "routed" || c.PersonaNet.V4 != "10.99.13.0/29" || c.PersonaNet.V6 != "fd00:dead:beef:13::/64" || c.PersonaNet.Parent != "" {
			t.Fatalf("%q: %+v %+v", src, c.Personas, c.PersonaNet)
		}
	}
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Personas) != 0 {
		t.Fatalf("the shipped file enables personas: %+v", c.Personas)
	}
}

func TestPersonaConfigAccepts(t *testing.T) {
	src := `personas:
  - {name: router, kind: router}
  - {name: bastion, kind: bastion, address: 10.99.13.6}
  - {name: web, kind: web, enabled: false}
`
	c, err := parseConfig(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Personas) != 3 || c.Personas[2].on() || !c.Personas[0].on() {
		t.Fatalf("%+v", c.Personas)
	}
	// The host's own LAN, a range like a DHCP pool.
	src = `persona_net: {mode: host_subnet, v4: "10.10.20.200-10.10.20.207", v6: "", parent: enp5s0}
personas:
  - {name: router, kind: router}
`
	if _, err := parseConfig(strings.NewReader(src)); err != nil {
		t.Fatal(err)
	}
}

func TestPersonaConfigRefuses(t *testing.T) {
	p := func(s string) string { return "personas:\n  - " + s + "\n" }
	many := "personas:\n"
	for i := 0; i < 17; i++ {
		many += "  - {name: p" + string(rune('a'+i)) + ", kind: web}\n"
	}
	for name, src := range map[string]string{
		"unknown key":           p("{name: r, kind: router, color: red}"),
		"kind":                  p("{name: r, kind: printer}"),
		"name":                  p("{name: Router, kind: router}"),
		"name too long":         p("{name: abcdefghijklmnopq, kind: router}"),
		"name with a space":     p(`{name: "a b", kind: router}`),
		"name twice":            p("{name: r, kind: router}") + "  - {name: r, kind: web}",
		"address twice":         p("{name: a, kind: router, address: 10.99.13.2}") + "  - {name: b, kind: web, address: 10.99.13.2}",
		"address outside":       p("{name: a, kind: router, address: 10.99.14.2}"),
		"address the network":   p("{name: a, kind: router, address: 10.99.13.0}"),
		"address broadcast":     p("{name: a, kind: router, address: 10.99.13.7}"),
		"address not one":       p("{name: a, kind: router, address: 10.99.13.0/30}"),
		"address6 outside":      p(`{name: a, kind: router, address6: "fd00:dead:beef:14::2"}`),
		"too many":              many,
		"mode":                  "persona_net: {mode: bridged}\n",
		"routed with parent":    "persona_net: {mode: routed, parent: eth0}\n",
		"subnet without parent": "persona_net: {mode: host_subnet, v4: \"10.10.20.200-10.10.20.207\"}\n",
		"parent name":           "persona_net: {mode: host_subnet, v4: \"10.10.20.200-10.10.20.207\", parent: \"eth0; rm\"}\n",
		"pool /31":              "persona_net: {v4: 10.99.13.0/31}\n",
		"pool too big":          "persona_net: {v4: 10.99.0.0/23}\n",
		"pool host bits":        "persona_net: {v4: 10.99.13.1/29}\n",
		"pool not v4":           "persona_net: {v4: \"fd00::/64\"}\n",
		"pool v6 not v6":        "persona_net: {v6: 10.99.13.0/29}\n",
		"pool v6 too small":     "persona_net: {v6: \"fd00:dead:beef:13::/127\"}\n",
		"range backwards":       "persona_net: {v4: \"10.99.13.9-10.99.13.2\"}\n",
		"range two families":    "persona_net: {v4: \"10.99.13.2-fd00::2\"}\n",
		"range too big":         "persona_net: {v4: \"10.99.12.0-10.99.13.255\"}\n",
		"no v4 pool":            "persona_net: {v4: \"\"}\n" + p("{name: a, kind: router}"),
	} {
		_, err := parseConfig(strings.NewReader(src))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		t.Logf("%s: %v", name, err)
	}
}

// Like a DHCP range: in list order, skipping what is named, the network and
// broadcast addresses, never twice, the same every time.
func TestPersonaPoolAssign(t *testing.T) {
	src := `personas:
  - {name: a, kind: router}
  - {name: b, kind: bastion, address: 10.99.13.1}
  - {name: c, kind: web, enabled: false}
  - {name: d, kind: web}
`
	c, err := parseConfig(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.PersonaNet.Assign(c.Personas)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "10.99.13.2", "b": "10.99.13.1", "c": "10.99.13.3", "d": "10.99.13.4"}
	for n, a := range want {
		if got[n].V4 != netip.MustParseAddr(a) {
			t.Errorf("%s: %v, want %s", n, got[n].V4, a)
		}
		if !got[n].V6.IsValid() || !netip.MustParsePrefix("fd00:dead:beef:13::/64").Contains(got[n].V6) {
			t.Errorf("%s: v6 %v", n, got[n].V6)
		}
	}
	// A disabled persona keeps its address, so enabling it moves no other.
	again, _ := c.PersonaNet.Assign(c.Personas)
	for n := range want {
		if again[n] != got[n] {
			t.Fatalf("not stable: %s %v %v", n, again[n], got[n])
		}
	}
	// A /29 has six; a seventh persona finds the pool empty, by name.
	full := "personas:\n"
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		full += "  - {name: " + n + ", kind: web}\n"
	}
	if _, err := parseConfig(strings.NewReader(full)); err == nil || !strings.Contains(err.Error(), "g") || !strings.Contains(err.Error(), "exhausted") {
		t.Fatalf("a full pool: %v", err)
	}
	// A range hands out every address in it, first to last.
	r, err := ParsePool("10.10.20.200-10.10.20.201")
	if err != nil || r.Size() != 2 {
		t.Fatalf("%v %v", r, err)
	}
}

// In routed mode the pool must not be an address the host already has.
func TestPersonaPoolOverlapsHost(t *testing.T) {
	n := PersonaNet{Mode: "routed", V4: "10.99.13.0/29", V6: "fd00:dead:beef:13::/64"}
	host := []netip.Prefix{netip.MustParsePrefix("192.168.13.1/30"), netip.MustParsePrefix("fd00:dead:beef::2/128")}
	if err := n.checkHost(host); err != nil {
		t.Fatal(err)
	}
	host = append(host, netip.MustParsePrefix("10.99.13.5/24"))
	if err := n.checkHost(host); err == nil {
		t.Fatal("a pool overlapping the host's own network is accepted")
	}
	// On the host's own LAN the pool is meant to sit inside the host's subnet,
	// but not on the host's own address.
	s := PersonaNet{Mode: "host_subnet", V4: "10.10.20.200-10.10.20.207", Parent: "enp5s0"}
	if err := s.checkHost([]netip.Prefix{netip.MustParsePrefix("10.10.20.1/24")}); err != nil {
		t.Fatal(err)
	}
	if err := s.checkHost([]netip.Prefix{netip.MustParsePrefix("10.10.20.201/24")}); err == nil {
		t.Fatal("the host's own address in the pool is accepted")
	}
}

// check lists each persona with its address and account, and refuses a
// routed pool that sits on one of the host's networks.
func TestPersonaCheck(t *testing.T) {
	c, err := parseConfig(strings.NewReader("personas:\n  - {name: web, kind: web}\n  - {name: router, kind: router, enabled: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if code := check(c, &out, []netip.Prefix{netip.MustParsePrefix("192.168.13.1/30")}); code != 0 {
		t.Fatalf("%d %s", code, out.String())
	}
	for _, want := range []string{"persona web ", "10.99.13.1 ", "fd00:dead:beef:13::1", "unheaded-hp-web, routed", "10.99.13.2 ", " off "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	if code := check(c, &out, []netip.Prefix{netip.MustParsePrefix("10.99.13.9/24")}); code != 2 || !strings.Contains(out.String(), "overlaps") {
		t.Fatalf("an overlapping pool: %d %s", code, out.String())
	}
	out.Reset()
	none, _ := parseConfig(strings.NewReader(""))
	if code := check(none, &out, nil); code != 0 || !strings.Contains(out.String(), "personas: none") {
		t.Fatalf("%d %s", code, out.String())
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden file")

var verdicts = regexp.MustCompile(`\b(drop|reject|accept|queue|jump|goto|dnat|snat|redirect|masquerade|notrack|mangle|set mark)\b`)

// checkRendered holds any table the program makes to T11: it counts, logs
// and returns, and never decides a packet's fate.
func checkRendered(t *testing.T, s string) {
	t.Helper()
	for _, l := range strings.Split(s, "\n") {
		rule := strings.TrimSpace(l)
		if strings.HasPrefix(rule, "#") {
			continue
		}
		rule = strings.Replace(rule, "policy accept;", "", 1)
		rule = regexp.MustCompile(`"[^"]*"`).ReplaceAllString(rule, "")
		if m := verdicts.FindString(rule); m != "" {
			t.Fatalf("%q in: %s", m, l)
		}
	}
	if strings.Count(s, "{") != strings.Count(s, "}") {
		t.Fatalf("unbalanced:\n%s", s)
	}
}

// allAccounts makes every account exist, so the golden file is the same on
// any host; the real lookup is tested in TestRenderMissingAccount.
func allAccounts(t *testing.T) {
	t.Helper()
	old := hasAccount
	hasAccount = func(string) bool { return true }
	t.Cleanup(func() { hasAccount = old })
}

func rendered(t *testing.T) string {
	t.Helper()
	allAccounts(t)
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	decoys, err := loadDecoys(shippedHoneypot)
	if err != nil {
		t.Fatal(err)
	}
	return render(c, decoys)
}

func TestRenderGolden(t *testing.T) {
	got := rendered(t)
	const golden = "testdata/watch.nft.golden"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("differs from %s (go test -run Render -update):\n%s", golden, got)
	}
	checkRendered(t, got)
}

// chain returns the rules of one chain, in order.
func chain(t *testing.T, s, name string) []string {
	t.Helper()
	_, after, ok := strings.Cut(s, "chain "+name+" {")
	if !ok {
		t.Fatalf("no chain %s", name)
	}
	body, _, _ := strings.Cut(after, "\n\t}")
	var out []string
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "type ") {
			out = append(out, l)
		}
	}
	return out
}

func first(rules []string, part string) int {
	for i, r := range rules {
		if strings.Contains(r, part) {
			return i
		}
	}
	return -1
}

// R1, R2, R3: inbound, decoys come before peers, a peer's own ports before
// the probe, and the decoy is matched by the port that was asked for.
func TestRenderInboundOrder(t *testing.T) {
	in := chain(t, rendered(t), "input")
	decoy, peer, probe, rest := first(in, "counter name decoy_in"), first(in, "counter name peer_in"), first(in, "counter name probe_in"), first(in, "counter name unexpected_in")
	if !(0 <= decoy && decoy < peer && peer < probe && probe < rest) || rest != len(in)-1 {
		t.Fatalf("order %d %d %d %d of %d:\n%s", decoy, peer, probe, rest, len(in), strings.Join(in, "\n"))
	}
	if !strings.Contains(in[decoy], "ct original proto-dst") || !strings.Contains(in[decoy], " 23,") {
		t.Fatalf("a redirected decoy would be missed: %s", in[decoy])
	}
	for _, r := range in {
		if strings.Contains(r, "counter name peer_in") && !strings.Contains(r, "dport") && !strings.Contains(r, "icmp") {
			t.Errorf("a peer may reach any port: %s", r)
		}
	}
	// Replies and the rest of a flow are counted once and leave at once.
	if i := first(in, "ct state established,related"); i < 0 || i > 1 || !strings.Contains(in[i], "return") {
		t.Fatalf("established at %d", i)
	}
	if l := in[probe-1]; !strings.Contains(l, `limit rate 10/minute log prefix "unheaded-watch: probe_in "`) || strings.Contains(l, "return") {
		t.Fatalf("%s", l)
	}
	// A late packet of a finished flow is not the start of one.
	if i := first(in, "ct state invalid"); i < 0 || i > decoy || !strings.Contains(in[i], "counter name invalid_in return") {
		t.Fatalf("invalid at %d", i)
	}
}

func TestRenderOutbound(t *testing.T) {
	s := rendered(t)
	out := chain(t, s, "output")
	peer, dns, apt, rest := first(out, "counter name peer_out"), first(out, "counter name profile_dns_out"), first(out, "counter name window_apt_out"), first(out, "counter name unexpected_out")
	if !(0 <= peer && peer < dns && dns < apt && apt < rest) || rest != len(out)-1 {
		t.Fatalf("order %d %d %d %d:\n%s", peer, dns, apt, rest, strings.Join(out, "\n"))
	}
	if !strings.Contains(out[peer], "192.168.13.2") && !strings.Contains(strings.Join(out, "\n"), "192.168.13.2") {
		t.Fatal("no peer")
	}
	// A window is shut until someone opens it: its sets start empty.
	for _, set := range []string{"window_apt_v4", "window_apt_v6", "window_fwupd_v4"} {
		_, after, ok := strings.Cut(s, "set "+set+" {")
		body, _, _ := strings.Cut(after, "}")
		if !ok || strings.Contains(body, "elements") || !strings.Contains(body, "flags interval,timeout") {
			t.Errorf("%s: %s", set, body)
		}
	}
	// No flow can match twice: every rule that counts returns.
	for _, r := range out {
		if strings.Contains(r, "counter name") && !strings.Contains(r, "return") {
			t.Errorf("falls through: %s", r)
		}
	}
}

func TestRenderInterfacesAndNoDecoys(t *testing.T) {
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	s := render(c, nil)
	checkRendered(t, s)
	if strings.Contains(s, "ct original proto-dst") {
		t.Fatal("a decoy rule without decoys")
	}
	if in := chain(t, s, "input"); !strings.Contains(in[0], `iif "lo" return`) {
		t.Fatalf("loopback is watched: %s", in[0])
	}
	c.Interfaces = []string{"enp2s0", "wg0"}
	if in := chain(t, render(c, nil), "input"); !strings.Contains(in[0], `iifname != { "enp2s0", "wg0" } return`) {
		t.Fatalf("%s", in[0])
	}
	// A host with no peers, profiles or windows still renders.
	c = Config{Mode: "learn", LogRate: "1/second"}
	checkRendered(t, render(c, nil))
}

func TestCounters(t *testing.T) {
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range counterNames(c) {
		if !strings.Contains(render(c, []int{1}), "counter "+n+" {") {
			t.Errorf("%s is not declared", n)
		}
		if cl, dir, ok := classOf(n); !ok || cl == "" || (dir != "in" && dir != "out") {
			t.Errorf("%s: %q %q", n, cl, dir)
		}
	}
	if cl, dir, ok := classOf("window_apt_out"); !ok || cl != "window:apt" || dir != "out" {
		t.Fatalf("%q %q", cl, dir)
	}
	if _, _, ok := classOf("evil"); ok {
		t.Fatal("unknown counter")
	}
}

// Stevie 2026-11-26: allow by who makes the flow, not only where it goes, and
// log every allowed new flow with its account, as an indicator to look back on.
func TestRenderAccountsAndAllowedLogs(t *testing.T) {
	s := rendered(t)
	out := chain(t, s, "output")
	kev := first(out, "counter name profile_kev_out")
	if kev < 1 || !strings.Contains(out[kev], `meta skuid { "unheaded-kev-poller" } tcp dport { 443 } `) {
		t.Fatalf("kev: %d %v", kev, out)
	}
	if l := out[kev-1]; !strings.Contains(l, `log prefix "unheaded-watch: profile_kev_out " flags skuid`) || strings.Contains(l, "return") || !strings.Contains(l, "meta skuid") {
		t.Fatalf("the allowed flow is not logged with its account: %s", l)
	}
	for _, fam := range []string{"ip daddr", "ip6 daddr"} {
		i := first(out, fam+" . meta l4proto . th dport @window_apt_")
		if i < 0 || !strings.Contains(out[i], `meta skuid { "_apt" } `) {
			t.Fatalf("apt's window is anyone's: %v", out)
		}
	}
	if i := first(out, "counter name window_fwupd_out"); i < 0 || strings.Contains(out[i], "skuid") {
		t.Fatal("a window without accounts names one")
	}
	if l := out[first(out, "counter name unexpected_out")-1]; !strings.Contains(l, `log prefix "unheaded-watch: unexpected_out " flags skuid`) {
		t.Fatalf("an unexpected flow is logged without its account: %s", l)
	}
	// Peers and established flows are not logged: they are the bulk, and known.
	for _, r := range out {
		if strings.Contains(r, " log ") && (strings.Contains(r, "peer_out") || strings.Contains(r, "established")) {
			t.Errorf("logged: %s", r)
		}
	}
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	c.LogAllowed = false
	q := render(c, nil)
	checkRendered(t, q)
	if strings.Contains(q, "profile_kev_out \" flags") || strings.Contains(q, "window_apt_out \" flags") {
		t.Fatal("log_allowed: false still logs allowed flows")
	}
}

// nft refuses a table that names an unknown account: such a rule is left out
// (its flows stay unexpected), the rest still loads.
func TestRenderMissingAccount(t *testing.T) {
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	old := hasAccount
	t.Cleanup(func() { hasAccount = old })
	hasAccount = func(a string) bool { return a == "here" }
	c.Profiles = append(c.Profiles, Profile{Name: "mixed", Out: []Flow{{Proto: "tcp", Ports: []int{1}, Accounts: []string{"gone", "here"}}}})
	s := render(c, nil)
	checkRendered(t, s)
	out := chain(t, s, "output")
	if i := first(out, "counter name profile_mixed_out"); i < 0 || !strings.Contains(out[i], `meta skuid { "here" } `) {
		t.Fatalf("a missing account is named, or the present one dropped: %v", out)
	}
	if first(out, "counter name profile_kev_out") >= 0 || first(out, "# profile kev: none of [unheaded-kev-poller]") < 0 {
		t.Fatal("a rule for missing accounts only is not left out with a note")
	}
	if first(out, "window_apt_out") >= 0 || first(out, "# window apt: none of [_apt]") < 0 {
		t.Fatal("a window for missing accounts only is open to anyone")
	}
	if first(out, "counter name window_fwupd_out") < 0 {
		t.Fatal("a window without accounts went too")
	}
	var b bytes.Buffer
	if check(c, &b) != 0 || !strings.Contains(b.String(), "warning: profile kev: account unheaded-kev-poller is not on this host") {
		t.Fatalf("%s", b.String())
	}
}

// The honeypot's file says which decoys there are. No decoys key: the
// honeypot's own defaults, which the watch cannot see, so it refuses. An
// explicit empty list, or every decoy off (ADR-154 D3): none, and the table
// has no decoy rule.
func TestLoadDecoysNone(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := dir + "/" + name
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, err := loadDecoys(write("absent.yaml", "listen: []\n")); err == nil {
		t.Fatal("no decoys key: accepted")
	}
	for name, src := range map[string]string{
		"empty.yaml": "decoys: []\npersonas:\n  - {name: web, kind: web}\n",
		"off.yaml":   "decoys:\n  - {name: a, kind: silent, port: 445, enabled: false}\n",
	} {
		got, err := loadDecoys(write(name, src))
		if err != nil || len(got) != 0 {
			t.Fatalf("%s: %v %v", name, got, err)
		}
		c, err := Load(shipped)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(render(c, got), "decoy_in return") {
			t.Fatalf("%s: a decoy rule with no decoys", name)
		}
	}
}

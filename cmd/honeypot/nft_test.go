// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"flag"
	"os"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden file")

func TestNftGolden(t *testing.T) {
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	got := renderNft(c)
	const golden = "testdata/honeypot.nft.golden"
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
		t.Fatalf("differs from %s (go test -run Nft -update):\n%s", golden, got)
	}
}

func TestNftRules(t *testing.T) {
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	s := renderNft(c)
	if !strings.HasPrefix(s[strings.Index(s, "table"):], "table inet unheaded_honeypot\ndelete table inet unheaded_honeypot\n") {
		t.Fatal("must replace itself in one transaction")
	}
	// The only things it may drop: SYNs to decoy ports over the rate, and
	// what the honeypot's own account starts. Anything else could cut a host off.
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "reject") {
			t.Errorf("rejects: %s", l)
		}
		if strings.Contains(l, " drop") && !strings.Contains(l, `meta skuid "unheaded-honeypot"`) && !(strings.Contains(l, "tcp dport @decoy_ports") && strings.Contains(l, "limit rate over")) {
			t.Errorf("drops more than it should: %s", l)
		}
		if strings.Contains(l, "policy") && !strings.Contains(l, "policy accept") {
			t.Errorf("policy: %s", l)
		}
	}
	off := false
	for i := range c.Decoys {
		if c.Decoys[i].Port == 23 {
			c.Decoys[i].Enabled = &off
		}
	}
	if s := renderNft(c); strings.Contains(s, "42023") || strings.Contains(s, "dport 23 ") {
		t.Fatal("a disabled decoy left a rule")
	}
	c.Listen = nil
	if s := renderNft(c); strings.Contains(s, "ip daddr") || strings.Contains(s, "ip6 daddr") || !strings.Contains(s, "\t\tfib daddr type local tcp dport 445 redirect to :42445") {
		t.Fatalf("listen: [] redirects on every address of the host and nothing it forwards:\n%s", s)
	}
	// Nothing below 1024: no nat chain, and it must still be valid.
	c.Decoys = []Decoy{{Name: "a", Kind: kindSilent, Port: 2323}}
	if s := renderNft(c); strings.Contains(s, "redirect") {
		t.Fatal(s)
	}
}

func TestRunCommands(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"check", "-config", shipped}, &out, &errb); code != 0 || !strings.Contains(out.String(), "445 -> 42445") || strings.Count(out.String(), "\n") < 8 {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := run([]string{"render-nft", "-config", shipped}, &out, &errb); code != 0 || !strings.Contains(out.String(), "unheaded_honeypot") {
		t.Fatalf("%d %s", code, errb.String())
	}
	bad := t.TempDir() + "/bad.yaml"
	if err := os.WriteFile(bad, []byte("decoys:\n  - {name: a, kind: rce, port: 1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"check", "-config", bad}, {"check", "-config", "/nonexistent"}, {"frobnicate"}, {"check", "extra"}, {"render-nft", "-config", bad}} {
		if code := run(args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestMetricsOnly(t *testing.T) {
	m := newMeter(defaults().active())
	var b bytes.Buffer
	if err := m.reg.Gather(&b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`unheaded_honeypot_connections_total{decoy="telnet"} 0`, `auth_attempts_total{decoy="ssh",method="publickey"} 0`, `refused_total{reason="max_conns"} 0`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s:\n%s", want, b.String())
		}
	}
	h := m.httpServer()
	if h.ReadHeaderTimeout == 0 {
		t.Fatal("no header timeout")
	}
}

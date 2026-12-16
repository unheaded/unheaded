// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A persona's own counters reach the honeypot's /metrics in the same
// families as the host's decoys; a forged or foreign line does not.
func TestPersonaRelay(t *testing.T) {
	c := mustConfig(t, "persona_state_dir: "+t.TempDir()+"\n"+threePersonas)
	run := t.TempDir()
	m := newMeter(c.active())
	r := m.relayPersonas(c, run)

	// The persona writes what its meter holds.
	ps, err := newPersona(c, "web", &lockedBuf{})
	if err != nil {
		t.Fatal(err)
	}
	ps.m.conns.Add(3)
	ps.m.read["env"].Inc()
	if err := os.MkdirAll(filepath.Join(run, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	ps.writeMetrics(filepath.Join(run, "web", "metrics.prom"))

	// Something else in the router's file: another persona's name, a series
	// it has no business with, a huge value, a NaN, a line of garbage.
	bad := `unheaded_honeypot_connections_total{decoy="router"} 1
unheaded_honeypot_counting_since_seconds{decoy="router"} 1.7e+09
unheaded_honeypot_counting_since_seconds{decoy="web"} 5
unheaded_honeypot_connections_total{decoy="web"} 99
unheaded_honeypot_bait_read_total{decoy="router",bait="env"} 5
unheaded_honeypot_bait_taken_total{decoy="router",bait="default-login"} NaN
unheaded_honeypot_auth_attempts_total{decoy="router",method="http-form"} -4
up{job="x"} 1
garbage
`
	if err := os.MkdirAll(filepath.Join(run, "router"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "router", "metrics.prom"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := m.reg.Gather(&out); err != nil {
		t.Fatalf("the families do not merge: %v", err)
	}
	got := out.String()
	for _, want := range []string{
		`unheaded_honeypot_connections_total{decoy="web"} 3`,
		`unheaded_honeypot_bait_read_total{bait="env",decoy="web"} 1`,
		fmt.Sprintf("unheaded_honeypot_counting_since_seconds{decoy=\"web\"} %s\n", strconv.FormatFloat(processStart, 'g', -1, 64)), // what the persona itself wrote
		`unheaded_honeypot_connections_total{decoy="router"} 1`,
		`unheaded_honeypot_counting_since_seconds{decoy="router"} 1.7e+09`, // the persona's own, not the honeypot's
		fmt.Sprintf("unheaded_honeypot_counting_since_seconds{decoy=\"ssh\"} %s\n", strconv.FormatFloat(processStart, 'g', -1, 64)),
		`unheaded_honeypot_connections_total{decoy="ssh"} 0`,
		`unheaded_honeypot_bait_taken_total{bait="root-login",decoy="bastion"} 0`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	for _, not := range []string{`decoy="web"} 99`, `decoy="router",bait="env"`, `bait="env",decoy="router"`, "NaN", "-4", `up{`, "garbage", `decoy="spare"`} {
		if strings.Contains(got, not) {
			t.Errorf("%q re-exported", not)
		}
	}
	// The web file's 13 lines all pass; the router's 7 bad ones do not.
	if v := r.rejected.Value(); v != 7 {
		t.Errorf("rejected %v, want 7", v)
	}
	if strings.Count(got, "# HELP unheaded_honeypot_connections_total ") != 1 {
		t.Error("two HELP lines for one family")
	}

	// A symlink in place of the file is not followed.
	_ = os.Remove(filepath.Join(run, "router", "metrics.prom"))
	if err := os.Symlink("/etc/passwd", filepath.Join(run, "router", "metrics.prom")); err != nil {
		t.Fatal(err)
	}
	r.read["router"] = r.read["router"].Add(-relayMaxAge * 2)
	out.Reset()
	_ = m.reg.Gather(&out)
	if !strings.Contains(out.String(), `unheaded_honeypot_connections_total{decoy="router"} 0`) {
		t.Errorf("a symlink was read:\n%s", out.String())
	}
}

// With every decoy on the host's own address switched off (ADR-154 D3), the
// honeypot still serves /metrics, which carries the personas' counters;
// decoys configured but none able to listen is still a failure.
func TestServeNoDecoys(t *testing.T) {
	c := mustConfig(t, "decoys: []\nstate_dir: "+t.TempDir()+"\nmetrics_listen: \"\"\n")
	s, err := newServer(c, &lockedBuf{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.listen(t.Context()); err != nil {
		t.Fatalf("no decoys configured: %v", err)
	}
	// And it keeps running until told to stop: an accept loop with nothing
	// to accept must not end the process.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("serve returned with no decoys and no stop: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not stop")
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	port := held.Addr().(*net.TCPAddr).Port
	c = mustConfig(t, fmt.Sprintf("listen: [\"127.0.0.1\"]\nmetrics_listen: \"\"\nstate_dir: %s\ndecoys:\n  - {name: a, kind: silent, port: %d}\n", t.TempDir(), port))
	s, err = newServer(c, &lockedBuf{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.listen(t.Context()); err == nil {
		t.Fatal("a decoy configured and none listening is accepted")
	}
}

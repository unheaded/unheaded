// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/httputil"
)

// readyRig is a honeypot that listens and does not serve.
func readyRig(t *testing.T, src string) *server {
	t.Helper()
	c, err := parseConfig(strings.NewReader("listen: [\"127.0.0.1\"]\nmetrics_listen: \"\"\nstate_dir: " + t.TempDir() + "\n" + src))
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(c, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	s.personaDir = t.TempDir()
	if err := s.listen(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s
}

// The honeypot has no /ready (S-MONITOR-MONITORS preflight H4). It is ready
// when every decoy that is switched on listens: one whose port was held at
// start is left out with a log line, and the process ran on as if whole.
func TestReadyIsEveryDecoyListening(t *testing.T) {
	a, b := freePort(t), freePort(t)
	s := readyRig(t, fmt.Sprintf("decoys:\n  - {name: a, kind: silent, port: %d}\n  - {name: b, kind: silent, port: %d}\n", a, b))
	if !s.ready(time.Now()) {
		t.Fatal("both decoys listen and the honeypot is not ready")
	}

	held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", freePort(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	s = readyRig(t, fmt.Sprintf("decoys:\n  - {name: a, kind: silent, port: %d}\n  - {name: b, kind: silent, port: %d}\n",
		freePort(t), held.Addr().(*net.TCPAddr).Port))
	if len(s.up) != 1 {
		t.Fatalf("the fixture does not hold a port: %d decoys up", len(s.up))
	}
	if s.ready(time.Now()) {
		t.Error("a decoy that is switched on does not listen, and the honeypot is ready")
	}

	// ADR-154 D3: no decoy on this host's own address. Nothing is owed, so
	// nothing is missing.
	if s := readyRig(t, "decoys: []\n"); !s.ready(time.Now()) {
		t.Error("no decoy is switched on and the honeypot is not ready")
	}
}

// ... and when every persona that is on has written its counters lately: the
// honeypot speaks for them, and re-exports zeros for one that is gone.
func TestReadyIsEveryPersonaWriting(t *testing.T) {
	s := readyRig(t, "decoys: []\npersonas:\n  - {name: router, kind: router}\n  - {name: web, kind: web, enabled: false}\n")
	now := time.Now()
	if s.ready(now) {
		t.Fatal("ready with no file from the persona that is on")
	}
	dir := filepath.Join(s.personaDir, "router")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "metrics.prom")
	if err := os.WriteFile(file, []byte("# nothing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, now, now); err != nil {
		t.Fatal(err)
	}
	if !s.ready(now) {
		t.Fatal("the persona wrote just now, the other is off, and the honeypot is not ready")
	}
	if !s.ready(now.Add(personaStale)) {
		t.Errorf("a file %s old is stale; a persona writes every %s", personaStale, personaMetricsEvery)
	}
	if s.ready(now.Add(personaStale + 2*time.Second)) {
		t.Errorf("a file older than %s still counts as written lately", personaStale)
	}

	// The file is the word of a process strangers talk to: a link in its
	// place is not followed to something fresher. (One that leaves the
	// directory is refused before that, by os.Root.)
	fresh := filepath.Join(s.personaDir, "elsewhere.prom")
	if err := os.WriteFile(fresh, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", filepath.Base(fresh)), file); err != nil { // relative: it stays inside
		t.Fatal(err)
	}
	if s.ready(now) {
		t.Error("a symlink in place of the persona's file counts as its counters")
	}
}

// The gauge is on the honeypot's own /metrics, with the series of pkg/httputil.
func TestReadinessGaugeOnMetrics(t *testing.T) {
	t.Setenv(httputil.EnvReadyCheckInterval, "10ms")
	s := readyRig(t, "decoys: []\npersonas:\n  - {name: router, kind: router}\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.watchReady(ctx); err != nil {
		t.Fatal(err)
	}
	h := s.m.httpServer().Handler
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if strings.Contains(rec.Body.String(), want) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("/metrics never had %s", want)
	}
	wait(`unheaded_service_ready{service="honeypot"} 0`)
	if err := os.Mkdir(filepath.Join(s.personaDir, "router"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.personaDir, "router", "metrics.prom"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	wait(`unheaded_service_ready{service="honeypot"} 1`)
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/enkrateia"
	"unheaded/pkg/gjallarhorn"
)

// What a watched file is replaced with must not stop the scan.
func TestScan_ASwappedFileCannotBlindIt(t *testing.T) {
	dir := t.TempDir()
	fifo, zero := filepath.Join(dir, "fifo"), filepath.Join(dir, "zero")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/zero", zero); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{fifo, zero} {
		done := make(chan error, 1)
		go func() { _, _, err := hashFile(p); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s was hashed", p)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("hashing %s does not return", p)
		}
	}
}

func TestLoadManifest_NoFilesIsRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(p, []byte("kind: BaselineManifest\nspec:\n  file:\n    - path: /etc/passwd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(p, Trust{AllowUnsigned: true}); !errors.Is(err, ErrNoFiles) {
		t.Errorf("err = %v, want ErrNoFiles", err)
	}
}

// Only the first document of a manifest was read: the files of a second one
// were signed for, and watched by nobody.
func TestLoadManifest_ASecondDocumentIsRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.yaml")
	doc := "kind: BaselineManifest\nspec:\n  files:\n    - path: /etc/passwd\n"
	for body, ok := range map[string]bool{doc: true, "---\n" + doc: true, doc + "---\n" + doc: false, doc + "---\n{": false} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadManifest(p, Trust{AllowUnsigned: true}); (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// The scan after a write says each new state of a watched file once: the next
// change of a file that drifted before is news too.
func TestScanChanged_EachNewStateOnce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watched.conf")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("one\n")
	man := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(man, []byte("kind: BaselineManifest\nspec:\n  files:\n    - path: "+file+"\n      sha256: \"00\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(man, Trust{AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	h := &Heimdall{manifest: m, aggregator: enkrateia.NewAggregator(8)}
	for i, step := range []struct {
		do   func()
		want int
	}{
		{func() {}, 1}, {func() {}, 1},
		{func() { write("two\n") }, 2}, {func() {}, 2},
		{func() { _ = os.Remove(file) }, 3}, {func() {}, 3},
	} {
		step.do()
		h.ScanChanged()
		if alerts := len(h.aggregator.Alerts()); alerts != step.want {
			t.Errorf("step %d: %d alerts, want %d", i, alerts, step.want)
		}
	}
}

func TestAlert_AFullBufferIsCounted(t *testing.T) {
	h := &Heimdall{aggregator: enkrateia.NewAggregator(1), metrics: newHeimdallMetrics()}
	for range 3 {
		h.alert(enkrateia.DriftEvent{})
	}
	if n := h.metrics.dropped.Value(); n != 2 {
		t.Errorf("%v dropped alerts counted, want 2", n)
	}
}

// Horns are not authenticated: a flood of them must not write a line each.
func TestRun_AHornFloodDoesNotFloodTheLog(t *testing.T) {
	const horns = 5000
	events := make(chan hookEvent)
	lines, unlogged := 0, 0
	h := &Heimdall{
		aggregator: enkrateia.NewAggregator(1),
		hornPolicy: newHornPolicy(1, time.Now()),
		hookEvents: events,
		logf: func(f string, a ...any) {
			lines++
			for _, v := range a {
				var n int
				if s, ok := v.(string); ok && strings.Contains(s, "unlogged=") {
					if _, err := fmt.Sscanf(s, " unlogged=%d", &n); err != nil {
						t.Errorf("%q: %v", s, err)
					}
					unlogged += n
				}
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	start := time.Now()
	go func() { defer close(done); _ = h.Run(ctx, time.Hour) }()
	horn := hookEvent{Horn: &HornEvent{Kind: gjallarhorn.ReverifyUnicast, Cluster: 9}}
	for range 2 {
		for range horns {
			events <- horn
		}
		time.Sleep(time.Second)
		events <- horn // a token is back: this one is written, with the count
	}
	cancel()
	<-done
	if most := hornLogBurst + hornLogRate*int(time.Since(start).Seconds()+1); lines > most || lines < hornLogBurst {
		t.Errorf("%d horns wrote %d lines, want %d to %d", horns, lines, hornLogBurst, most)
	}
	if lines+unlogged != 2*(horns+1) {
		t.Errorf("%d lines, which say %d were left out, of %d horns", lines, unlogged, 2*(horns+1))
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

//go:build linux

package main

import (
	"context"
	"errors"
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
		go func() { _, err := hashFile(p); done <- err }()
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
	lines, unlogged := 0, false
	h := &Heimdall{
		aggregator: enkrateia.NewAggregator(1),
		hornPolicy: newHornPolicy(1, time.Now()),
		hookEvents: events,
		logf: func(f string, a ...any) {
			lines++
			for _, v := range a {
				if s, ok := v.(string); ok && strings.Contains(s, "unlogged=") {
					unlogged = true
				}
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	start := time.Now()
	go func() { defer close(done); _ = h.Run(ctx, time.Hour) }()
	horn := hookEvent{Horn: &HornEvent{Kind: gjallarhorn.ReverifyUnicast, Cluster: 9}}
	for range horns {
		events <- horn
	}
	time.Sleep(time.Second)
	events <- horn // a token is back: this one is written, with the count
	cancel()
	<-done
	if most := hornLogBurst + hornLogRate*int(time.Since(start).Seconds()+1); lines > most || lines < hornLogBurst {
		t.Errorf("%d horns wrote %d lines, want %d to %d", horns, lines, hornLogBurst, most)
	}
	if !unlogged {
		t.Error("no line says how many were left out")
	}
}

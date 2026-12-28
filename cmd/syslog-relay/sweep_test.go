// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// The gauge says how many senders hold a connection now.
func TestConnectionsGauge(t *testing.T) {
	h := start(t, nil)
	c := h.dialTCP(knownAddr)
	h.eventually("one connection", func() bool { return h.r.metrics.connections.Value() == 1 })
	_ = c.Close()
	h.eventually("none", func() bool { return h.r.metrics.connections.Value() == 0 })
}

// The forms one sender's address comes in are one sender.
func TestNormal(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.7":        "192.0.2.7",
		"::ffff:192.0.2.7": "192.0.2.7",
		"fe80::1%eth0":     "fe80::1",
		"2001:db8::1":      "2001:db8::1",
	} {
		if got := normal(netip.MustParseAddr(in)); got != netip.MustParseAddr(want) {
			t.Errorf("normal(%s) = %s, want %s", in, got, want)
		}
	}
}

// logSink is a log the test reads while the relay writes it.
type logSink struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logSink) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.b.String(), s)
}

// A SIGHUP to the running relay reads sources.yaml again, and what systemd
// said of its sockets is not left for a child to read as its own.
func TestRun_HangupReloadsAndTheSocketVariablesAreGone(t *testing.T) {
	// This process's own hold on the signal: before run asks for it, a SIGHUP
	// would end the test binary.
	own := make(chan os.Signal, 1)
	signal.Notify(own, syscall.SIGHUP)
	defer signal.Stop(own)
	// Set and empty, as good as unset for the start, and still there to see.
	t.Setenv("LISTEN_FDNAMES", "")

	h := start(t, nil)
	logs := &logSink{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, h.r.cfg, zerolog.New(logs)) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run: %v", err)
			}
		case <-time.After(waitFor):
			t.Error("run did not stop")
		}
	}()
	h.eventually("a reload", func() bool {
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
		return logs.has("sources reloaded")
	})
	if v, ok := os.LookupEnv("LISTEN_FDNAMES"); ok {
		t.Errorf("LISTEN_FDNAMES is still set: %q", v)
	}
}

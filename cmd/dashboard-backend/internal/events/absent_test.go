// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package events

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/logger"
)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// An empty address is refused unless the configuration says there is no bus.
func TestAnEmptyAddressNeedsAbsent(t *testing.T) {
	if err := (&Config{}).Validate(); err == nil {
		t.Fatal("an empty Wotan address was accepted")
	}
	if err := (&Config{Absent: true}).Validate(); err != nil {
		t.Fatalf("absent refused: %v", err)
	}
	if err := (&Config{Absent: true, WotanAddr: "localhost:18000"}).Validate(); err == nil {
		t.Fatal("absent with an address was accepted")
	}
}

// With no bus the streamer starts nothing: no connection loop, so no retry
// and no line every ReconnectInterval.
func TestAnAbsentStreamerStartsNothing(t *testing.T) {
	var out lockedBuf
	s, err := NewStreamer(&Config{Absent: true, Topics: []string{"timeline.*"}, ReconnectInterval: time.Millisecond}, logger.New(&out))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if s.IsRunning() || s.IsConnected() {
		t.Errorf("running %v, connected %v; want neither", s.IsRunning(), s.IsConnected())
	}
	if got := out.String(); got != "" {
		t.Errorf("an absent streamer logged:\n%s", got)
	}
	if err := s.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
}

// Without it, a streamer with no client still says so each interval (the
// behaviour a host with a broken bus shows).
func TestAStreamerWithoutAClientStillRetries(t *testing.T) {
	var out lockedBuf
	s, err := NewStreamer(&Config{WotanAddr: "localhost:18000", Topics: []string{"timeline.*"}, ReconnectInterval: time.Millisecond}, logger.New(&out))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer cancel()
	for deadline := time.Now().Add(20 * time.Second); strings.Count(out.String(), "failed to connect to wotan") < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no second try to connect:\n%s", out.String())
		}
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenagent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// A run's error can hold a check's output. PostgreSQL refuses a NUL and bytes
// that are not UTF-8, and a run it refuses to end stays active.
func TestErrorTextIsStorable(t *testing.T) {
	for in, want := range map[string]string{
		"a\x00b": "ab", "a\xe2\x86": "a\uFFFD", "ab→": "ab→",
		strings.Repeat("x", 999) + "→": strings.Repeat("x", 999),
	} {
		if got := truncate(in, 1000); got != want {
			t.Errorf("truncate(%.20q) = %.20q", in, got)
		}
	}
}

// The scheduler uses a MemStore when there is no Well: its moves are checked
// under the lock (run with -race).
func TestMemStoreMovesUnderItsLock(t *testing.T) {
	ctx := context.Background()
	m := NewMemStore()
	r := Run{ID: NewRunID(), CardID: "c", Family: "f", LeaseUntil: time.Now().Add(time.Hour)}
	if err := m.BeginScheduled(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish(ctx, r.ID, Outcome{Status: StatusAccepted}); !errors.Is(err, ErrNotInState) {
		t.Errorf("finish as accepted: %v", err)
	}
	for range 200 {
		r := Run{ID: NewRunID(), CardID: "x", Family: "f", LeaseUntil: time.Now().Add(time.Hour)}
		if err := m.BeginScheduled(ctx, r); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		won := make(chan string, 8)
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				status := []string{StatusSucceeded, StatusFailed}[i%2]
				if m.Finish(ctx, r.ID, Outcome{Status: status}) == nil {
					won <- status
				}
			}()
		}
		close(start)
		wg.Wait()
		if len(won) != 1 {
			t.Fatalf("%d finishes were taken", len(won))
		}
	}
	if err := m.Finish(ctx, "0000000000000000", Outcome{Status: StatusFailed}); !errors.Is(err, ErrNoRun) {
		t.Errorf("no such run: %v", err)
	}
	// An accept or a reject is a review's: Finish makes none.
	r2 := Run{ID: NewRunID(), CardID: "d", Family: "f", LeaseUntil: time.Now().Add(time.Hour)}
	if err := m.BeginScheduled(ctx, r2); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish(ctx, r2.ID, Outcome{Status: StatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{StatusAccepted, StatusRejected} {
		if err := m.Finish(ctx, r2.ID, Outcome{Status: status}); !errors.Is(err, ErrNotInState) {
			t.Errorf("finish as %s: %v", status, err)
		}
	}
}

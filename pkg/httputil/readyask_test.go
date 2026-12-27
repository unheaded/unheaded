// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newAsk(t *testing.T, ask func(context.Context) error) *ReadyAsk {
	t.Helper()
	a, err := NewReadyAsk("svc", "thing", ask)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// An answer is kept: a /ready is open, and polling it must not load what it
// asks. After that it is asked again, and the new answer is given.
func TestReadyAskKeepsItsAnswer(t *testing.T) {
	var n atomic.Int32
	var down atomic.Bool
	a := newAsk(t, func(context.Context) error {
		n.Add(1)
		if down.Load() {
			return errors.New("away")
		}
		return nil
	})
	now := time.Unix(1000, 0)
	a.now = func() time.Time { return now }
	for range 10 {
		if err := a.Err(); err != nil {
			t.Fatal(err)
		}
	}
	down.Store(true)
	if err := a.Err(); err != nil || n.Load() != 1 {
		t.Fatalf("within the keep: err %v after %d questions, want the kept yes after 1", err, n.Load())
	}
	now = now.Add(defaultReadyAskKeep)
	if err := a.Err(); err == nil || n.Load() != 2 {
		t.Fatalf("after the keep: err %v after %d questions, want a no after 2", err, n.Load())
	}
	down.Store(false)
	now = now.Add(defaultReadyAskKeep)
	if err := a.Err(); err != nil {
		t.Fatalf("a no must not latch: %v", err)
	}
}

// Many callers at once put one question.
func TestReadyAskIsAskedOnceForMany(t *testing.T) {
	var n atomic.Int32
	a := newAsk(t, func(context.Context) error { n.Add(1); time.Sleep(20 * time.Millisecond); return nil })
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { _ = a.Err() })
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("%d questions for 50 callers, want 1", n.Load())
	}
}

// A dependency that hangs, deaf to its context: the caller has an answer
// within the time, and one goroutine waits, whoever asks and how often.
func TestReadyAskIsNotHeldByAHang(t *testing.T) {
	t.Setenv(EnvReadyAskTimeout, "100ms")
	t.Setenv(EnvReadyAskKeep, "0s")
	var n atomic.Int32
	back := make(chan struct{})
	a := newAsk(t, func(context.Context) error { n.Add(1); <-back; return nil })
	start := time.Now()
	for range 5 {
		if a.Err() == nil {
			t.Fatal("a hang is a yes")
		}
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Fatalf("five calls took %s", d)
	}
	if n.Load() != 1 {
		t.Fatalf("%d questions on top of a hang, want 1", n.Load())
	}
	close(back)
	deadline := time.Now().Add(30 * time.Second)
	for a.Err() != nil {
		if time.Now().After(deadline) {
			t.Fatal("still a no after the hang ended")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadyAskSurvivesAPanic(t *testing.T) {
	a := newAsk(t, func(context.Context) error { panic("x") })
	if err := a.Err(); !errors.Is(err, errReadyAskPanic) {
		t.Fatalf("err %v", err)
	}
}

func TestReadyAskSettings(t *testing.T) {
	yes := func(context.Context) error { return nil }
	for _, c := range []struct{ env, v string }{
		{EnvReadyAskTimeout, "0s"}, {EnvReadyAskTimeout, "11s"}, {EnvReadyAskTimeout, "soon"},
		{EnvReadyAskKeep, "-1s"}, {EnvReadyAskKeep, "2m"},
	} {
		t.Run(c.env+"="+c.v, func(t *testing.T) {
			t.Setenv(c.env, c.v)
			if _, err := NewReadyAsk("svc", "x", yes); err == nil || !strings.Contains(err.Error(), c.env) {
				t.Fatalf("err %v, want a refusal that names %s", err, c.env)
			}
		})
	}
	if _, err := NewReadyAsk("svc", "x", nil); err == nil {
		t.Fatal("nothing to ask is accepted")
	}
	t.Setenv(EnvReadyAskTimeout, "2s")
	a := newAsk(t, yes)
	if a.timeout != 2*time.Second || a.keep != defaultReadyAskKeep {
		t.Fatalf("timeout %s keep %s", a.timeout, a.keep)
	}
}

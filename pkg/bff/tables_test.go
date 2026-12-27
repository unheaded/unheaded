// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff

import (
	"context"
	"fmt"
	"testing"
	"time"

	"unheaded/pkg/bff/sessions"
)

// The tables a stranger can add to are bounded, refuse when full, and free
// their places when the time of what they hold is over.

type ticking struct{ t time.Time }

func (c *ticking) now() time.Time { return c.t }

func tableBFF(c *ticking) *BFF {
	return &BFF{
		cfg:      Config{ServiceName: "tyrin"},
		now:      c.now,
		limits:   map[string]*window{},
		failures: newLoginFailures(c.now, 2, 6),
		store:    NewMemStore(0, c.now),
	}
}

func TestLoginRate_Bounds(t *testing.T) {
	c := &ticking{time.Unix(1_800_000_000, 0)}
	b := tableBFF(c)
	for range LoginAttemptsPerMinute {
		if !b.allowLogin("a", "u") {
			t.Fatal("refused inside the rate")
		}
	}
	c.t = c.t.Add(time.Minute - time.Second)
	if b.allowLogin("a", "u") {
		t.Error("the rate was given back before the minute was over")
	}
	c.t = c.t.Add(time.Second)
	if !b.allowLogin("a", "u") {
		t.Error("the rate was not given back after the minute")
	}

	b.limits = map[string]*window{}
	for i := range maxLimiterKeys {
		b.limits[fmt.Sprint("x", i)] = &window{start: c.t}
	}
	if b.allowLogin("new", "u") || len(b.limits) != maxLimiterKeys {
		t.Errorf("a full table: a new client let in, %d keys", len(b.limits))
	}
	if b.sess = (&serverSessions{missBudget: 1}); !b.missBudgetSpent("new") {
		t.Error("a full table: a miss that cannot be counted is let through")
	}
	b.sess = nil
	b.failures.charge("a", "u")
	c.t = c.t.Add(LoginFailureWindow)
	b.Evict(context.Background())
	if len(b.limits) != 0 || len(b.failures.fail) != 0 {
		t.Errorf("Evict left %d stale windows and %d stale charges", len(b.limits), len(b.failures.fail))
	}
}

func TestLoginFailures_BoundAndWait(t *testing.T) {
	c := &ticking{time.Unix(1_800_000_000, 0)}
	l := newLoginFailures(c.now, 2, 6)
	l.charge("a", "u")
	c.t = c.t.Add(time.Minute)
	l.charge("a", "u")
	wait, ok := l.charge("a", "u")
	if ok || wait != LoginFailureWindow-time.Minute {
		t.Fatalf("a spent budget: %v, %v; want the first charge's end", wait, ok)
	}
	c.t = c.t.Add(wait - time.Second)
	if _, ok := l.charge("a", "u"); ok {
		t.Error("let in a second before the wait it named")
	}
	c.t = c.t.Add(time.Second)
	if _, ok := l.charge("a", "u"); !ok {
		t.Error("refused after the wait it named")
	}

	l = newLoginFailures(c.now, 2, 6)
	for i := range maxLimiterKeys {
		l.fail[fmt.Sprint("x", i)] = []time.Time{c.t}
	}
	if _, ok := l.charge("new", "u"); ok || len(l.fail) != maxLimiterKeys {
		t.Errorf("a full table: a new client let in, %d keys", len(l.fail))
	}
	c.t = c.t.Add(LoginFailureWindow)
	l.evict()
	if len(l.fail) != 0 {
		t.Errorf("%d charges left past their window", len(l.fail))
	}
}

func TestPendingAndLoginStates_Bound(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	p := newPendingTable()
	for range maxPending {
		if _, err := p.put(pending{kind: pendingLogin, expires: now}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.put(pending{}, now); err == nil {
		t.Errorf("more than %d half-done logins", maxPending)
	}
	if _, err := p.put(pending{expires: now.Add(time.Hour)}, now.Add(time.Second)); err != nil || len(p.m) != 1 {
		t.Errorf("after they ran out: %v, %d held", err, len(p.m))
	}

	ls := newLoginStates()
	for i := range maxLoginStates {
		if !ls.put(fmt.Sprint(i), loginState{client: fmt.Sprint(i), expires: now}, now) {
			t.Fatalf("login state %d refused", i)
		}
		if i == 99 { // every put walks the table: fill the rest by hand
			for j := i + 1; j < maxLoginStates; j++ {
				ls.m[handleKey(fmt.Sprint(j))] = loginState{client: fmt.Sprint(j), expires: now}
			}
			break
		}
	}
	if ls.put("new", loginState{client: "new", expires: now}, now) {
		t.Errorf("more than %d logins in progress", maxLoginStates)
	}
	// A client's own expired logins do not count against it.
	later := now.Add(time.Second)
	for i := range maxLoginStatesPerClient {
		ls.m[fmt.Sprint("mine", i)] = loginState{client: "a", expires: now}
	}
	if !ls.put("new", loginState{client: "a", expires: later}, later) || len(ls.m) != 1 {
		t.Errorf("after they ran out: refused, or %d held", len(ls.m))
	}
}

func TestFactorTable_Bound(t *testing.T) {
	var f factorTable
	for i := range maxLimiterKeys + 1 {
		f.set(fmt.Sprint(i), sessionFactors{amr: []string{"pwd"}})
	}
	if len(f.m) > maxLimiterKeys {
		t.Fatalf("%d held, bound %d", len(f.m), maxLimiterKeys)
	}
}

type closing struct {
	sessions.Store
	closed int
}

func (c *closing) Close() error { c.closed++; return nil }

func (c *closing) Sweep(context.Context, time.Time, int) (int, error) { return 0, nil }

func TestServerSessions_EvictForgetsAndCloseClosesWhatItOpened(t *testing.T) {
	c := &ticking{time.Unix(1_800_000_000, 0)}
	b := tableBFF(c)
	st := &closing{}
	b.sess = &serverSessions{store: st, known: &knownSessions{m: map[string]time.Time{"k": c.t}, ttl: time.Minute}}
	c.t = c.t.Add(time.Minute)
	b.Evict(context.Background())
	if len(b.sess.known.m) != 0 {
		t.Error("Evict kept a session id past its time")
	}
	b.sess.close()
	if st.closed != 0 {
		t.Error("a store it was given was closed")
	}
	b.sess.owned = true
	if b.sess.close(); st.closed != 1 {
		t.Error("a store it opened was not closed")
	}
}

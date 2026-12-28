// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"testing"
	"time"
)

// fullLockout is a table at its bound: the first locked names are locked out,
// one a second from the start on, and the rest have one failure each, later,
// one a millisecond.
func fullLockout(t *testing.T, locked int) (*lockout, *fakeClock) {
	t.Helper()
	clk := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	l := newLockout(clk.Now, lockoutLimits{PerPair: 3, PerSource: 5, Window: 24 * time.Hour})
	for i := range locked {
		for range 3 {
			l.fail[pairKey(fmt.Sprint("locked", i), "192.0.2.1")] = append(l.fail[pairKey(fmt.Sprint("locked", i), "192.0.2.1")], clk.Now())
		}
		clk.Add(time.Second)
	}
	for i := range maxTrackedKeys - locked {
		l.fail[pairKey(fmt.Sprint("open", i), "192.0.2.2")] = []time.Time{clk.Now()}
		clk.Add(time.Millisecond)
	}
	if len(l.fail) != maxTrackedKeys {
		t.Fatalf("%d counts, want a full table", len(l.fail))
	}
	return l, clk
}

func isLocked(l *lockout, name string) bool {
	locked, _ := l.begin(name, "192.0.2.1")
	return locked
}

// A full table makes room with counts under their limit, the oldest first.
// The lockouts stay, though they are older than all of those.
func TestAFullLockoutTableKeepsTheLockouts(t *testing.T) {
	const locked = 1000
	l, _ := fullLockout(t, locked)
	// A source over the pair's limit and under its own is under its limit.
	src := sourceKey("192.0.2.3")
	l.fail[src] = []time.Time{time.Unix(1_800_000_000, 0), time.Unix(1_800_000_000, 0), time.Unix(1_800_000_000, 0)}
	l.begin("dev", "192.0.2.9")
	for i := range locked {
		if !isLocked(l, fmt.Sprint("locked", i)) {
			t.Fatalf("lockout %d of %d was dropped for room", i, locked)
		}
	}
	if len(l.fail) != maxTrackedKeys-evictBatch {
		t.Errorf("%d counts kept, want %d: room for the next attempts too", len(l.fail), maxTrackedKeys-evictBatch)
	}
	if _, held := l.fail[src]; held {
		t.Error("a source under its limit was taken for a lockout")
	}
	// One more than the table holds were the source's and dev's two.
	gone := evictBatch + 3 - 1
	for i := range maxTrackedKeys - locked {
		if _, held := l.fail[pairKey(fmt.Sprint("open", i), "192.0.2.2")]; held != (i >= gone) {
			t.Fatalf("open count %d, the oldest being 0: held %v; want the oldest %d gone", i, held, gone)
		}
	}
	for _, k := range []string{pairKey("dev", "192.0.2.9"), sourceKey("192.0.2.9")} {
		if len(l.fail[k]) != 1 {
			t.Errorf("the attempt that made the room was not counted: %q", k)
		}
	}
}

// With nothing but lockouts the ones that end first go, no more than needed.
func TestATableOfLockoutsDropsTheOldest(t *testing.T) {
	l, _ := fullLockout(t, maxTrackedKeys)
	l.begin("dev", "192.0.2.9")
	// dev's two counts are under their limit, so they went first.
	if len(l.fail) != maxTrackedKeys-evictBatch {
		t.Fatalf("%d counts kept, want %d", len(l.fail), maxTrackedKeys-evictBatch)
	}
	for i := range maxTrackedKeys {
		if _, held := l.fail[pairKey(fmt.Sprint("locked", i), "192.0.2.1")]; held != (i >= evictBatch) {
			t.Fatalf("lockout %d, the oldest being 0: held %v; want the oldest %d gone", i, held, evictBatch)
		}
	}
}

// A flood of addresses does not lift a lockout, never passes the bound, and
// has the whole table gone through once in many attempts, not at each.
func TestAFloodDoesNotLiftALockout(t *testing.T) {
	l, clk := fullLockout(t, 1)
	sweeps := 0
	const flood = 5000
	for i := range flood {
		before := len(l.fail)
		l.begin("boss", fmt.Sprintf("2001:db8:%x::", i))
		clk.Add(time.Millisecond)
		if len(l.fail) > maxTrackedKeys {
			t.Fatalf("%d counts kept, the bound is %d", len(l.fail), maxTrackedKeys)
		}
		if len(l.fail) < before {
			sweeps++
		}
	}
	if !isLocked(l, "locked0") {
		t.Error("a flood of addresses lifted a lockout")
	}
	if most := flood*2/evictBatch + 1; sweeps == 0 || sweeps > most {
		t.Errorf("the table was gone through %d times for %d attempts, want 1 to %d", sweeps, flood, most)
	}
}

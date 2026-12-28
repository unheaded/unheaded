// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"strings"
	"testing"
	"time"
)

// With the clock set back six hours the last cycle's end lay ahead of it, and
// was told as fresh until the clock had caught up.
func TestACycleAheadOfTheClockIsNotFresh(t *testing.T) {
	ended := time.Unix(t0, 0)
	const stale, skew = 5 * time.Minute, 2 * time.Minute
	for _, tc := range []struct {
		back  time.Duration
		fresh bool
	}{
		{-stale - time.Second, false}, {-stale, true}, {0, true}, {skew, true}, {skew + time.Second, false}, {6 * time.Hour, false},
	} {
		now := ended.Add(-tc.back)
		clock := func() time.Time { return now }
		b := &beater{now: clock, stale: stale, skew: skew, latest: &snapshot{Ended: ended.Unix()}}
		if _, ok := b.newest(false); ok != tc.fresh {
			t.Errorf("a cycle's end %s ahead of the clock: told %t, want %t", tc.back, ok, tc.fresh)
		}
		if _, ok := b.newest(true); !ok {
			t.Errorf("%s: a goodbye was not told", tc.back)
		}
		h := &health{now: clock, stale: stale, skew: skew, begun: ended, ended: ended, everEnded: true, written: true}
		if ready, why := h.ready(); ready != tc.fresh || h.alive() != tc.fresh || !tc.fresh && !strings.Contains(why, "too long ago") {
			t.Errorf("%s: ready %t (%s), alive %t, want %t", tc.back, ready, why, h.alive(), tc.fresh)
		}
	}
	// The setting reaches both.
	h, b, _, _ := beating(t, unitRow("app", "enabled"))
	if b.skew != h.w.cfg.clockSkew || b.skew <= 0 {
		t.Errorf("the beater's skew is %s, want --clock-skew", b.skew)
	}
}

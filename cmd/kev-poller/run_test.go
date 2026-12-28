// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// runFor runs the loop for d of a test's own time and returns when each pull
// began, counted from the start. wall is what the host's clock says at a
// moment; poll is one pull.
func runFor(t *testing.T, d time.Duration, retryMax time.Duration, wall func(time.Duration) time.Duration, poll func(at time.Duration) error) []time.Duration {
	t.Helper()
	var pulls []time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), d)
		defer cancel()
		dm := &daemon{
			cfg: config{interval: 4 * time.Hour, retryMax: retryMax},
			clock: func() (time.Time, time.Duration) {
				up := time.Since(start)
				return time.Unix(1_800_000_000, 0).Add(up + wall(up)), up
			},
			poll: func(context.Context) error {
				at := time.Since(start)
				pulls = append(pulls, at)
				time.Sleep(5 * time.Second) // a pull takes a while
				return poll(at)
			},
		}
		dm.run(ctx)
	})
	return pulls
}

func right(time.Duration) time.Duration   { return 0 }
func taken(time.Duration) error           { return nil }
func near(a, b time.Duration) bool        { return (a - b).Abs() <= time.Minute }
func refused(time.Duration) error         { return errors.New("no route to host") }
func minutes(m float64) time.Duration     { return time.Duration(m * float64(time.Minute)) }
func same(got, want []time.Duration) bool { return slices.EqualFunc(got, want, near) }

func TestRunPullsAtEveryInterval(t *testing.T) {
	got := runFor(t, 9*time.Hour, 15*time.Minute, right, taken)
	if want := []time.Duration{0, 4 * time.Hour, 8 * time.Hour}; !same(got, want) {
		t.Fatalf("pulls at %v, want %v", got, want)
	}
}

// West after a night off (2026-12): the hardware clock is six hours behind,
// the first pull is stamped with it, and the clock is set some seconds later.
// The pull is made again at once, whichever way the clock was wrong and also
// when it is set while the pull runs.
func TestRunPullsAgainWhenTheClockIsSet(t *testing.T) {
	for name, c := range map[string]struct{ off, at time.Duration }{
		"six hours behind": {-6 * time.Hour, 30 * time.Second},
		"an hour ahead":    {time.Hour, 30 * time.Second},
		"set in the pull":  {-6 * time.Hour, 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			wall := func(up time.Duration) time.Duration {
				if up < c.at {
					return c.off
				}
				return 0
			}
			got := runFor(t, 5*time.Hour, 15*time.Minute, wall, taken)
			if want := []time.Duration{0, minutes(1), 4*time.Hour + minutes(1)}; !same(got, want) {
				t.Fatalf("pulls at %v, want %v", got, want)
			}
		})
	}
	// Time servers move a clock by parts of a second: no reason to pull.
	drift := func(up time.Duration) time.Duration { return up / 1000 }
	if got := runFor(t, 3*time.Hour, 15*time.Minute, drift, taken); len(got) != 1 {
		t.Fatalf("a drifting clock: pulls at %v, want one", got)
	}
}

// East, whose way out is west: all night every pull fails. The wait doubles
// to the cap and not to the interval, so the feed is fresh within a quarter
// of an hour of west's return.
func TestRunRetriesWithinTheCap(t *testing.T) {
	back := 14*time.Hour + 7*time.Minute
	poll := func(at time.Duration) error {
		if at < back {
			return refused(at)
		}
		return nil
	}
	got := runFor(t, 15*time.Hour, 15*time.Minute, right, poll)
	if want := []time.Duration{0, minutes(1), minutes(3), minutes(7), minutes(15), minutes(30), minutes(45)}; !same(got[:7], want) {
		t.Errorf("first pulls at %v, want %v", got[:7], want)
	}
	last := got[len(got)-1]
	if last < back || last > back+16*time.Minute {
		t.Errorf("the pull that worked came at %s, want within 15m of %s", last, back)
	}
	if n := len(got); n > 65 {
		t.Errorf("%d pulls in 14 hours: more than four an hour asks too much of the feed", n)
	}
}

// One good pull ends the waiting: the next failure is tried again in a minute.
func TestRunStartsTheWaitAfresh(t *testing.T) {
	poll := func(at time.Duration) error {
		if near(at, minutes(15)) {
			return nil
		}
		return refused(at)
	}
	got := runFor(t, 4*time.Hour+minutes(20), 15*time.Minute, right, poll)
	later := 4*time.Hour + minutes(15)
	if want := []time.Duration{0, minutes(1), minutes(3), minutes(7), minutes(15), later, later + minutes(1), later + minutes(3)}; !same(got, want) {
		t.Errorf("pulls at %v, want %v", got, want)
	}
}

func TestParseFlagsRetryMax(t *testing.T) {
	t.Setenv("KEV_PULL_INTERVAL", "")
	t.Setenv("KEV_RETRY_MAX", "")
	if c, err := parseFlags(nil, io.Discard, io.Discard); err != nil || c.retryMax != 15*time.Minute {
		t.Fatalf("default: %s %v, want 15m", c.retryMax, err)
	}
	for _, bad := range []string{"30s", "5h", "soon"} {
		if _, err := parseFlags([]string{"--retry-max", bad}, io.Discard, io.Discard); err == nil {
			t.Errorf("--retry-max %s accepted with an interval of 4h", bad)
		}
	}
	t.Setenv("KEV_RETRY_MAX", "2m")
	if c, err := parseFlags(nil, io.Discard, io.Discard); err != nil || c.retryMax != 2*time.Minute {
		t.Fatalf("environment: %s %v, want 2m", c.retryMax, err)
	}
}

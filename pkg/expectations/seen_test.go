// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"testing"
	"time"
)

const (
	hour = int64(3600)
	day  = 24 * hour
	t0   = int64(1_798_000_000)
)

// nightly is a timer that is not caught up after a boot, as the two night
// timers of west: systemd keeps no stamp for it.
func nightly(t *testing.T) (*File, Row) {
	t.Helper()
	f := mustLoad(t, goodHead+unitRow+row("timer", "night", "match: night.timer\ncadence: 1d\nmax_silence: 3d\nclock: host-up"))
	r, _ := f.Row("west/timer/night")
	return f, r
}

// The hours up are added across boots, from the last run that is on record and
// never from the last boot: a host that is up for 36 hours at most still finds
// a timer that has been dead for longer.
func TestHoursUpAreAddedAcrossBoots(t *testing.T) {
	f, r := nightly(t)
	s := Seen{}.Next(t0, t0-hour, "a", t0-2*hour)
	if s.Last != t0-hour || s.Up != hour {
		t.Fatalf("first look: %+v, want the run an hour ago and one hour up", s)
	}
	now, late := t0, int64(0)
	for boot := 0; boot < 6 && late == 0; boot++ {
		booted := now + 12*hour // off for half a day; systemd names no last run after the boot
		for now = booted + 60; now < booted+20*hour; now += 600 {
			s = s.Next(now, 0, string(rune('b'+boot)), booted)
			if late == 0 && f.Late(r, s, now) {
				late = s.Up
			}
		}
	}
	if late <= 3*day || late > 3*day+600 {
		t.Errorf("found late after %d s up, want just over three days of them", late)
	}
	if s.Last != t0-hour {
		t.Errorf("the last run on record moved to %d without a run", s.Last)
	}
}

func TestSeenNext(t *testing.T) {
	old := Seen{Last: t0, Up: 5 * hour, At: t0 + 6*hour, Boot: "a"}
	now := t0 + 7*hour
	for name, c := range map[string]struct {
		s, want Seen
	}{
		"same boot":             {old.Next(now, t0, "a", t0-hour), Seen{t0, 6 * hour, now, "a"}},
		"a new boot":            {old.Next(now, 0, "b", now-600), Seen{t0, 5*hour + 600, now, "b"}},
		"a run in this boot":    {old.Next(now, now-60, "a", t0-hour), Seen{now - 60, 60, now, "a"}},
		"a run before the boot": {old.Next(now, now-1200, "b", now-600), Seen{now - 1200, 600, now, "b"}},
		"never run":             {Seen{}.Next(now, 0, "a", t0), Seen{now, 0, now, "a"}},
		"a run to come":         {old.Next(now, now+day, "a", t0), Seen{t0, 6 * hour, now, "a"}},
		"the clock went back":   {old.Next(t0+5*hour, 0, "a", t0-hour), Seen{t0, 5 * hour, t0 + 5*hour, "a"}},
		"a record to come":      {Seen{now + 30*day, hour, now + 30*day, "a"}.Next(now, 0, "b", now-600), Seen{now, hour, now, "b"}},
	} {
		if c.s != c.want {
			t.Errorf("%s: %+v, want %+v", name, c.s, c.want)
		}
	}
}

// Whatever the hours up say, a window ends: a host up for an hour a day would
// need 72 days to use up three.
func TestHostUpHasAHardEnd(t *testing.T) {
	f, r := nightly(t)
	if got := f.HostUpLimit(r); got != 14*24*time.Hour {
		t.Errorf("limit %v, want defaults.host_up_limit", got)
	}
	s := Seen{Last: t0, Up: 13 * hour}
	if f.Late(r, s, t0+14*day) {
		t.Error("late inside the limit, with 13 hours up")
	}
	if !f.Late(r, s, t0+14*day+1) {
		t.Error("not late past the limit: an hour a day hides a dead timer")
	}
	r.MaxSilence = "10d" // a limit at the window itself would make it wall time
	if got := f.HostUpLimit(r); got != 20*24*time.Hour {
		t.Errorf("limit of a 10d window: %v, want twice the window", got)
	}
	r.MaxSilence, r.Clock = "3d", ClockWall
	if !f.Late(r, s, t0+3*day+1) || f.Late(r, s, t0+3*day) {
		t.Error("wall time does not end at max_silence")
	}
}

func TestClockHost(t *testing.T) {
	f := mustLoad(t, goodHead+unitRow)
	for s, want := range map[string]string{"pihole/log-source/dns": "west", "west/log-source/app": "west", "west/unit/app": "west"} {
		if r, _ := f.Row(s); f.ClockHost(r) != want {
			t.Errorf("%s counts the hours of %q, want %s", s, f.ClockHost(r), want)
		}
	}
}

// A chat that crashed is missing. Only one that nobody started waits.
func TestNotStarted(t *testing.T) {
	for _, c := range []struct {
		active, result string
		want           bool
	}{
		{"inactive", "success", true}, {"failed", "exit-code", false}, {"inactive", "oom-kill", false}, {"inactive", "", false},
		{"active", "success", false}, {"activating", "success", false}, {"", "", false},
	} {
		if got := NotStarted(c.active, c.result); got != c.want {
			t.Errorf("%s/%s: %v, want %v", c.active, c.result, got, c.want)
		}
	}
}

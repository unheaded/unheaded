// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package critalert

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func none(string) string { return "" }

func outsiderMsg(c *clock, fp, name, status string) string {
	return fmt.Sprintf(`{"fingerprint":%q,"alertname":%q,"severity":"critical","status":%q,"host":"east","starts_at":%q}`, fp, name, status, c.Now().Format(time.RFC3339))
}

// A stranger who touches one decoy after another, a little over the time an
// alert stands, holds change for an hour from the first and not for good.
// Chaos (Hold) stays held while an alert fires. After an hour of quiet a new
// touch holds again.
func TestAnOutsiderHoldsChangeForABoundedTime(t *testing.T) {
	tr, c, l := newTestTracker(t)
	if err := tr.BoundOutsiders(none); err != nil {
		t.Fatal(err)
	}
	start := c.Now()
	for i := 0; c.Now().Sub(start) < 6*time.Hour; i++ {
		fp, name := fmt.Sprint("decoy", i%3), "HoneypotTouched"
		if i%2 == 1 {
			name = "EastTrafficUnexpected"
		}
		tr.Handle(msg(outsiderMsg(c, fp, name, "firing")))
		for range 17 { // it stands for 17 minutes, then a minute of quiet
			since := c.Now().Sub(start)
			held, why := tr.HoldChange()
			if want := since < time.Hour; held != want {
				t.Fatalf("%s after the first touch: held %v (%s), want %v", since, held, why, want)
			}
			if !held && (!strings.Contains(why, "going on") || !strings.Contains(why, name)) {
				t.Fatalf("going on and not saying so: %q", why)
			}
			if chaos, _ := tr.Hold(); !chaos {
				t.Fatalf("%s: chaos is not held while the alert fires", since)
			}
			c.add(time.Minute)
			tr.State() // watch's minute
			if held, _ := tr.Hold(); !held {
				tr.Handle(msg(`{"snapshot":[]}`)) // keep the bus heard
			}
			tr.Handle(msg(outsiderMsg(c, fp, name, "firing")))
		}
		tr.Handle(msg(outsiderMsg(c, fp, name, "resolved")))
		c.add(time.Minute)
	}
	if n := strings.Count(strings.Join(l.lines, "\n"), "going on although"); n != 1 {
		t.Errorf("said %d times, want once an episode", n)
	}
	for range 61 {
		c.add(time.Minute)
		tr.State()
	}
	tr.Handle(msg(outsiderMsg(c, "decoy0", "HoneypotTouched", "firing")))
	if held, _ := tr.HoldChange(); !held {
		t.Error("a touch after an hour of quiet does not hold")
	}
}

// Every other critical alert holds for as long as it fires, beside an
// outsider's as well.
func TestOtherCriticalAlertsHoldWithoutABound(t *testing.T) {
	tr, c, _ := newTestTracker(t)
	if err := tr.BoundOutsiders(none); err != nil {
		t.Fatal(err)
	}
	tr.Handle(msg(outsiderMsg(c, "d", "HoneypotTouched", "firing")))
	tr.Handle(msg(alertJSON("fp1", "firing")))
	for range 180 {
		c.add(time.Minute)
		tr.Handle(msg(alertJSON("fp1", "firing")))
	}
	if held, why := tr.HoldChange(); !held || !strings.Contains(why, "WotanDown") {
		t.Errorf("after three hours of WotanDown: held %v %q", held, why)
	}
	tr.Handle(msg(alertJSON("fp1", "resolved")))
	if held, _ := tr.HoldChange(); held {
		t.Error("the outsider's alert alone still holds after three hours")
	}
}

// A program that starts in the middle counts from when the alert began, and
// does not believe a time to come.
func TestAnEpisodeCountsFromTheAlertsStart(t *testing.T) {
	for age, want := range map[time.Duration]bool{30 * time.Minute: true, 2 * time.Hour: false, -time.Hour: true} {
		tr, c, _ := newTestTracker(t)
		if err := tr.BoundOutsiders(none); err != nil {
			t.Fatal(err)
		}
		tr.Handle(msg(fmt.Sprintf(`{"snapshot":[{"fingerprint":"d","alertname":"DecoyBaitRead","severity":"critical","host":"east","starts_at":%q}]}`, c.Now().Add(-age).Format(time.RFC3339))))
		if held, why := tr.HoldUntilHeard(); held != want {
			t.Errorf("an alert that began %s ago: held %v (%s), want %v", age, held, why, want)
		}
	}
}

func TestBoundOutsidersSettings(t *testing.T) {
	env := func(hold, names string) func(string) string {
		return func(k string) string { return map[string]string{EnvOutsiderHold: hold, EnvOutsiderAlerts: names}[k] }
	}
	for _, bad := range [][2]string{{"soon", ""}, {"-1m", ""}, {"200h", ""}, {"", "A,,B"}, {"", "A B"}} {
		tr, _, _ := newTestTracker(t)
		if err := tr.BoundOutsiders(env(bad[0], bad[1])); err == nil {
			t.Errorf("%q accepted", bad)
		}
		var nilTracker *Tracker
		if err := nilTracker.BoundOutsiders(env(bad[0], bad[1])); err == nil {
			t.Errorf("%q accepted without a bus", bad)
		}
	}
	tr, c, _ := newTestTracker(t)
	if err := tr.BoundOutsiders(env("10m", "Mine")); err != nil {
		t.Fatal(err)
	}
	tr.Handle(msg(outsiderMsg(c, "m", "Mine", "firing")))
	if held, _ := tr.HoldChange(); !held {
		t.Error("not held at once")
	}
	c.add(11 * time.Minute)
	if held, _ := tr.HoldChange(); held {
		t.Error("held past the setting")
	}
	tr.Handle(msg(outsiderMsg(c, "h", "HoneypotTouched", "firing")))
	if held, _ := tr.HoldChange(); !held {
		t.Error("an alert that is not on the list is bounded")
	}
	var nilTracker *Tracker
	if held, _ := nilTracker.HoldChange(); held {
		t.Error("a nil tracker holds")
	}
}

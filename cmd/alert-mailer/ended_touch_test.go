// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"testing"
	"time"
)

// Phase 5, third review H1, without the simulation: Alertmanager's log knows
// an alert by its labels alone and outlives a night off, so the touch of the
// next morning is handed over as ended and never as firing. It is mailed, and
// once.
func TestATouchHandedOverOnlyAsEndedIsMailed(t *testing.T) {
	for _, before := range []bool{true, false} { // the same place was touched, and told, the evening before; or never
		x := newStory(t)
		x.to(onDay(25, 21, 58))
		if before {
			_ = x.fires("web")
			x.wantTold("web", onDay(25, 21, 58), time.Minute)
		}
		x.c.t = onDay(26, 8, 0) // off for the night: nothing was handed over
		delete(x.live, "web")
		x.to(onDay(26, 8, 34))
		for range 2 { // Alertmanager repeats what it is not sure was taken
			if err := x.m.Page(Webhook{Version: "4", Alerts: []Alert{x.alert("resolved", "web", onDay(26, 8, 30))}}); err != nil {
				t.Fatal(err)
			}
			x.note()
		}
		x.wantTold("web", onDay(26, 8, 34), time.Minute)
		x.to(onDay(26, 8, 50))
		n := 0
		for i, m := range x.f.sent {
			if m.Urgency == "page" && x.at[i].After(onDay(26, 7, 0)) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("touched before %t: %d pages for one touch: %q", before, n, subjects(x.f))
		}
	}
}

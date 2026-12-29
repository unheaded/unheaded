// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// S-POSTERN-GATE Phase 7, Steps 157 and 158, on the policy the repository
// ships: a tunnel and an undeclared proxy are mailed at once, each kind by
// its name, and two more names in the immediate list do not lift the caps.
func seen(x *story, alert, label, value string, at time.Time) Alert {
	a := x.alert("firing", "", at)
	a.Labels = map[string]string{"alertname": alert, "urgency": "none", "host": "west", label: value}
	a.Fingerprint = alert + value
	return a
}

func TestATunnelMailsAtOnceAndEachKindForItself(t *testing.T) {
	x := newStory(t)
	first := seen(x, "HostTunnelSeen", "name", "ssh-reverse", x.c.t)
	second := seen(x, "HostTunnelSeen", "name", "cloudflared", x.c.t)
	proxy := seen(x, "UnknownProxySeen", "service", "kanban-app", x.c.t)
	for i, as := range [][]Alert{{first}, {first, second}, {first, second, proxy}} {
		if err := x.m.Page(Webhook{Alerts: as}); err != nil {
			t.Fatal(err)
		}
		if len(x.f.sent) != i+1 {
			t.Fatalf("after hand-over %d: %q", i+1, subjects(x.f))
		}
		x.c.t = x.c.t.Add(time.Minute)
	}
	for i, want := range []string{"HostTunnelSeen{host=west,name=ssh-reverse}", "HostTunnelSeen{host=west,name=cloudflared}", "UnknownProxySeen{host=west,service=kanban-app}"} {
		if !strings.Contains(x.f.sent[i].Subject, want) {
			t.Errorf("mail %d: %q, want %s", i+1, x.f.sent[i].Subject, want)
		}
	}
}

func TestTheCapsHoldWithATunnelAndAProxyAmongTheImmediate(t *testing.T) {
	x := newStory(t)
	var live []Alert
	for i := range 30 { // every 20 minutes from 10:00, a new one of each
		live = append(live, seen(x, "HostTunnelSeen", "name", fmt.Sprintf("t%02d", i), x.c.t), seen(x, "UnknownProxySeen", "service", fmt.Sprintf("s%02d", i), x.c.t))
		if err := x.m.Page(Webhook{Alerts: live}); err != nil {
			t.Fatal(err)
		}
		x.to(x.c.t.Add(20 * time.Minute))
	}
	x.to(onDay(25, 23, 59))
	hours := map[int]int{}
	pages := 0
	for i, m := range x.f.sent {
		if m.Urgency == "page" {
			pages++
			hours[x.at[i].Hour()]++
		}
	}
	// The caps, what may go past them in a day, then one a window.
	if limit := x.m.cfg.MaxPerDay + x.m.cfg.ImmediatePastCap + 14; pages > limit || pages < x.m.cfg.MaxPerDay {
		t.Errorf("%d pages on the day, want %d at most: %q", pages, limit, subjects(x.f))
	}
	for h, n := range hours {
		if n > x.m.cfg.MaxPerHour+x.m.cfg.ImmediatePastCap+1 {
			t.Errorf("%d pages in the hour of %d:00", n, h)
		}
	}
	if x.m.cfg.MaxPerDay != 6 || x.m.cfg.MaxPerHour != 3 || x.m.cfg.ImmediatePastCap != 4 {
		t.Errorf("the caps moved: %d a day, %d an hour, %d past them", x.m.cfg.MaxPerDay, x.m.cfg.MaxPerHour, x.m.cfg.ImmediatePastCap)
	}
}

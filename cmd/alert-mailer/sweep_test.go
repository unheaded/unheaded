// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// again starts the mailer once more on the same state, with the clock at t.
func again(t *testing.T, m *Mailer, f *fakeSender, c *clock, at time.Time) *Mailer {
	t.Helper()
	c.t = at
	next, err := NewMailer(m.cfg, f, filepath.Dir(m.statePath), c.now)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

// The host came up with its clock two days ahead, the mailer wrote that down,
// and the clock was set right. The alert path then stops: the mail about it
// comes after silent_after and not two days later.
func TestASilentPipelineIsSaidAfterAClockSetBack(t *testing.T) {
	c := &clock{t0.Add(48 * time.Hour)}
	m, f := pipelineTest(t, t.TempDir(), 6, c)
	if err := m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	m = again(t, m, f, c, t0)
	tickTo(t, m, c, t0.Add(20*time.Minute))
	if got := subjects(f); len(got) != 0 {
		t.Fatalf("mailed inside silent_after: %q", got)
	}
	tickTo(t, m, c, t0.Add(25*time.Minute))
	if got := subjects(f); len(got) != 1 || !strings.Contains(got[0], "alert pipeline silent") {
		t.Fatalf("want the silent mail 20 minutes after the clock was set back, got %q", got)
	}
}

// An intrusion's page the relay did not answer for waits for its next try. The
// wait was written under a clock that ran ahead: it does not last as long as
// the step.
func TestAnOwedPageIsTriedAfterAClockSetBack(t *testing.T) {
	m, f, c := newDigestTest(t, 6, "DecoyBaitTaken")
	right := time.Date(2026, 10, 20, 10, 0, 0, 0, chicago)
	c.t = right.Add(48 * time.Hour)
	f.mute = true
	_ = page(m, touched("firing", "DecoyBaitTaken", c.t))
	for i := 0; i < 3; i++ {
		c.t = c.t.Add(time.Minute)
		_ = m.Tick()
	}
	if len(m.st.OwedPages) != 1 {
		t.Fatalf("%d pages owed, want 1", len(m.st.OwedPages))
	}
	f.mute = false
	before := mailsAbout(f, "DecoyBaitTaken")
	m = again(t, m, f, c, right)
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if n := mailsAbout(f, "DecoyBaitTaken") - before; n != 1 {
		t.Fatalf("%d pages at the first tick after the clock was set back, want 1", n)
	}
}

// A host's mail at once, sent under a clock that ran ahead, holds back no
// later one for as long as the step.
func TestAMailToComeHoldsNoOther(t *testing.T) {
	m, _, c := newDigestTest(t, 6)
	m.st.BeatMailed = map[string]time.Time{"beat/west": c.t.Add(48 * time.Hour), "beat/east": c.t.Add(-time.Minute)}
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if _, held := m.st.BeatMailed["beat/west"]; held {
		t.Error("a mail that is still to come counts as sent a moment ago")
	}
	if _, kept := m.st.BeatMailed["beat/east"]; !kept {
		t.Error("a mail of a minute ago is forgotten")
	}
}

// Alertmanager cuts a hand-over of more than max_alerts tickets and counts
// what it cut as told: the digest says that they are missing, once.
func TestTicketsCutFromAHandOverAreSaid(t *testing.T) {
	m, f, c := newDigestTest(t, 6)
	for i := 0; i < 3; i++ {
		if err := m.PipelineSeen(); err != nil {
			t.Fatal(err)
		}
		if err := m.Ticket(Webhook{Alerts: []Alert{promoted("firing", "DiskFull")}, Truncated: 7 + i}); err != nil {
			t.Fatal(err)
		}
		c.t = c.t.Add(5 * time.Minute)
	}
	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	if err := m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 {
		t.Fatalf("%d mails, want the digest", len(f.sent))
	}
	body := f.sent[0].Body
	if n := strings.Count(body, "Alertmanager cut tickets"); n != 1 || !strings.Contains(body, "9 left out of a hand-over") {
		t.Fatalf("the digest says %d times that tickets were cut, want once, with the last number:\n%s", n, body)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// looks is n looks at Alertmanager with firing in it, reconcileEvery apart,
// each with a fresh pipeline receipt.
func looks(t *testing.T, m *Mailer, c *clock, n int, firing ...string) {
	t.Helper()
	set := map[string]bool{}
	for _, f := range firing {
		set[f] = true
	}
	for range n {
		c.t = c.t.Add(reconcileEvery)
		if err := m.PipelineSeen(); err != nil {
			t.Fatal(err)
		}
		if err := m.Reconcile(set); err != nil {
			t.Fatal(err)
		}
	}
}

func withTickets(t *testing.T, slos ...string) (*Mailer, *fakeSender, *clock) {
	t.Helper()
	m, f, c := newDigestTest(t, 6)
	for _, s := range slos {
		if err := m.Ticket(Webhook{Alerts: []Alert{alert("firing", s, "slow")}}); err != nil {
			t.Fatal(err)
		}
	}
	return m, f, c
}

// An alert that ends while Alertmanager is off is never handed over as
// resolved: west kept 43 of them in the digest for up to forty days.
func TestATicketThatEndedUnseenLeavesTheDigest(t *testing.T) {
	m, f, c := withTickets(t, "kev-feed", "well") // fingerprints kev-feedslow, wellslow
	looks(t, m, c, endedAfterLooks, "wellslow")
	if n := m.Status(false).OpenTickets; n != 1 {
		t.Fatalf("%d open tickets, want the one Alertmanager still has", n)
	}
	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 || !strings.Contains(f.sent[0].Subject, "1 open") {
		t.Fatalf("digest: %+v", f.sent)
	}
	if b := f.sent[0].Body; !strings.Contains(b, "kev-feed") || !strings.Contains(b, "ended unseen") {
		t.Fatalf("the digest does not say that the ticket ended unseen:\n%s", b)
	}
}

// Fewer looks than that prove nothing: after a start Alertmanager is empty
// until Prometheus hands it what fires.
func TestAShortAbsenceClosesNothing(t *testing.T) {
	m, _, c := withTickets(t, "kev-feed")
	looks(t, m, c, endedAfterLooks-1)
	looks(t, m, c, 1, "kev-feedslow") // back: the count starts again
	looks(t, m, c, endedAfterLooks-1)
	if n := m.Status(false).OpenTickets; n != 1 {
		t.Fatalf("%d open tickets, want 1", n)
	}
	// Nor do looks from before a restart count: a night lies between them.
	again, err := NewMailer(m.cfg, &fakeSender{}, strings.TrimSuffix(m.statePath, "/state.json"), c.now)
	if err != nil {
		t.Fatal(err)
	}
	looks(t, again, c, 1)
	if n := again.Status(false).OpenTickets; n != 1 {
		t.Fatalf("%d open tickets after a restart and one look, want 1", n)
	}
}

// With the alert path silent an empty Alertmanager says nothing about an
// alert: Prometheus may be what is down.
func TestASilentPathClosesNothing(t *testing.T) {
	m, _, c := withTickets(t, "kev-feed")
	if err := m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	for range 3 * endedAfterLooks {
		c.t = c.t.Add(reconcileEvery)
		if err := m.Reconcile(map[string]bool{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := m.Status(false).OpenTickets; n != 1 {
		t.Fatalf("%d open tickets with a silent alert path, want 1", n)
	}
}

// A page kept for the digest that ended unseen leaves no mark: the same alert
// back later as a ticket is not urgent.
func TestAPageThatEndedUnseenLeavesNoMark(t *testing.T) {
	m, _, c := withTickets(t)
	if err := page(m, promoted("firing", "ContainerStopped")); err != nil {
		t.Fatal(err)
	}
	looks(t, m, c, endedAfterLooks)
	if len(m.st.Tickets) != 0 || len(m.st.Urgent) != 0 {
		t.Fatalf("tickets %v, urgent %v, want none", m.st.Tickets, m.st.Urgent)
	}
}

// Many at once are one line, not a page of them.
func TestManyEndedUnseenAreOneLine(t *testing.T) {
	var slos []string
	for i := range 43 {
		slos = append(slos, fmt.Sprintf("slo-%02d", i))
	}
	m, _, c := withTickets(t, slos...)
	looks(t, m, c, endedAfterLooks)
	if n := m.Status(false).OpenTickets; n != 0 {
		t.Fatalf("%d open", n)
	}
	if len(m.st.Resolved) != 1 || !strings.Contains(m.st.Resolved[0], "43 tickets ended unseen") {
		t.Fatalf("resolved: %q", m.st.Resolved)
	}
}

// What Alertmanager holds is asked for whole: a silenced or inhibited alert
// is still there, and its ticket stays.
func TestTheFiringSetIsAskedForWhole(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); r.URL.Path != "/api/v2/alerts" || q.Get("silenced") != "true" || q.Get("inhibited") != "true" || q.Get("unprocessed") != "true" || q.Has("filter") {
			t.Errorf("asked %s", r.URL)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`[{"fingerprint":"a","status":{"state":"active"}},{"fingerprint":"b","status":{"state":"suppressed"}}]`))
	}))
	defer srv.Close()
	s := &alertmanagerSource{base: srv.URL, client: srv.Client()}
	got, err := s.held(context.Background())
	if err != nil || len(got) != 2 || !got["a"] || !got["b"] {
		t.Fatalf("held %v, %v", got, err)
	}
	status = http.StatusInternalServerError
	if got, err := s.held(context.Background()); err == nil {
		t.Fatalf("an Alertmanager that answers 500 held %v: that would close every ticket", got)
	}
}

// The loop asks at every tick, and an Alertmanager that does not answer
// closes nothing, however long that lasts.
func TestTheLoopLooksAndAFailedLookChangesNothing(t *testing.T) {
	m, _, c := withTickets(t, "kev-feed")
	c.t = c.t.Add(time.Minute)
	if err := m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	asked, broken := make(chan struct{}), true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if broken {
			w.WriteHeader(http.StatusBadGateway)
		}
		_, _ = w.Write([]byte(`[]`))
		asked <- struct{}{}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	tick, done := make(chan time.Time), make(chan struct{})
	go func() {
		reconcileLoop(ctx, tick, &alertmanagerSource{base: srv.URL, client: srv.Client()}, m)
		close(done)
	}()
	run := func(n int) {
		for range n {
			tick <- time.Time{}
			<-asked
		}
	}
	run(2 * endedAfterLooks)
	tick <- time.Time{} // taken only once the look before it is over
	<-asked
	if n := m.Status(false).OpenTickets; n != 1 {
		t.Fatalf("%d open tickets after looks that failed, want 1", n)
	}
	broken = false
	run(endedAfterLooks + 1)
	cancel()
	<-done
	if n := m.Status(false).OpenTickets; n != 0 {
		t.Fatalf("%d open tickets after %d answers without it, want 0", n, endedAfterLooks)
	}
}

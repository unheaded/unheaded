// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/metrics"
)

// stuckSender is a relay that does not answer: Send blocks until released.
type stuckSender struct {
	entered chan struct{}
	release chan struct{}
}

func (s *stuckSender) Send(Message) error {
	s.entered <- struct{}{}
	<-s.release
	return nil
}

func newStuck(t *testing.T) (*Mailer, *stuckSender, *clock) {
	t.Helper()
	c := &clock{time.Date(2026, 10, 20, 2, 0, 0, 0, chicago)}
	s := &stuckSender{entered: make(chan struct{}, 1), release: make(chan struct{})}
	m, err := NewMailer(Settings{Mode: "send", MaxPerDay: 6, Reminder: 12 * time.Hour, DigestH: 9, Loc: chicago}, s, t.TempDir(), c.now)
	if err != nil {
		t.Fatal(err)
	}
	return m, s, c
}

// A mail in flight holds the mailer's lock for as long as the relay takes
// (up to a minute when it does not answer, and Alertmanager retries). The
// gauges on /metrics must not wait for it: a scrape that hangs makes the
// mailer look down exactly when the mail path is the thing in trouble
// (seen on west after boots, 2026-12).
func TestGaugesDoNotWaitForAMailInFlight(t *testing.T) {
	m, s, _ := newStuck(t)
	if err := m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	seen := m.PipelineLast()
	tk := alert("firing", "slow-disk", "slow")
	tk.Labels["urgency"] = "ticket"
	if err := m.Ticket(Webhook{Version: "4", Alerts: []Alert{tk}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- page(m, alert("firing", "checkout", "fast")) }()
	select {
	case <-s.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the page never reached the relay")
	}

	got := make(chan Gauges, 1)
	go func() { got <- m.Gauges() }()
	select {
	case g := <-got:
		// The state as the last finished call left it: nothing was read
		// between the ticket and the page, so this is what each call
		// published on its way out.
		if g.SentToday != 0 || g.MaxPerDay != 6 || g.OpenTickets != 1 || !g.PipelineLast.Equal(seen) {
			t.Errorf("gauges during the send = %+v, want sent 0, max 6, open 1, pipeline %v", g, seen)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Gauges waited for the mail in flight")
	}

	close(s.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if g := m.Gauges(); g.SentToday != 1 {
		t.Errorf("sent today after the mail = %d, want 1", g.SentToday)
	}
}

// The same through the handler: GET /metrics answers while the relay hangs.
func TestMetricsAnswersWhileTheRelayHangs(t *testing.T) {
	m, s, _ := newStuck(t)
	reg := metrics.NewRegistry()
	registerMailerGauges(reg, m)
	srv := httptest.NewServer(handler(m, reg, nil, nil, nil))
	defer srv.Close()

	done := make(chan error, 1)
	go func() { done <- page(m, alert("firing", "checkout", "fast")) }()
	select {
	case <-s.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("no mail was tried")
	}
	defer func() { close(s.release); <-done }()

	c := &http.Client{Timeout: 20 * time.Second}
	resp, err := c.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatalf("/metrics while a mail is in flight: %v", err)
	}
	defer resp.Body.Close()
	buf := new(strings.Builder)
	b := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(b)
		buf.Write(b[:n])
		if err != nil {
			break
		}
	}
	for _, want := range []string{"unheaded_alert_mailer_sent_today 0", "unheaded_alert_mailer_max_per_day 6", "unheaded_alert_mailer_open_tickets 0"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}

// The day's count rolls over on a scrape with no webhook in between, as it
// did when the gauges read Status.
func TestGaugesRollTheDay(t *testing.T) {
	m, f, c, _ := newTest(t, "send", 3)
	if err := page(m, alert("firing", "checkout", "fast")); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 || m.Gauges().SentToday != 1 {
		t.Fatalf("sent %d, gauge %d, want 1 and 1", len(f.sent), m.Gauges().SentToday)
	}
	c.t = c.t.Add(24 * time.Hour)
	if g := m.Gauges(); g.SentToday != 0 {
		t.Errorf("sent today on the next day = %d, want 0", g.SentToday)
	}
}

// Tickets kept for the digest show at once.
func TestGaugesCountOpenTickets(t *testing.T) {
	m, _, _, _ := newTest(t, "send", 3)
	a := alert("firing", "slow-disk", "slow")
	a.Labels["urgency"] = "ticket"
	if err := m.Ticket(Webhook{Version: "4", Alerts: []Alert{a}}); err != nil {
		t.Fatal(err)
	}
	if g := m.Gauges(); g.OpenTickets != 1 {
		t.Errorf("open tickets = %d, want 1", g.OpenTickets)
	}
}

// Each call that changes the state leaves its own copy for the gauges: with
// a mail in flight right after it, and no read in between, the gauges show
// what that call did.
func TestEachCallPublishes(t *testing.T) {
	tk := alert("firing", "slow-disk", "slow")
	tk.Labels["urgency"] = "ticket"
	cases := []struct {
		name string
		do   func(*Mailer, *stuckSender) error
		ok   func(Gauges) bool
	}{
		{"ticket", func(m *Mailer, _ *stuckSender) error { return m.Ticket(Webhook{Version: "4", Alerts: []Alert{tk}}) },
			func(g Gauges) bool { return g.OpenTickets == 1 }},
		{"pipeline", func(m *Mailer, _ *stuckSender) error { return m.PipelineSeen() },
			func(g Gauges) bool { return !g.PipelineLast.IsZero() }},
		{"page", func(m *Mailer, s *stuckSender) error {
			go func() { <-s.entered; s.release <- struct{}{} }()
			return page(m, alert("firing", "login", "fast"))
		}, func(g Gauges) bool { return g.SentToday == 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, s, _ := newStuck(t)
			if err := tc.do(m, s); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- page(m, alert("firing", "checkout", "fast")) }()
			select {
			case <-s.entered:
			case <-time.After(20 * time.Second):
				t.Fatal("the page never reached the relay")
			}
			if g := m.Gauges(); !tc.ok(g) {
				t.Errorf("gauges with a mail in flight = %+v: the call before it left no copy", g)
			}
			close(s.release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

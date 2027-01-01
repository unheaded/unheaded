// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// looping is a mailer under the main loop, with a clock and ticks of the test's.
type looping struct {
	m      *Mailer
	f      *fakeSender
	now    atomic.Int64
	tick   chan time.Time
	failed chan struct{}
	stop   context.CancelFunc
	code   chan int
}

func startLoop(t *testing.T, at time.Time, s Sender, before func(*Mailer)) *looping {
	t.Helper()
	l := &looping{f: &fakeSender{}, tick: make(chan time.Time), failed: make(chan struct{}, 1), code: make(chan int, 1)}
	l.now.Store(at.Unix())
	if s == nil {
		s = l.f
	}
	var err error
	l.m, err = NewMailer(Settings{Mode: "send", MaxPerDay: 6, Reminder: 12 * time.Hour, DigestH: 9, Loc: chicago}, s, t.TempDir(),
		func() time.Time { return time.Unix(l.now.Load(), 0) })
	if err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(l.m)
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.stop = cancel
	a := &app{m: l.m, ls: &listeners{}, failed: l.failed}
	over := make(chan struct{})
	go func() { l.code <- a.loop(ctx, l.tick); close(over) }()
	t.Cleanup(func() { cancel(); <-over }) // it writes its state last, into a directory that goes next
	return l
}

// next is one more look; the one before it is over when next returns.
func (l *looping) next(t *testing.T) {
	t.Helper()
	select {
	case l.tick <- time.Time{}:
	case <-time.After(20 * time.Second):
		t.Fatal("the main loop takes no tick")
	}
}

func (l *looping) ended(t *testing.T) int {
	t.Helper()
	select {
	case c := <-l.code:
		return c
	case <-time.After(20 * time.Second):
		t.Fatal("the main loop did not end")
		return -1
	}
}

func digests(f *fakeSender) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.sent {
		if strings.Contains(m.Body, "digest-me") {
			n++
		}
	}
	return n
}

func openTicket(t *testing.T) func(*Mailer) {
	return func(m *Mailer) {
		a := alert("firing", "digest-me", "slow")
		if err := m.Ticket(Webhook{Version: "4", Alerts: []Alert{a}}); err != nil {
			t.Error(err)
		}
	}
}

// The day's digest goes by the main loop: at the first look when its hour is
// past, else at the tick after it, and once.
func TestTheMainLoopSendsTheDigest(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2026, 10, d, h, m, 0, 0, chicago) }
	late := startLoop(t, at(20, 9, 5), nil, openTicket(t))
	late.next(t)
	if n := digests(late.f); n != 1 {
		t.Errorf("started after the hour: %d digests at the first look, want 1", n)
	}

	l := startLoop(t, at(20, 8, 58), nil, openTicket(t))
	l.next(t)
	l.next(t)
	if n := digests(l.f); n != 0 {
		t.Fatalf("%d digests before the hour", n)
	}
	l.now.Store(at(20, 9, 1).Unix())
	for range 4 {
		l.next(t)
	}
	if n := digests(l.f); n != 1 {
		t.Errorf("%d digests after the hour, want 1", n)
	}
	l.now.Store(at(21, 9, 1).Unix())
	for range 3 {
		l.next(t)
	}
	if n := digests(l.f); n != 2 {
		t.Errorf("%d digests on the second day, want 2", n)
	}
	l.stop()
	if c := l.ended(t); c != 0 {
		t.Errorf("a clean stop is exit %d", c)
	}
}

// slowRelay holds a mail until it is let go.
type slowRelay struct {
	fakeSender
	entered, release chan struct{}
}

func (s *slowRelay) Send(m Message) error {
	s.entered <- struct{}{}
	<-s.release
	return s.fakeSender.Send(m)
}

// A stop waits for the mail in flight and starts no other.
func TestAStopWaitsForTheMailInFlight(t *testing.T) {
	s := &slowRelay{entered: make(chan struct{}, 4), release: make(chan struct{})}
	at := time.Date(2026, 10, 20, 2, 0, 0, 0, chicago)
	l := startLoop(t, at, s, nil)
	letGo := sync.OnceFunc(func() { close(s.release) })
	t.Cleanup(letGo)
	l.next(t)
	l.now.Store(at.Unix() + 60)
	l.next(t)
	for end := time.Now().Add(20 * time.Second); l.m.LastTick().Unix() != at.Unix()+60; time.Sleep(time.Millisecond) { // the loop waits, and holds nothing
		if time.Now().After(end) {
			t.Fatal("the look did not end")
		}
	}
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- page(l.m, alert("firing", "one", "fast")) }()
	select {
	case <-s.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("no mail was tried")
	}
	l.stop()
	for end := time.Now().Add(20 * time.Second); !l.m.stopping.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the stop did not reach the mailer")
		}
	}
	go func() { second <- page(l.m, alert("firing", "two", "fast")) }()
	select {
	case c := <-l.code:
		t.Fatalf("the program ended (%d) with a mail in flight", c)
	case <-time.After(100 * time.Millisecond):
	}
	letGo()
	if err := <-first; err != nil {
		t.Errorf("the mail in flight: %v", err)
	}
	<-second
	if c := l.ended(t); c != 0 {
		t.Errorf("a clean stop is exit %d", c)
	}
	if n := len(subjects(&s.fakeSender)); n != 1 {
		t.Errorf("%d mails, want the one that was in flight", n)
	}
}

// A listener that stopped serving ends the program, for the unit to start it
// again: a mailer nobody can reach must not run on.
func TestAListenerThatStopsEndsTheProgram(t *testing.T) {
	l := startLoop(t, time.Date(2026, 10, 20, 2, 0, 0, 0, chicago), nil, nil)
	l.next(t)
	l.failed <- struct{}{}
	if c := l.ended(t); c != 1 {
		t.Errorf("exit %d, want 1", c)
	}

	h := newHostEnv(t)
	cfg, code, _, errOut := h.load(t, "--addr", freeAddr(t))
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	a, err := newApp(t.Context(), cfg, h.get, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	a.ls.fatal("webhooks", http.ErrHandlerTimeout)
	a.ls.fatal("webhooks", http.ErrHandlerTimeout) // a second one does not wait
	if len(a.failed) != 1 {
		t.Error("a listener that stopped is not told to the main loop")
	}
}

// The program as the unit starts it: it serves behind its token, looks, and
// ends with 0 at a SIGTERM. In dry-run: no relay is spoken to.
func TestTheProgramServesUntilItIsStopped(t *testing.T) {
	h := newHostEnv(t)
	body := strings.NewReplacer("%MAILER%", "", "%REST%", "", "mode: send", "mode: dry-run").Replace(unitPolicy)
	if err := os.WriteFile(h.env["ALERT_MAILER_POLICY"], []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	var out, errOut bytes.Buffer
	code := make(chan int, 1)
	go func() { code <- run([]string{"--addr", addr}, h.get, &out, &errOut) }()
	c := &http.Client{Timeout: 20 * time.Second}
	get := func(path string) int {
		resp, err := c.Get("http://" + addr + path)
		if err != nil {
			return 0
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for end := time.Now().Add(20 * time.Second); get("/ready") != http.StatusOK; time.Sleep(5 * time.Millisecond) {
		select {
		case c := <-code:
			t.Fatalf("it ended with %d: %s", c, errOut.String())
		default:
		}
		if time.Now().After(end) {
			t.Fatalf("/ready is %d", get("/ready"))
		}
	}
	if s := get("/v1/status"); s != http.StatusUnauthorized {
		t.Errorf("/v1/status without the token is %d, want 401", s)
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-code:
		if c != 0 {
			t.Errorf("a SIGTERM is exit %d: %s", c, errOut.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a SIGTERM did not end it")
	}
	if n := h.relay.accepted.Load(); n != 0 {
		t.Errorf("a dry run spoke to the relay %d times", n)
	}
}

// What the mailer is built with reaches it: the registry the daily line names
// signals from, the counter of its mails, the role on /metrics, the date the
// beats' certificate ends, and the publisher of alerts.critical.
func TestTheProgramIsBuiltWhole(t *testing.T) {
	h := newHostEnv(t)
	h.beats(t, "west", "primary", "")
	hung := blackHole(t)
	hungEnv(t, hung, hung, hung)
	for _, k := range []string{"WOTAN_ADDR", "WOTAN_GRPC_ADDR", "AUTH_KEY_FILE", "ALERTS_SIGNING_KEY_FILE", "ALERTMANAGER_URL"} {
		h.env[k] = os.Getenv(k)
	}
	h.env["ALERT_MAILER_BEAT_ADDR"] = freeAddr(t)
	h.env["ALERT_MAILER_REGISTRY"], h.env["ALERT_MAILER_LOG_SOURCES"] = "/x/expectations.yaml", "/x/sources.yaml"
	cfg, code, _, errOut := h.load(t, "--addr", freeAddr(t))
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	a, err := newApp(t.Context(), cfg, h.get, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if a.m.registry.registry != "/x/expectations.yaml" {
		t.Errorf("the mailer reads the registry %q", a.m.registry.registry)
	}
	if a.probe.certUntil.IsZero() || !a.probe.certUntil.Equal(cfg.beat.certUntil) {
		t.Errorf("/ready looks at a certificate that ends %v, not %v", a.probe.certUntil, cfg.beat.certUntil)
	}
	text := func() string {
		rec := httptest.NewRecorder()
		a.ls.endpoints[0].srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return rec.Body.String()
	}
	// Every outcome a rule counts is there at 0 before the first mail: a
	// counter born at 1 after a restart shows Prometheus no rise.
	for _, u := range []string{"page", "ticket"} {
		for _, o := range []string{"sent", "failed", "unconfirmed", "capped-hour"} {
			if want := fmt.Sprintf("unheaded_alert_mailer_messages_total{outcome=%q,urgency=%q} 0\n", o, u); !strings.Contains(text(), want) {
				t.Errorf("/metrics does not start with %s", want)
			}
		}
	}
	a.m.count("page", "sent")
	for _, want := range []string{`unheaded_alert_mailer_messages_total{outcome="sent",urgency="page"} 1`, `unheaded_alert_mailer_role{role="primary"} 1`, "unheaded_alert_mailer_role_conflict 0"} {
		if !strings.Contains(text(), want) {
			t.Errorf("/metrics does not hold %s", want)
		}
	}
	for end := time.Now().Add(30 * time.Second); !strings.Contains(text(), "alert_mailer_critical_publish_errors_total"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("alerts.critical has no publisher")
		}
	}
}

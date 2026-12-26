// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/crypto/mlsig/mlsigtest"
	"unheaded/pkg/metrics"
	wotanClient "unheaded/pkg/wotan-client"
)

// Case (d) of S-MONITOR-MONITORS: on 2026-12-23 the mailer started before
// Wotan and its /metrics never answered, so the one program that mails could
// not be seen to be alive. Nothing the mailer serves may wait for the bus, for
// Alertmanager's API or for the relay: each of those legs has a deadline of
// its own, and the mail decision is made before any of them is asked.

// blackHole listens, takes every connection and never answers on it.
func blackHole(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	return l.Addr().String()
}

// refusing is an address nothing listens on.
func refusing(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// hungEnv gives the mailer a bus and an Alertmanager at the two addresses, as
// the compose entry does, with real keys so that a publish is tried.
func hungEnv(t *testing.T, wotanHTTP, wotanGRPC, alertmanager string) {
	t.Helper()
	f := authtest.New(t, "wotan", "alert-mailer")
	keyFile := filepath.Join(t.TempDir(), "alerts-critical.key")
	mlsigtest.WriteKey(t, keyFile, mlsigtest.NewKey(t), 0o400)
	t.Setenv("WOTAN_ADDR", "http://"+wotanHTTP)
	t.Setenv("WOTAN_GRPC_ADDR", wotanGRPC)
	t.Setenv("UNHEADED_TLS_ENABLED", "")
	t.Setenv("UNHEADED_TLS_CA_CERT", "")
	t.Setenv("UNHEADED_TLS_CERT", "")
	t.Setenv("UNHEADED_TLS_KEY_FILE", "")
	t.Setenv("UNHEADED_GRPC_TLS", "")
	t.Setenv("AUTH_KEY_FILE", filepath.Join(f.Keys, "alert-mailer.key"))
	t.Setenv("ALERTS_SIGNING_KEY_FILE", keyFile)
	t.Setenv("ALERTMANAGER_URL", "http://"+alertmanager)
	t.Cleanup(func() { wotanClient.SetServiceIdentity(nil) })
}

func TestNothingServedWaitsForWotan(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out one publish deadline")
	}
	for _, tc := range []struct {
		name string
		addr func(*testing.T) string
	}{
		{"a bus that accepts and never answers", blackHole},
		{"a bus that refuses", refusing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hungEnv(t, tc.addr(t), tc.addr(t), tc.addr(t))
			reg := metrics.NewRegistry()
			m, f, _, _ := newTest(t, "send", 6)
			registerMailerGauges(reg, m)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// As main does: the publisher is built beside the listeners. Its
			// first snapshot asks the hung Alertmanager.
			started := time.Now()
			slot := startCrit(ctx, os.Getenv, reg, time.Hour)
			if d := time.Since(started); d > 500*time.Millisecond {
				t.Fatalf("the start waited %s for the bus", d)
			}
			srv := httptest.NewServer(handler(m, reg, slot, nil, nil))
			defer srv.Close()

			c := &http.Client{Timeout: 2 * time.Second}
			get := func(path string) {
				t.Helper()
				resp, err := c.Get(srv.URL + path)
				if err != nil {
					t.Fatalf("GET %s with the bus hung: %v", path, err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("GET %s: %d", path, resp.StatusCode)
				}
			}
			// A critical alert in each webhook: every one is owed to the bus.
			body := `{"version":"4","status":"firing","alerts":[{"status":"firing","fingerprint":"fp-PATH",` +
				`"labels":{"alertname":"ErrorBudgetBurn","slo":"checkout-PATH","tier":"fast","severity":"critical","host":"west"},` +
				`"annotations":{"summary":"SLO checkout: down"},"startsAt":"2026-10-20T06:55:00Z"}]}`
			post := func(path string) {
				t.Helper()
				b := strings.ReplaceAll(body, "PATH", strings.TrimPrefix(path, "/v1/alerts/"))
				resp, err := c.Post(srv.URL+path, "application/json", strings.NewReader(b))
				if err != nil {
					t.Fatalf("POST %s with the bus hung: %v", path, err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusNoContent {
					t.Errorf("POST %s: %d", path, resp.StatusCode)
				}
			}
			for range 3 {
				get("/metrics")
				get("/health")
				get("/ready")
				post("/v1/alerts/page")
				post("/v1/alerts/ticket")
				post("/v1/alerts/pipeline")
			}

			// Mail is unaffected: the page was mailed, once.
			if got := subjects(f); len(got) != 1 || !strings.Contains(got[0], "checkout-page") {
				t.Errorf("mails with the bus hung = %q, want the one page", got)
			}
			if m.PipelineLast().IsZero() || m.Gauges().OpenTickets != 1 {
				t.Errorf("the receipt or the ticket was lost: pipeline %v, open %d", m.PipelineLast(), m.Gauges().OpenTickets)
			}
			// The publisher exists once its client has given up its first
			// probe of the bus. From then on each notification is owed to the
			// bus, the webhooks still answer at once, and the publisher says
			// what it could not do.
			deadline := time.Now().Add(10 * time.Second)
			var crit *critPublisher
			for crit = slot.p.Load(); crit == nil; crit = slot.p.Load() {
				if time.Now().After(deadline) {
					t.Fatal("the publisher was never built")
				}
				time.Sleep(20 * time.Millisecond)
			}
			closeSink(t, crit)
			if crit.sink == nil {
				t.Fatal("the publisher has no sink: nothing would be tried")
			}
			for range 3 {
				post("/v1/alerts/ticket")
				post("/v1/alerts/pipeline")
				get("/metrics")
			}
			deadline = time.Now().Add(critPublishTimeout + 10*time.Second)
			for crit.errors.Value() == 0 {
				if time.Now().After(deadline) {
					t.Fatal("no publish error was counted: a hung bus is not seen")
				}
				time.Sleep(50 * time.Millisecond)
			}
			if crit.published.Value() != 0 {
				t.Errorf("published %v to a bus that does not answer", crit.published.Value())
			}
			get("/metrics")
		})
	}
}

// stuckSink is a bus that never answers a publish until released.
type stuckSink struct {
	mu      sync.Mutex
	waiting int
	release chan struct{}
}

func (s *stuckSink) Publish(ctx context.Context, _ []byte) error {
	s.mu.Lock()
	s.waiting++
	s.mu.Unlock()
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return ctx.Err()
}

func (s *stuckSink) inFlight() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waiting
}

// A bus that hangs must not collect a goroutine for every notification
// Alertmanager sends while it lasts: at most critObserveMax wait at once, the
// rest are counted as failed, and the set the next snapshot publishes still
// holds every alert.
func TestAHungBusHoldsABoundedNumberOfNotifications(t *testing.T) {
	sink := &stuckSink{release: make(chan struct{})}
	p := newCritPublisher(sink, metrics.NewRegistry())
	const sent = critObserveMax + 40
	done := make(chan struct{})
	go func() {
		for i := range sent {
			p.ObserveAsync(critHook("firing", "critical", "fp"+string(rune('a'+i%26))+string(rune('a'+i/26))))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ObserveAsync waited for the bus")
	}
	deadline := time.Now().Add(2 * time.Second)
	for sink.inFlight() < critObserveMax && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := sink.inFlight(); got != critObserveMax {
		t.Errorf("%d publishes wait on the hung bus, want %d", got, critObserveMax)
	}
	if got := p.errors.Value(); got != sent-critObserveMax {
		t.Errorf("%v notifications counted as failed, want %d", got, sent-critObserveMax)
	}
	p.mu.Lock()
	n := len(p.active)
	p.mu.Unlock()
	if n != sent {
		t.Errorf("the firing set holds %d alerts, want all %d: a dropped publish must not lose the alert", n, sent)
	}
	close(sink.release)
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package health

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConsensusThreshold(t *testing.T) {
	// Two-thirds consensus — hardcoded, not configurable
	if ConsensusThreshold < 0.666 || ConsensusThreshold > 0.667 {
		t.Errorf("ConsensusThreshold should be 2/3, got %f", ConsensusThreshold)
	}
}

func TestCheckService_Healthy(t *testing.T) {
	// Create a mock healthy service
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	akira := NewAkira("test-node", []ServiceTarget{
		{Name: "test-svc", Host: "127.0.0.1", Port: 0, HealthPath: "/health"},
	})

	// Parse the test server's port
	report := akira.CheckService(ServiceTarget{
		Name: "test-svc", Host: srv.Listener.Addr().(*net.TCPAddr).IP.String(),
		Port: srv.Listener.Addr().(*net.TCPAddr).Port, HealthPath: "/",
	})

	if !report.Healthy {
		t.Errorf("Expected healthy, got unhealthy: %s", report.Error)
	}
	if report.Service != "test-svc" {
		t.Errorf("Expected service=test-svc, got %s", report.Service)
	}
	if report.Reporter != "test-node" {
		t.Errorf("Expected reporter=test-node, got %s", report.Reporter)
	}
}

func TestCheckService_Unhealthy(t *testing.T) {
	akira := NewAkira("test-node", nil)

	// Check a port that's definitely not listening
	report := akira.CheckService(ServiceTarget{
		Name: "dead-svc", Host: "127.0.0.1", Port: 1, HealthPath: "/health",
	})

	if report.Healthy {
		t.Error("Expected unhealthy for unreachable service")
	}
	if report.Error == "" {
		t.Error("Expected error message for unhealthy service")
	}
}

func TestAkiraRunCancellation(t *testing.T) {
	akira := NewAkira("test-node", nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		akira.Run(ctx)
		close(done)
	}()

	// Cancel immediately
	cancel()

	select {
	case <-done:
		// Good — Run returned
	case <-time.After(5 * time.Second):
		t.Fatal("Akira.Run did not stop after context cancellation")
	}
}

// Sweeps counts COMPLETED sweeps only: /ready depends on it, and a count that
// moved before the last target was checked would report ready with a
// partially filled state map.
func TestSweeps_CountsCompletedSweeps(t *testing.T) {
	var seenDuring uint64
	var a *Akira
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		seenDuring = a.Sweeps()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	a = NewAkira("node-1", []ServiceTarget{{Name: "svc", Host: "127.0.0.1", Port: srv.Listener.Addr().(*net.TCPAddr).Port, HealthPath: "/"}})
	if got := a.Sweeps(); got != 0 {
		t.Fatalf("Sweeps before any sweep = %d, want 0", got)
	}
	if at := a.LastSweep(); !at.IsZero() {
		t.Fatalf("LastSweep before any sweep = %s, want none", at)
	}
	before := time.Now()
	a.CheckAll()
	if at := a.LastSweep(); at.Before(before) || time.Since(at) > time.Minute {
		t.Fatalf("LastSweep = %s, want the end of the sweep", at)
	}
	if seenDuring != 0 {
		t.Fatalf("Sweeps during the first sweep = %d, want 0", seenDuring)
	}
	if got := a.Sweeps(); got != 1 {
		t.Fatalf("Sweeps after one sweep = %d, want 1", got)
	}
	first := a.LastSweep()
	a.CheckAll()
	if !a.LastSweep().After(first) {
		t.Fatal("LastSweep did not move with the second sweep")
	}
	if got := a.Sweeps(); got != 2 {
		t.Fatalf("Sweeps after two sweeps = %d, want 2", got)
	}
}

// Akira tallies its own checks and other reporters' reports together, calls
// OnSeverityChange once per change of band, and OnAlert while a service is
// at the two-thirds threshold.
func TestAkira_ConsensusAcrossReporters(t *testing.T) {
	a := NewAkira("west", nil)
	var changes []string
	var alerts []string
	a.OnSeverityChange(func(v Verdict) { changes = append(changes, v.Service+":"+string(v.Severity)) })
	a.OnAlert(func(v Verdict) { alerts = append(alerts, v.Service) })

	now := time.Now()
	a.Record(HealthReport{Service: "wotan", Reporter: "west", Healthy: false, Timestamp: now})
	a.Record(HealthReport{Service: "wotan", Reporter: "east", Healthy: true, Timestamp: now})
	a.EvaluateConsensus() // 1 of 2: ERROR, below threshold
	a.EvaluateConsensus() // unchanged: no second change callback
	if fmt.Sprint(changes) != "[wotan:ERROR]" || len(alerts) != 0 {
		t.Fatalf("changes %v alerts %v, want [wotan:ERROR] and none", changes, alerts)
	}

	a.Record(HealthReport{Service: "wotan", Reporter: "east", Healthy: false, Timestamp: now.Add(time.Second)})
	got := a.EvaluateConsensus() // 2 of 2: PANIC, remediate
	if len(got) != 1 || got[0].Reporters != 2 || !got[0].Remediate {
		t.Fatalf("alerts %+v, want wotan with 2 reporters", got)
	}
	if fmt.Sprint(changes) != "[wotan:ERROR wotan:PANIC]" || fmt.Sprint(alerts) != "[wotan]" {
		t.Errorf("changes %v alerts %v", changes, alerts)
	}
	if st := a.GetStates()["wotan"]; st.Severity != SeverityPanic || st.Failing != 2 {
		t.Errorf("GetStates wotan = %+v", st)
	}
}

// One reporter failing a check five times is one vote, not 5/5 = 100 %.
func TestAkira_OwnChecksAreOneVote(t *testing.T) {
	a := NewAkira("west", []ServiceTarget{{Name: "dead", Host: "127.0.0.1", Port: 1}})
	for i := 0; i < 5; i++ {
		a.CheckAll()
	}
	a.Record(HealthReport{Service: "dead", Reporter: "east", Healthy: true, Timestamp: time.Now()})
	a.Record(HealthReport{Service: "dead", Reporter: "north", Healthy: true, Timestamp: time.Now()})
	if got := a.EvaluateConsensus(); len(got) != 0 {
		t.Errorf("alerts %+v, want none: 1 of 3 reporters failing", got)
	}
	if st := a.GetStates()["dead"]; st.Reporters != 3 || st.Failing != 1 || st.Severity != SeverityWarn {
		t.Errorf("dead = %+v, want 1 of 3, WARN", st)
	}
}

// Targets that hang are waited for together: one after the other, enough of
// them outlast ReportFreshness and the first votes are gone before the tally.
func TestCheckAll_ChecksTargetsTogether(t *testing.T) {
	const n = 3
	var in sync.WaitGroup
	in.Add(n)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in.Done()
		all := make(chan struct{})
		go func() { in.Wait(); close(all) }()
		select {
		case <-all: // every target is being checked at this moment
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	var targets []ServiceTarget
	for i := range n {
		targets = append(targets, ServiceTarget{Name: fmt.Sprintf("svc-%d", i), Host: "127.0.0.1", Port: port, Scheme: "http"})
	}
	a := NewAkira("node-1", targets)
	var order []string
	a.OnReport(func(r HealthReport) { order = append(order, r.Service) })
	for _, r := range a.CheckAll() {
		if !r.Healthy {
			t.Errorf("%s: %s", r.Service, r.Error)
		}
	}
	if got := fmt.Sprint(order); got != "[svc-0 svc-1 svc-2]" {
		t.Errorf("reported %s, want target order", got)
	}
}

// Only a 200 is healthy; a service that answers otherwise is failing, and the
// report says with what.
func TestCheckService_OtherAnswersAreFailing(t *testing.T) {
	for _, code := range []int{http.StatusNoContent, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/health" {
				t.Errorf("asked for %s, want /health", r.URL.Path)
			}
			w.WriteHeader(code)
		}))
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		r := NewAkira("n", nil).CheckService(ServiceTarget{Name: "svc", Host: "127.0.0.1", Port: port, Scheme: "http"})
		srv.Close()
		if r.Healthy || r.Error != fmt.Sprintf("HTTP %d", code) {
			t.Errorf("%d: %+v", code, r)
		}
	}
}

// Once nobody votes on a service it has no verdict, and the first vote after
// that is a change again, whatever the band was.
func TestAkira_AServiceNobodyReportsIsForgotten(t *testing.T) {
	a := NewAkira("west", nil)
	var changes int
	a.OnSeverityChange(func(Verdict) { changes++ })
	bad := HealthReport{Service: "wotan", Reporter: "east", Timestamp: time.Now()}
	a.Record(bad)
	a.EvaluateConsensus()
	a.ballot.Tally(time.Now().Add(ReportFreshness + time.Minute))
	if got := a.EvaluateConsensus(); len(got) != 0 || len(a.GetStates()) != 0 {
		t.Fatalf("alerts %+v, states %+v, want none", got, a.GetStates())
	}
	a.Record(bad)
	if a.EvaluateConsensus(); changes != 2 {
		t.Errorf("%d changes, want 2", changes)
	}
}

// A sweep has at most maxParallelChecks checks out at once.
func TestCheckAll_ChecksAreBounded(t *testing.T) {
	var out, most atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		n := out.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		out.Add(-1)
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	var targets []ServiceTarget
	for i := range 4 * maxParallelChecks {
		targets = append(targets, ServiceTarget{Name: fmt.Sprintf("svc-%d", i), Host: "127.0.0.1", Port: port, Scheme: "http"})
	}
	if got := len(NewAkira("n", targets).CheckAll()); got != len(targets) {
		t.Fatalf("%d reports, want %d", got, len(targets))
	}
	if most.Load() > maxParallelChecks {
		t.Errorf("%d checks at once, want at most %d", most.Load(), maxParallelChecks)
	}
}

// OnClear ends a run of alerts: when the service is below the threshold
// without leaving its band, and when its votes have expired. It says nothing
// of a service that was not at the threshold.
func TestAkira_AnOutageEnds(t *testing.T) {
	a := NewAkira("west", nil)
	var cleared []string
	a.OnClear(func(svc string) { cleared = append(cleared, svc) })
	vote := func(failing int) {
		for i := range 8 {
			a.Record(HealthReport{Service: "wotan", Reporter: fmt.Sprint(i), Healthy: i >= failing, Timestamp: time.Now()})
		}
		a.Record(HealthReport{Service: "fine", Reporter: "x", Healthy: true, Timestamp: time.Now()})
		a.EvaluateConsensus()
	}
	vote(6)
	before := a.GetStates()["wotan"].Severity
	vote(6)
	if len(cleared) != 0 {
		t.Fatalf("cleared %q while at the threshold", cleared)
	}
	vote(5)
	if after := a.GetStates()["wotan"].Severity; after != before {
		t.Fatalf("the band went from %s to %s: this is not a partial recovery", before, after)
	}
	vote(5)
	if fmt.Sprint(cleared) != "[wotan]" {
		t.Fatalf("a partial recovery cleared %q", cleared)
	}
	vote(6)
	a.ballot.Tally(time.Now().Add(ReportFreshness + time.Minute))
	a.EvaluateConsensus()
	a.EvaluateConsensus()
	if fmt.Sprint(cleared) != "[wotan wotan]" {
		t.Errorf("expired votes: cleared %q", cleared)
	}
}

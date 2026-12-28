// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package rollback

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Failures trigger a rollback at the threshold and past the grace period,
// not before, not for an unwatched deployment and not after Stop.
func TestAutoRollbackMonitor_When(t *testing.T) {
	for name, c := range map[string]struct {
		cfg      AutoRollbackConfig
		watch    string
		failures int
		stop     bool
		want     bool
	}{
		"at the threshold":    {AutoRollbackConfig{Enabled: true, HealthCheckFailures: 2}, "dep-current", 2, false, true},
		"below it":            {AutoRollbackConfig{Enabled: true, HealthCheckFailures: 3}, "dep-current", 2, false, false},
		"in the grace period": {AutoRollbackConfig{Enabled: true, HealthCheckFailures: 1, GracePeriod: time.Hour}, "dep-current", 2, false, false},
		"disabled":            {AutoRollbackConfig{HealthCheckFailures: 1}, "dep-current", 2, false, false},
		"not watched":         {AutoRollbackConfig{Enabled: true, HealthCheckFailures: 1}, "dep-other", 2, false, false},
		"after Stop, twice":   {AutoRollbackConfig{Enabled: true, HealthCheckFailures: 1}, "dep-current", 2, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _, updater, _ := setupTestManager()
			mon := NewAutoRollbackMonitor(mgr, &c.cfg)
			mon.OnError = func(id string, err error) { t.Errorf("OnError(%s): %v", id, err) }
			mon.Watch(c.watch, "svc-a")
			if c.stop {
				mon.Stop()
				mon.Stop()
			}
			for range c.failures {
				mon.RecordHealthCheckFailure(context.Background(), "dep-current")
			}
			mgr.mu.RLock()
			var id string
			for id = range mgr.rollbacks {
			}
			n := len(mgr.rollbacks)
			mgr.mu.RUnlock()
			if !c.want {
				if n != 0 {
					t.Errorf("%d rollback(s) began", n)
				}
				return
			}
			if n != 1 {
				t.Fatalf("%d rollbacks, want 1", n)
			}
			rb := waitForRollbackState(t, mgr, id, RollbackStateCompleted, 30*time.Second)
			if rb.Reason != RollbackReasonHealthCheck || len(updater.calls) != 1 || updater.calls[0].Version != "v1" {
				t.Errorf("rollback %+v, updates %+v", rb, updater.calls)
			}
		})
	}
}

// A rollback that could not start is told to OnError, not lost.
func TestAutoRollbackMonitor_OnError(t *testing.T) {
	mgr, lookup, _, _ := setupTestManager()
	delete(lookup.previous, "svc-a:dep-current")
	mon := NewAutoRollbackMonitor(mgr, &AutoRollbackConfig{Enabled: true, HealthCheckFailures: 1})
	var got []string
	mon.OnError = func(id string, err error) { got = append(got, fmt.Sprint(id, ": ", err)) }
	mon.Watch("dep-current", "svc-a")
	mon.RecordHealthCheckFailure(context.Background(), "dep-current")
	if len(got) != 1 {
		t.Fatalf("OnError heard %q, want one", got)
	}
}

// Callbacks hear a rollback begin and complete, each with its own copy.
func TestManager_CallbacksHearBothEnds(t *testing.T) {
	mgr, _, updater, _ := setupTestManager()
	updater.release = make(chan struct{})
	heard := make(chan RollbackState, 4)
	mgr.AddCallback(func(_ context.Context, rb *Rollback) error {
		heard <- rb.State
		rb.State = "changed by the callback"
		return nil
	})
	rb, err := mgr.Rollback(context.Background(), &RollbackRequest{DeploymentID: "dep-current"})
	if err != nil {
		t.Fatal(err)
	}
	next := func() RollbackState {
		select {
		case s := <-heard:
			return s
		case <-time.After(30 * time.Second):
			t.Fatal("the callback heard nothing")
			return ""
		}
	}
	if s := next(); s != RollbackStateRunning {
		t.Errorf("first %q, want running", s)
	}
	if !mgr.IsRollbackInProgress("svc-a") || mgr.IsRollbackInProgress("svc-b") {
		t.Error("in progress: want svc-a only")
	}
	close(updater.release)
	if s := next(); s != RollbackStateCompleted {
		t.Errorf("then %q, want completed", s)
	}
	waitForRollbackState(t, mgr, rb.ID, RollbackStateCompleted, 30*time.Second)
}

// A page past the end is empty; it used to be the first page again.
func TestHistory_Query_Pages(t *testing.T) {
	h := NewHistory(10)
	t0 := time.Now()
	for i := range 5 {
		h.AddDeployment(&HistoryEntry{DeploymentID: fmt.Sprint(i), ServiceName: "svc-a", StartedAt: t0.Add(time.Duration(i) * time.Second)})
	}
	for offset, want := range map[int]string{0: "43", 2: "21", 4: "0", 5: "", 9: ""} {
		res, err := h.Query(&HistoryQuery{ServiceName: "svc-a", Offset: offset, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, e := range res.Entries {
			got += e.DeploymentID
		}
		if got != want {
			t.Errorf("offset %d: %q, want %q (newest first)", offset, got, want)
		}
	}
}

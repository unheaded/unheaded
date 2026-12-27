// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package rollback

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// gateLookup holds every GetPrevious until n callers are in it, so all of
// them have passed the first "is one running" check.
type gateLookup struct {
	*mockDeploymentLookup
	wg *sync.WaitGroup
}

func (g gateLookup) GetPrevious(ctx context.Context, svc, id string) (*DeploymentInfo, error) {
	g.wg.Done()
	g.wg.Wait()
	return g.mockDeploymentLookup.GetPrevious(ctx, svc, id)
}

func TestManager_TwoCallersGetOneRollback(t *testing.T) {
	_, lookup, updater, shifter := setupTestManager()
	updater.release = make(chan struct{})
	var in sync.WaitGroup
	in.Add(2)
	mgr := NewManager(gateLookup{lookup, &in}, updater, shifter)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := mgr.Rollback(context.Background(), &RollbackRequest{DeploymentID: "dep-current"})
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	close(updater.release)
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), ErrRollbackInProgress) {
		t.Fatalf("two rollbacks of one service: %v / %v, want one refused", a, b)
	}
}

// ctxUpdater works until its context ends, as the Cuirass driver does.
type ctxUpdater struct {
	started, leave chan struct{}
}

func (u *ctxUpdater) Update(ctx context.Context, _, _, _ string, _ int) error {
	close(u.started)
	<-ctx.Done()
	<-u.leave
	return ctx.Err()
}

// Cancel used to change the label only: the work ran on, a second rollback
// could start beside it, and the state went back to "completed".
func TestManager_CancelStopsTheWork(t *testing.T) {
	_, lookup, _, shifter := setupTestManager()
	u := &ctxUpdater{started: make(chan struct{}), leave: make(chan struct{})}
	mgr := NewManager(lookup, u, shifter)
	rb, err := mgr.Rollback(context.Background(), &RollbackRequest{DeploymentID: "dep-current"})
	if err != nil {
		t.Fatal(err)
	}
	<-u.started
	if err := mgr.Cancel(context.Background(), rb.ID); err != nil {
		t.Fatal(err)
	}
	if !mgr.IsRollbackInProgress("svc-a") {
		t.Error("the service is free although the cancelled work has not stopped")
	}
	close(u.leave) // Update returns only if Cancel ended its context
	deadline := time.Now().Add(30 * time.Second)
	for mgr.IsRollbackInProgress("svc-a") {
		if time.Now().After(deadline) {
			t.Fatal("the cancelled rollback never stopped")
		}
		time.Sleep(time.Millisecond)
	}
	got, err := mgr.Status(context.Background(), rb.ID)
	if err != nil || got.State != RollbackStateCancelled || got.Error == "" {
		t.Fatalf("after Cancel: %+v (%v)", got, err)
	}
	if h, _ := mgr.GetByService(context.Background(), "svc-a"); len(h) != 1 {
		t.Errorf("history has %d entries, want the cancelled one", len(h))
	}
}

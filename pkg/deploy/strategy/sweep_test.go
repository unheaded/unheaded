// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package strategy

import (
	"context"
	"errors"
	"testing"
	"time"
)

func failingCanary(d *testDriver, id string) *ExecuteParams {
	d.analysis = func(*AnalysisRequest) (*AnalysisResult, error) {
		return &AnalysisResult{Pass: false, ShouldRollback: true, Message: "bad"}, nil
	}
	return &ExecuteParams{DeploymentID: id, ServiceName: "svc", CurrentVersion: "v1", TargetVersion: "v2", Replicas: 1,
		Config: &Config{Type: TypeCanary, Steps: []CanaryStep{{Weight: 50, Analysis: true}, {Weight: 100}},
			HealthCheck: &HealthCheckConfig{Interval: time.Millisecond}},
		Instances: []Instance{{ID: "s-1", Version: "v1", State: InstanceRunning, Healthy: true}},
		Callbacks: d.callbacks()}
}

// RolledBack means it is undone. With traffic still on the canary, or the
// canary still there, it is not, and the caller must not stop looking.
func TestCanary_AnUnfinishedRollbackIsNotRolledBack(t *testing.T) {
	stable := Instance{ID: "s-1", Version: "v1", State: InstanceRunning, Healthy: true}

	d := newTestDriver(stable)
	p := failingCanary(d, "shift-back-fails")
	shift := p.Callbacks.OnTrafficShift
	p.Callbacks.OnTrafficShift = func(ctx context.Context, sp *TrafficShiftParams) error {
		if sp.NewVersion == "v1" {
			return errors.New("cuirass is away")
		}
		return shift(ctx, sp)
	}
	res, err := NewCanaryStrategy().Execute(context.Background(), p)
	if err == nil || res.RolledBack || res.Success {
		t.Errorf("traffic never went back: err %v, result %+v", err, res)
	}

	d = newTestDriver(stable)
	p = failingCanary(d, "delete-fails")
	p.Callbacks.OnInstanceDelete = func(context.Context, string) error { return errors.New("cuirass is away") }
	res, err = NewCanaryStrategy().Execute(context.Background(), p)
	if err == nil || res.RolledBack || res.Success {
		t.Errorf("the canary is still there: err %v, result %+v", err, res)
	}
}

// A first deployment has no stable side: deleting the canary undoes it.
func TestCanary_FirstDeploymentRollsBackWithoutAStableSide(t *testing.T) {
	d := newTestDriver()
	p := failingCanary(d, "first")
	p.Instances, p.CurrentVersion = nil, ""
	shift := p.Callbacks.OnTrafficShift
	p.Callbacks.OnTrafficShift = func(ctx context.Context, sp *TrafficShiftParams) error {
		if sp.NewVersion == "" {
			return errors.New("no healthy instance of version \"\"")
		}
		return shift(ctx, sp)
	}
	res, err := NewCanaryStrategy().Execute(context.Background(), p)
	if !errors.Is(err, ErrRollbackRequired) || !res.RolledBack {
		t.Errorf("err %v, result %+v", err, res)
	}
	if got := d.versions(); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
}

// Rollback of a canary that was promoted before the cancel took hold.
func TestCanary_RollbackAfterPromotionIsAnError(t *testing.T) {
	d := newTestDriver(Instance{ID: "s-1", Version: "v1", State: InstanceRunning, Healthy: true})
	p := failingCanary(d, "late")
	d.analysis = func(*AnalysisRequest) (*AnalysisResult, error) { return &AnalysisResult{Pass: true}, nil }
	deleting, release := make(chan struct{}), make(chan struct{})
	del := p.Callbacks.OnInstanceDelete
	p.Callbacks.OnInstanceDelete = func(ctx context.Context, id string) error { // only stable is deleted here
		close(deleting)
		<-release
		return del(ctx, id)
	}
	s := NewCanaryStrategy()
	go func() { _, _ = s.Execute(context.Background(), p) }()
	<-deleting
	s.mu.RLock()
	dep := s.deployments["late"]
	s.mu.RUnlock()
	inner := dep.cancel
	dep.cancel = func() { inner(); close(release) } // Rollback has found the deployment and cancels it
	if err := s.Rollback(context.Background(), &RollbackParams{DeploymentID: "late", ServiceName: "svc", Replicas: 1, TargetVersion: "v1"}); err == nil {
		t.Error("Rollback said nothing although v2 was promoted")
	}
}

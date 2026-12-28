// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package strategy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// refuseEnded makes every callback fail once its context has ended, as an
// HTTP client's would.
func refuseEnded(cb *Callbacks) *Callbacks {
	create, del, shift := cb.OnInstanceCreate, cb.OnInstanceDelete, cb.OnTrafficShift
	cb.OnInstanceCreate = func(ctx context.Context, p *InstanceParams) (*Instance, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return create(ctx, p)
	}
	cb.OnInstanceDelete = func(ctx context.Context, id string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return del(ctx, id)
	}
	cb.OnTrafficShift = func(ctx context.Context, p *TrafficShiftParams) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return shift(ctx, p)
	}
	return cb
}

// The thresholds decide, whatever the analysis itself concluded; so do an
// analysis that fails and one that says nothing. The canary goes back alone.
func TestCanary_WhatSendsItBack(t *testing.T) {
	limits := AnalysisConfig{ErrorRateThreshold: 0.01, SuccessRateThreshold: 0.99, LatencyP99Threshold: 100 * time.Millisecond}
	pass := func(m AnalysisMetrics) func(*AnalysisRequest) (*AnalysisResult, error) {
		return func(*AnalysisRequest) (*AnalysisResult, error) { return &AnalysisResult{Pass: true, Metrics: &m}, nil }
	}
	for name, c := range map[string]struct {
		f    func(*AnalysisRequest) (*AnalysisResult, error)
		back bool
	}{
		"at every limit":     {pass(AnalysisMetrics{ErrorRate: 0.01, SuccessRate: 0.99, LatencyP99: 100 * time.Millisecond}), false},
		"errors over":        {pass(AnalysisMetrics{ErrorRate: 0.011, SuccessRate: 1}), true},
		"successes under":    {pass(AnalysisMetrics{SuccessRate: 0.989}), true},
		"p99 over":           {pass(AnalysisMetrics{SuccessRate: 1, LatencyP99: 101 * time.Millisecond}), true},
		"the analysis fails": {func(*AnalysisRequest) (*AnalysisResult, error) { return nil, errors.New("no metrics") }, true},
		"no result":          {func(*AnalysisRequest) (*AnalysisResult, error) { return nil, nil }, true},
		"no pass":            {func(*AnalysisRequest) (*AnalysisResult, error) { return &AnalysisResult{}, nil }, true},
		"pass, but go back": {func(*AnalysisRequest) (*AnalysisResult, error) {
			return &AnalysisResult{Pass: true, ShouldRollback: true}, nil
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTestDriver(v1Instances(1)...)
			d.analysis = c.f
			p := params(TypeCanary, d.callbacks(), v1Instances(1))
			p.Replicas = 1
			p.Config.Steps = []CanaryStep{{Weight: 50, Analysis: true}, {Weight: 100}}
			p.Config.Analysis = &limits
			res, err := NewCanaryStrategy().Execute(context.Background(), p)
			if c.back {
				if !errors.Is(err, ErrRollbackRequired) || res.Success || !res.RolledBack {
					t.Errorf("err %v, result %+v", err, res)
				}
				last := d.shifts[len(d.shifts)-1]
				if v := d.versions(); !slices.Equal(v, []string{"v1"}) || last.NewVersion != "v1" || last.Weight != 100 {
					t.Errorf("live %v, last shift %+v; want all on v1", v, last)
				}
				return
			}
			if err != nil || !res.Success {
				t.Errorf("err %v, result %+v", err, res)
			}
		})
	}
}

// A cancelled canary is undone on a context the cancel cannot reach.
func TestCanary_CancelledIsUndone(t *testing.T) {
	d := newTestDriver(v1Instances(2)...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.analysis = func(*AnalysisRequest) (*AnalysisResult, error) { cancel(); return &AnalysisResult{Pass: true}, nil }
	p := params(TypeCanary, refuseEnded(d.callbacks()), v1Instances(2))
	p.Config.Steps = []CanaryStep{{Weight: 50, Analysis: true}, {Weight: 100}}
	res, err := NewCanaryStrategy().Execute(ctx, p)
	if !errors.Is(err, context.Canceled) || res.Success || !res.RolledBack {
		t.Fatalf("err %v, result %+v", err, res)
	}
	if v := d.versions(); !slices.Equal(v, []string{"v1", "v1"}) {
		t.Errorf("live %v", v)
	}
}

// Stable goes only when the new version is complete, healthy and has all the
// traffic; and every step's weight is set in order.
func TestCanary_Order(t *testing.T) {
	d := newTestDriver(v1Instances(1)...)
	p := params(TypeCanary, d.callbacks(), v1Instances(1))
	p.Replicas = 2
	p.Config.Steps = []CanaryStep{{Weight: 10}, {Weight: 50}, {Weight: 100}}
	if _, err := NewCanaryStrategy().Execute(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	want := []string{"create svc-a-v2-1", "shift v1->v2 10", "shift v1->v2 50", "shift v1->v2 100",
		"create svc-a-v2-2", "shift v1->v2 100", "delete svc-a-v1-old0"}
	if !slices.Equal(d.events, want) {
		t.Errorf("events %q\nwant %q", d.events, want)
	}
}

func TestCanary_AnUnhealthyPromotionGoesBack(t *testing.T) {
	d := newTestDriver(v1Instances(2)...)
	d.healthy = func(id string) bool { return id != "svc-a-v2-2" }
	p := params(TypeCanary, d.callbacks(), v1Instances(2))
	p.Replicas = 2
	p.Config.Steps = []CanaryStep{{Weight: 50}, {Weight: 100}}
	p.Config.ProgressDeadline = 200 * time.Millisecond
	res, err := NewCanaryStrategy().Execute(context.Background(), p)
	if err == nil || res.Success || !res.RolledBack {
		t.Fatalf("err %v, result %+v", err, res)
	}
	if v := d.versions(); !slices.Equal(v, []string{"v1", "v1"}) {
		t.Errorf("live %v", v)
	}
}

// Promote skips the steps that are left, not the proof of health.
func TestCanary_Promote(t *testing.T) {
	d := newTestDriver(v1Instances(1)...)
	s := NewCanaryStrategy()
	p := params(TypeCanary, d.callbacks(), v1Instances(1))
	p.Replicas = 1
	p.Config.Steps = []CanaryStep{{Weight: 10, Analysis: true}, {Weight: 50}, {Weight: 100}}
	d.analysis = func(r *AnalysisRequest) (*AnalysisResult, error) {
		return &AnalysisResult{Pass: true}, s.Promote(r.DeploymentID)
	}
	if res, err := s.Execute(context.Background(), p); err != nil || !res.Success {
		t.Fatalf("err %v, result %+v", err, res)
	}
	want := []string{"create svc-a-v2-1", "shift v1->v2 10", "shift v1->v2 100", "delete svc-a-v1-old0"}
	if !slices.Equal(d.events, want) {
		t.Errorf("events %q\nwant %q", d.events, want)
	}
}

// The driver's word at creation is not proof of health.
func TestNewInstancesProveTheirHealth(t *testing.T) {
	for _, typ := range []Type{TypeCanary, TypeBlueGreen} {
		d := newTestDriver(v1Instances(1)...)
		d.healthy = func(string) bool { return false }
		cb := d.callbacks()
		create := cb.OnInstanceCreate
		cb.OnInstanceCreate = func(ctx context.Context, p *InstanceParams) (*Instance, error) {
			in, err := create(ctx, p)
			in.Healthy = true
			return in, err
		}
		p := params(typ, cb, v1Instances(1))
		p.Config.ProgressDeadline = 100 * time.Millisecond
		s, err := GetStrategy(typ)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := s.Execute(context.Background(), p); err == nil || res.Success || len(d.shifts) > 0 && d.shifts[0].NewVersion == "v2" {
			t.Errorf("%s: err %v, shifts %+v", typ, err, d.shifts)
		}
	}
}

// Stable stays while the last switch or the last instances fail.
func TestCanary_AFailedPromotionGoesBack(t *testing.T) {
	for name, breakIt := range map[string]func(*testDriver, *Callbacks){
		"the last shift": func(d *testDriver, cb *Callbacks) {
			shift, n := cb.OnTrafficShift, 0
			cb.OnTrafficShift = func(ctx context.Context, p *TrafficShiftParams) error {
				if p.NewVersion == "v2" && p.Weight == 100 {
					if n++; n == 2 {
						return errors.New("proxy refused")
					}
				}
				return shift(ctx, p)
			}
		},
		"creations": func(d *testDriver, _ *Callbacks) {
			d.createErr = func(n int) error {
				if n > 1 {
					return errors.New("no room")
				}
				return nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTestDriver(v1Instances(2)...)
			cb := d.callbacks()
			breakIt(d, cb)
			p := params(TypeCanary, cb, v1Instances(2))
			p.Replicas = 2
			p.Config.Steps = []CanaryStep{{Weight: 50}, {Weight: 100}}
			res, err := NewCanaryStrategy().Execute(context.Background(), p)
			if err == nil || res.Success || !res.RolledBack || !slices.Equal(d.versions(), []string{"v1", "v1"}) {
				t.Errorf("err %v, result %+v, live %v", err, res, d.versions())
			}
			if d.n > 4 {
				t.Errorf("%d creations tried for 2 replicas", d.n)
			}
		})
	}
}

func TestBlueGreen_BlueGoesLast(t *testing.T) {
	d := newTestDriver(v1Instances(1)...)
	p := params(TypeBlueGreen, d.callbacks(), v1Instances(1))
	p.Replicas = 2
	if _, err := NewBlueGreenStrategy().Execute(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	want := []string{"create svc-a-v2-1", "create svc-a-v2-2", "shift v1->v2 100", "delete svc-a-v1-old0"}
	if !slices.Equal(d.events, want) {
		t.Errorf("events %q\nwant %q", d.events, want)
	}
}

func TestBlueGreen_CancelledDeletesGreen(t *testing.T) {
	d := newTestDriver(v1Instances(1)...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.healthy = func(string) bool { cancel(); return false }
	res, err := NewBlueGreenStrategy().Execute(ctx, params(TypeBlueGreen, refuseEnded(d.callbacks()), v1Instances(1)))
	if err == nil || res.Success {
		t.Fatalf("err %v, result %+v", err, res)
	}
	if v := d.versions(); !slices.Equal(v, []string{"v1"}) {
		t.Errorf("live %v, want blue only", v)
	}
}

// Green instances that would not go are named: they still run.
func TestBlueGreen_SaysWhatItLeftBehind(t *testing.T) {
	d := newTestDriver(v1Instances(1)...)
	d.shiftErr = errors.New("proxy refused")
	cb := d.callbacks()
	cb.OnInstanceDelete = func(context.Context, string) error { return errors.New("cuirass is away") }
	res, err := NewBlueGreenStrategy().Execute(context.Background(), params(TypeBlueGreen, cb, v1Instances(1)))
	if !errors.Is(err, ErrTrafficShiftFailed) || !strings.Contains(res.Message, "3 green instances could not be deleted") {
		t.Errorf("err %v, message %q", err, res.Message)
	}
}

// Never fewer healthy than Replicas-MaxUnavailable, never more in all than
// Replicas+MaxSurge, whatever the driver says at creation.
func TestRolling_KeepsItsBounds(t *testing.T) {
	for _, c := range []struct{ surge, unavailable int }{{1, 0}, {2, 0}, {0, 1}, {1, 1}} {
		t.Run(fmt.Sprintf("surge %d unavailable %d", c.surge, c.unavailable), func(t *testing.T) {
			const replicas = 3
			d := newTestDriver(v1Instances(replicas)...)
			asked := map[string]int{}
			proven := map[string]bool{}
			for _, in := range v1Instances(replicas) {
				proven[in.ID] = true
			}
			// Healthy only when asked the second time.
			d.healthy = func(id string) bool { asked[id]++; proven[id] = asked[id] > 1; return proven[id] }
			cb := d.callbacks()
			create, del := cb.OnInstanceCreate, cb.OnInstanceDelete
			cb.OnInstanceCreate = func(ctx context.Context, p *InstanceParams) (*Instance, error) {
				in, err := create(ctx, p)
				if n := len(d.live); n > replicas+c.surge {
					t.Errorf("%d instances at once", n)
				}
				in.Healthy = true // the driver's word is not proof
				return in, err
			}
			cb.OnInstanceDelete = func(ctx context.Context, id string) error {
				err := del(ctx, id)
				n := 0
				for l := range d.live {
					if proven[l] {
						n++
					}
				}
				if n < replicas-c.unavailable {
					t.Errorf("%d healthy after deleting %s", n, id)
				}
				return err
			}
			p := params(TypeRolling, cb, v1Instances(replicas))
			p.Config.MaxSurge, p.Config.MaxUnavailable = c.surge, c.unavailable
			res, err := NewRollingStrategy().Execute(context.Background(), p)
			if err != nil || !res.Success || !slices.Equal(d.versions(), []string{"v2", "v2", "v2"}) {
				t.Errorf("err %v, live %v", err, d.versions())
			}
		})
	}
}

// An instance that fell over again after the old ones went is seen at the end.
func TestRolling_TheEndIsVerified(t *testing.T) {
	d := newTestDriver(v1Instances(1)...)
	asked := 0
	d.healthy = func(string) bool { asked++; return asked == 1 }
	p := params(TypeRolling, d.callbacks(), v1Instances(1))
	p.Replicas = 1
	p.Config.ProgressDeadline = 100 * time.Millisecond
	if res, err := NewRollingStrategy().Execute(context.Background(), p); err == nil || res.Success {
		t.Errorf("err %v, result %+v", err, res)
	}
}

// With an instance already down, that one goes first.
func TestRolling_UnhealthyGoesFirst(t *testing.T) {
	old := v1Instances(3)
	old[2].Healthy = false
	d := newTestDriver(old...)
	if _, err := NewRollingStrategy().Execute(context.Background(), params(TypeRolling, d.callbacks(), old)); err != nil {
		t.Fatal(err)
	}
	if d.deleted[0] != old[2].ID {
		t.Errorf("deleted %v", d.deleted)
	}
}

func TestRolling_CreationsThatFail(t *testing.T) {
	d := newTestDriver(v1Instances(3)...)
	d.createErr = func(n int) error {
		if n <= 2 {
			return errors.New("no room")
		}
		return nil
	}
	if res, err := NewRollingStrategy().Execute(context.Background(), params(TypeRolling, d.callbacks(), v1Instances(3))); err != nil || res.Metrics.InstancesFailed != 2 {
		t.Errorf("two failures: err %v, %+v", err, res)
	}
	d = newTestDriver(v1Instances(3)...)
	d.createErr = func(int) error { return errors.New("no room") }
	res, err := NewRollingStrategy().Execute(context.Background(), params(TypeRolling, d.callbacks(), v1Instances(3)))
	if !errors.Is(err, ErrInstanceUpdateFailed) || res.Success || d.n != 4 || len(d.live) != 3 {
		t.Errorf("only failures: err %v after %d tries, %d live", err, d.n, len(d.live))
	}
}

// A rollback that did not work is an error, whatever the strategy.
func TestRollback_AFailureIsAnError(t *testing.T) {
	for _, s := range allStrategies() {
		d := newTestDriver(v1Instances(1)...)
		d.createErr = func(int) error { return errors.New("no room") }
		p := &RollbackParams{DeploymentID: "d", ServiceName: "svc-a", TargetVersion: "v0", Replicas: 1, Instances: v1Instances(1), Callbacks: d.callbacks()}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond) // rolling retries at its own interval
		if err := s.Rollback(ctx, p); err == nil || !strings.HasPrefix(err.Error(), "rollback") {
			t.Errorf("%s: %v, want the rollback called failed", s.Type(), err)
		}
		cancel()
		d.createErr = nil
		p.Instances = nil
		if err := s.Rollback(context.Background(), p); err != nil || !slices.Contains(d.versions(), "v0") {
			t.Errorf("%s: a rollback that works: %v, live %v", s.Type(), err, d.versions())
		}
	}
}

func TestCurrentVersionOf(t *testing.T) {
	in := []Instance{{Version: "v1"}, {Version: "v2"}, {Version: "v2"}, {Version: "v3"}, {Version: "v3"}, {Version: "v3"}}
	if got := currentVersionOf(in, "v3"); got != "v2" {
		t.Errorf("most but the target: %q, want v2", got)
	}
	if got := currentVersionOf(nil, "v3"); got != "" {
		t.Errorf("none: %q", got)
	}
}

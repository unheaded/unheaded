// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package yaldabaoth

import (
	"context"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/sloguard"
)

// A number too big for a time.Duration turns negative in the conversion and
// was then under the limit.
func TestAllowlist_AHugeDelayIsOverTheLimit(t *testing.T) {
	a := testAllowlist(t)
	for _, p := range []Params{
		{"delay_ms": 1e13}, {"delay_ms": 1e300}, {"delay_ms": 1.0, "jitter_ms": 1e14}, {"delay_ms": 1e308, "jitter_ms": 1e308},
		{"delay_ms": 2000.5},
	} {
		e := delayExp("steel-echo-v2-0", time.Minute)
		e.Parameters = p
		if _, err := a.Check(context.Background(), e, checkEnv(newResolver(), "west")); !isRefusal(err, RefuseLimits) {
			t.Errorf("%v allowed: %v", p, err)
		}
	}
	e := delayExp("steel-echo-v2-0", time.Minute)
	e.Parameters = Params{"delay_ms": 1500.0, "jitter_ms": 500.0} // exactly max_delay
	if _, err := a.Check(context.Background(), e, checkEnv(newResolver(), "west")); err != nil {
		t.Errorf("the limit itself refused: %v", err)
	}
}

// "^a|b$" begins with ^ and ends with $ and is anchored on neither side.
func TestAllowlist_AlternationIsAnchoredToo(t *testing.T) {
	a, err := ParseAllowlist([]byte(`lxd: {project: unheaded, label: chaos=allowed}
netns: '^steel[0-9]+|lab[0-9]+$'
packet_interfaces: '^steel[0-9]+-h$'
systemd: {host: east, units: [unheaded-timeguru.service]}
limits: {max_concurrent: 1, max_duration: 10m, max_loss_percent: 50, max_delay: 2s}
`))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"steel1": true, "lab2": true, "steel1/../../etc": false, "wg0.lab2": false, "steel1\n": false} {
		_, err := a.CheckTarget(context.Background(), Target{Kind: KindNetns, ID: id}, checkEnv(newResolver(), "west"))
		if (err == nil) != want {
			t.Errorf("netns %q allowed=%v, want %v", id, err == nil, want)
		}
	}
}

// abortingGuard aborts everything while an experiment is being checked.
type abortingGuard struct {
	*fakeGuard
	abort func()
}

func (g *abortingGuard) Check(ctx context.Context) (sloguard.Verdict, error) {
	if g.abort != nil {
		g.abort()
	}
	return g.fakeGuard.Check(ctx)
}

// The checks before a start take as long as Victoria and the probes take. An
// abort in that time answered "stopped 0" and the fault landed after it.
func TestAbort_DuringTheChecksStopsTheStart(t *testing.T) {
	g := &abortingGuard{fakeGuard: okGuard()}
	fx := newFixture(t, func(_ *Config, d *Deps) { d.Guard = g })
	g.abort = func() { fx.s.Abort(context.Background(), "http", "operator") }
	_, err := fx.s.StartExperiment(context.Background(), delayExp("steel-echo-v2-0", time.Minute))
	if !isRefusal(err, RefuseAborted) {
		t.Errorf("started across an abort: %v", err)
	}
	if n := fx.inj.injectedCount(); n != 0 {
		t.Errorf("%d faults injected", n)
	}
	g.abort = nil
	if _, err := fx.s.StartExperiment(context.Background(), delayExp("steel-echo-v2-0", 10*time.Millisecond)); err != nil {
		t.Errorf("the next one must start: %v", err)
	}
}

// max_concurrent is about faults in place: one whose revert failed still is.
func TestConcurrency_CountsAFaultThatWasNotReverted(t *testing.T) {
	fx := newFixture(t)
	fx.inj.mu.Lock()
	fx.inj.stuck = true
	fx.inj.mu.Unlock()
	exp := fx.start(t, delayExp("steel-echo-v2-0", 10*time.Millisecond))
	fx.wait(t, exp.ID)
	_, err := fx.s.StartExperiment(context.Background(), delayExp("steel-echo-v2-1", 10*time.Millisecond))
	if !isRefusal(err, RefuseConcurrency) || !strings.Contains(err.Error(), "not reverted") {
		t.Fatalf("a second fault on top of one still in place: %v", err)
	}
	fx.inj.mu.Lock()
	fx.inj.stuck = false
	fx.inj.mu.Unlock()
	if left, _ := fx.s.RevertAll(context.Background()); left != 0 {
		t.Fatalf("revert-all left %d", left)
	}
	fx.wait(t, fx.start(t, delayExp("steel-echo-v2-1", 10*time.Millisecond)).ID)
}

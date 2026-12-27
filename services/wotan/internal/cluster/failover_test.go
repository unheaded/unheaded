// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package cluster

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestFailoverStateMachine(t *testing.T) {
	cfg := Config{Mode: ModeCluster, Role: RoleStandby, NodeID: "east", PeerAddr: "west:18002", ReplicationPort: 18002}
	fm := NewFailoverManager(cfg)

	if fm.State() != StateStandby {
		t.Fatalf("initial state should be standby, got %s", fm.State())
	}
	if fm.IsWritable() {
		t.Fatal("standby should not be writable")
	}

	// Promote
	if err := fm.PromoteToWriter(context.Background()); err != nil {
		t.Fatalf("promote failed: %v", err)
	}
	if fm.State() != StatePrimary {
		t.Fatalf("state should be primary after promotion, got %s", fm.State())
	}
	if !fm.IsWritable() {
		t.Fatal("primary should be writable")
	}

	// Can't promote again
	if err := fm.PromoteToWriter(context.Background()); err == nil {
		t.Fatal("should not be able to promote from primary state")
	}

	// The cooldown holds back a promotion only.
	if err := fm.DemoteToReader(context.Background()); err != nil {
		t.Fatalf("demote: %v", err)
	}
	if fm.State() != StateStandby || fm.IsWritable() {
		t.Fatalf("after demotion: %s, writable %v", fm.State(), fm.IsWritable())
	}
}

// A node whose promotion or demotion fails stays what it was.
func TestFailover_AFailedChangeChangesNothing(t *testing.T) {
	fm := NewFailoverManager(Config{Mode: ModeCluster, Role: RoleStandby, NodeID: "east", PeerAddr: "west:18002", ReplicationPort: 18002})
	fail := errors.New("no")
	hook := func(context.Context) error { return fail }
	fm.OnPromote = hook
	if err := fm.PromoteToWriter(t.Context()); !errors.Is(err, fail) || fm.State() != StateStandby || fm.IsWritable() {
		t.Fatalf("failed promotion: %v, state %s", err, fm.State())
	}
	fm.OnPromote = nil
	if err := fm.PromoteToWriter(t.Context()); err != nil {
		t.Fatalf("a failed promotion started the cooldown: %v", err)
	}
	fm.OnDemote = hook
	if err := fm.DemoteToReader(t.Context()); !errors.Is(err, fail) || fm.State() != StatePrimary {
		t.Fatalf("failed demotion: %v, state %s", err, fm.State())
	}
}

func TestFailoverCooldown(t *testing.T) {
	cfg := Config{Mode: ModeCluster, Role: RoleStandby, NodeID: "east", PeerAddr: "west:18002", ReplicationPort: 18002}
	fm := NewFailoverManager(cfg)
	fm.cooldownPeriod = time.Minute

	// First promote succeeds
	if err := fm.PromoteToWriter(context.Background()); err != nil {
		t.Fatalf("first promote: %v", err)
	}

	// Demote back
	fm.DemoteToReader(context.Background())

	// Immediate re-promote should fail (cooldown)
	if err := fm.PromoteToWriter(context.Background()); err == nil {
		t.Fatal("should fail due to cooldown")
	}

	fm.lastFailover = fm.lastFailover.Add(-time.Minute) // the cooldown is over

	// Now should succeed
	if err := fm.PromoteToWriter(context.Background()); err != nil {
		t.Fatalf("promote after cooldown: %v", err)
	}
}

func TestFailoverMaxLimit(t *testing.T) {
	cfg := Config{Mode: ModeCluster, Role: RoleStandby, NodeID: "east", PeerAddr: "west:18002", ReplicationPort: 18002}
	fm := NewFailoverManager(cfg)
	fm.cooldownPeriod = 0 // Disable cooldown for test
	fm.maxFailovers = 2

	// First and second promote/demote cycle
	for i := 0; i < 2; i++ {
		if err := fm.PromoteToWriter(context.Background()); err != nil {
			t.Fatalf("promote %d: %v", i+1, err)
		}
		fm.DemoteToReader(context.Background())
	}

	// Third should fail
	if err := fm.PromoteToWriter(context.Background()); err == nil {
		t.Fatal("should fail after max failovers")
	}

	// Reset and try again
	fm.ResetFailoverCount()
	if err := fm.PromoteToWriter(context.Background()); err != nil {
		t.Fatalf("promote after reset: %v", err)
	}
}

func TestFailoverCallbacks(t *testing.T) {
	cfg := Config{Mode: ModeCluster, Role: RoleStandby, NodeID: "east", PeerAddr: "west:18002", ReplicationPort: 18002}
	fm := NewFailoverManager(cfg)

	promoteCalled := false
	demoteCalled := false

	fm.OnPromote = func(ctx context.Context) error {
		promoteCalled = true
		return nil
	}
	fm.OnDemote = func(ctx context.Context) error {
		demoteCalled = true
		return nil
	}

	fm.PromoteToWriter(context.Background())
	if !promoteCalled {
		t.Fatal("OnPromote callback not called")
	}

	fm.DemoteToReader(context.Background())
	if !demoteCalled {
		t.Fatal("OnDemote callback not called")
	}
}

func TestPrimaryStartsAsPrimary(t *testing.T) {
	cfg := Config{Mode: ModeCluster, Role: RolePrimary, NodeID: "west", PeerAddr: "east:18002", ReplicationPort: 18002}
	fm := NewFailoverManager(cfg)

	if fm.State() != StatePrimary {
		t.Fatalf("primary config should start as primary, got %s", fm.State())
	}
	if !fm.IsWritable() {
		t.Fatal("primary should be writable from start")
	}
}

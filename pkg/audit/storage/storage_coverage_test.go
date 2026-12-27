// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package storage

import (
	"context"
	"testing"
	"time"

	"unheaded/pkg/audit"
)

// ===================== MemoryStorage Additional Coverage =====================

func TestMemoryStorage_Query_CombinedFilters(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ts := time.Now().UTC()

	ev1 := makeEvent("cf1", ts, audit.EventTypeAuthentication, audit.SeverityWarning, "login", audit.OutcomeSuccess)
	ev1.Actor = &audit.Actor{ID: "alice"}
	ev1.Resource = &audit.Resource{ID: "r1", Type: "session"}

	ev2 := makeEvent("cf2", ts, audit.EventTypeAuthentication, audit.SeverityInfo, "login", audit.OutcomeFailure)
	ev2.Actor = &audit.Actor{ID: "bob"}
	ev2.Resource = &audit.Resource{ID: "r2", Type: "session"}

	ev3 := makeEvent("cf3", ts, audit.EventTypeSystem, audit.SeverityWarning, "restart", audit.OutcomeSuccess)
	ev3.Actor = &audit.Actor{ID: "alice"}
	ev3.Resource = &audit.Resource{ID: "r3", Type: "config"}

	_ = s.Store(ctx, ev1)
	_ = s.Store(ctx, ev2)
	_ = s.Store(ctx, ev3)

	// Combine type + severity + actor + action + outcome + resource type
	events, err := s.Query(ctx, &audit.AuditQuery{
		Types:         []audit.EventType{audit.EventTypeAuthentication},
		Severities:    []audit.Severity{audit.SeverityWarning},
		ActorIDs:      []string{"alice"},
		Actions:       []string{"login"},
		Outcomes:      []audit.Outcome{audit.OutcomeSuccess},
		ResourceTypes: []string{"session"},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 1 {
		t.Errorf("expected 1 event matching all filters, got %d", len(events))
	}
	if len(events) == 1 && events[0].ID != "cf1" {
		t.Errorf("expected cf1, got %s", events[0].ID)
	}
}

func TestMemoryStorage_Query_SortBySeverity_Ascending(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ts := time.Now().UTC()

	_ = s.Store(ctx, makeEvent("sev1", ts, audit.EventTypeSystem, audit.SeverityCritical, "test", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("sev2", ts.Add(time.Millisecond), audit.EventTypeSystem, audit.SeverityInfo, "test", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("sev3", ts.Add(2*time.Millisecond), audit.EventTypeSystem, audit.SeverityError, "test", audit.OutcomeSuccess))

	events, _ := s.Query(ctx, &audit.AuditQuery{OrderBy: "severity", Descending: false})
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	if events[0].Severity != audit.SeverityInfo {
		t.Errorf("expected info first in ascending, got %s", events[0].Severity)
	}
	if events[2].Severity != audit.SeverityCritical {
		t.Errorf("expected critical last in ascending, got %s", events[2].Severity)
	}
}

func TestMemoryStorage_Query_NilActorResourceFilters(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	// Event with nil actor and nil resource
	ev := &audit.AuditEvent{
		ID:        "nil-ar",
		Timestamp: time.Now().UTC(),
		Type:      audit.EventTypeSystem,
		Severity:  audit.SeverityInfo,
		Action:    "test",
		Outcome:   audit.OutcomeSuccess,
		Hash:      "hash-nil-ar",
	}
	// Note: Actor is nil, Resource is nil
	_ = s.Store(ctx, ev)

	// Query with ActorIDs filter - should not crash on nil Actor
	events, err := s.Query(ctx, &audit.AuditQuery{
		ActorIDs: []string{"someone"},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	// Nil actor means the filter check is skipped (event passes the actor filter)
	// Looking at the code: if len(query.ActorIDs) > 0 && event.Actor != nil
	// Since Actor is nil, this condition is false, so event matches
	if len(events) != 1 {
		t.Errorf("expected 1 event (nil actor passes filter), got %d", len(events))
	}

	// Query with ResourceTypes filter - should not crash on nil Resource
	events, err = s.Query(ctx, &audit.AuditQuery{
		ResourceTypes: []string{"document"},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	// Nil resource means the filter check is skipped
	if len(events) != 1 {
		t.Errorf("expected 1 event (nil resource passes filter), got %d", len(events))
	}
}

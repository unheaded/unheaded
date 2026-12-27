// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"unheaded/pkg/audit"
)

// --- helpers ---

func makeEvent(id string, ts time.Time, eventType audit.EventType, sev audit.Severity, action string, outcome audit.Outcome) *audit.AuditEvent {
	return &audit.AuditEvent{
		ID:        id,
		Timestamp: ts,
		Type:      eventType,
		Severity:  sev,
		Action:    action,
		Outcome:   outcome,
		Actor:     &audit.Actor{ID: "actor-1", Type: "user", Name: "Alice", Roles: []string{"admin"}},
		Resource:  &audit.Resource{ID: "res-1", Type: "document", Name: "report.pdf", Path: "/docs/report.pdf"},
		Source:    &audit.Source{IP: "10.0.0.1", Service: "gateway", RequestID: "req-1", UserAgent: "test-agent"},
		Hash:      "hash-" + id,
	}
}

func makeMinimalEvent(id string) *audit.AuditEvent {
	return &audit.AuditEvent{
		ID:        id,
		Timestamp: time.Now().UTC(),
		Type:      audit.EventTypeSystem,
		Severity:  audit.SeverityInfo,
		Action:    "test",
		Outcome:   audit.OutcomeSuccess,
		Actor:     &audit.Actor{ID: "actor-1"},
		Hash:      "hash-" + id,
	}
}

// ===================== MemoryStorage Tests =====================

func TestNewMemoryStorage(t *testing.T) {
	s := NewMemoryStorage()
	if s == nil {
		t.Fatal("NewMemoryStorage returned nil")
	}
	if len(s.events) != 0 {
		t.Errorf("expected empty events, got %d", len(s.events))
	}
	if len(s.byID) != 0 {
		t.Errorf("expected empty byID, got %d", len(s.byID))
	}
}

func TestMemoryStorage_Store(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ev := makeMinimalEvent("e1")

	if err := s.Store(ctx, ev); err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	// Duplicate should fail
	if err := s.Store(ctx, ev); err == nil {
		t.Fatal("expected error on duplicate Store, got nil")
	}
}

func TestMemoryStorage_StoreBatch(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	events := []*audit.AuditEvent{
		makeMinimalEvent("e1"),
		makeMinimalEvent("e2"),
		makeMinimalEvent("e3"),
	}

	if err := s.StoreBatch(ctx, events); err != nil {
		t.Fatalf("StoreBatch failed: %v", err)
	}

	count, _ := s.Count(ctx, &audit.AuditQuery{})
	if count != 3 {
		t.Errorf("expected 3 events, got %d", count)
	}

	// Duplicate in batch should fail
	if err := s.StoreBatch(ctx, events[:1]); err == nil {
		t.Fatal("expected error on duplicate StoreBatch")
	}
}

func TestMemoryStorage_Get(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ev := makeMinimalEvent("e1")

	_ = s.Store(ctx, ev)

	got, err := s.Get(ctx, "e1")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if got.ID != "e1" {
		t.Errorf("expected ID e1, got %s", got.ID)
	}

	// Not found
	_, err = s.Get(ctx, "nonexistent")
	if err == nil {
		t.Fatal("expected error for nonexistent Get")
	}
}

func TestMemoryStorage_GetLastHash(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	hash, err := s.GetLastHash(ctx)
	if err != nil {
		t.Fatalf("GetLastHash failed: %v", err)
	}
	if hash != "" {
		t.Errorf("expected empty hash, got %s", hash)
	}

	ev := makeMinimalEvent("e1")
	ev.Hash = "abc123"
	_ = s.Store(ctx, ev)

	hash, err = s.GetLastHash(ctx)
	if err != nil {
		t.Fatalf("GetLastHash failed: %v", err)
	}
	if hash != "abc123" {
		t.Errorf("expected abc123, got %s", hash)
	}
}

func TestMemoryStorage_Query_AllEvents(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		_ = s.Store(ctx, makeMinimalEvent(fmt.Sprintf("e%d", i)))
	}

	events, err := s.Query(ctx, &audit.AuditQuery{})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 5 {
		t.Errorf("expected 5 events, got %d", len(events))
	}
}

func TestMemoryStorage_Query_ByTimeRange(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		ev := makeEvent(fmt.Sprintf("e%d", i), base.Add(time.Duration(i)*time.Hour), audit.EventTypeSystem, audit.SeverityInfo, "test", audit.OutcomeSuccess)
		_ = s.Store(ctx, ev)
	}

	events, err := s.Query(ctx, &audit.AuditQuery{
		StartTime: base.Add(1 * time.Hour),
		EndTime:   base.Add(3 * time.Hour),
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 3 {
		t.Errorf("expected 3 events in range, got %d", len(events))
	}
}

func TestMemoryStorage_Query_ByTypes(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	ts := time.Now().UTC()
	_ = s.Store(ctx, makeEvent("e1", ts, audit.EventTypeAuthentication, audit.SeverityInfo, "login", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e2", ts, audit.EventTypeSystem, audit.SeverityInfo, "start", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e3", ts, audit.EventTypeAuthentication, audit.SeverityInfo, "logout", audit.OutcomeSuccess))

	events, err := s.Query(ctx, &audit.AuditQuery{
		Types: []audit.EventType{audit.EventTypeAuthentication},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 2 {
		t.Errorf("expected 2 authentication events, got %d", len(events))
	}
}

func TestMemoryStorage_Query_BySeverity(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ts := time.Now().UTC()

	_ = s.Store(ctx, makeEvent("e1", ts, audit.EventTypeSystem, audit.SeverityInfo, "test", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e2", ts, audit.EventTypeSystem, audit.SeverityCritical, "test", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e3", ts, audit.EventTypeSystem, audit.SeverityWarning, "test", audit.OutcomeSuccess))

	events, err := s.Query(ctx, &audit.AuditQuery{
		Severities: []audit.Severity{audit.SeverityCritical, audit.SeverityWarning},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 2 {
		t.Errorf("expected 2 events, got %d", len(events))
	}
}

func TestMemoryStorage_Query_ByActorIDs(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	ev1 := makeMinimalEvent("e1")
	ev1.Actor = &audit.Actor{ID: "alice"}
	ev2 := makeMinimalEvent("e2")
	ev2.Actor = &audit.Actor{ID: "bob"}
	ev3 := makeMinimalEvent("e3")
	ev3.Actor = &audit.Actor{ID: "alice"}

	_ = s.Store(ctx, ev1)
	_ = s.Store(ctx, ev2)
	_ = s.Store(ctx, ev3)

	events, err := s.Query(ctx, &audit.AuditQuery{
		ActorIDs: []string{"alice"},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 2 {
		t.Errorf("expected 2, got %d", len(events))
	}
}

func TestMemoryStorage_Query_ByActions(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ts := time.Now().UTC()

	_ = s.Store(ctx, makeEvent("e1", ts, audit.EventTypeSystem, audit.SeverityInfo, "login", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e2", ts, audit.EventTypeSystem, audit.SeverityInfo, "logout", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e3", ts, audit.EventTypeSystem, audit.SeverityInfo, "login", audit.OutcomeFailure))

	events, err := s.Query(ctx, &audit.AuditQuery{
		Actions: []string{"login"},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 2 {
		t.Errorf("expected 2, got %d", len(events))
	}
}

func TestMemoryStorage_Query_ByOutcomes(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ts := time.Now().UTC()

	_ = s.Store(ctx, makeEvent("e1", ts, audit.EventTypeSystem, audit.SeverityInfo, "test", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e2", ts, audit.EventTypeSystem, audit.SeverityInfo, "test", audit.OutcomeFailure))

	events, err := s.Query(ctx, &audit.AuditQuery{
		Outcomes: []audit.Outcome{audit.OutcomeFailure},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 1 {
		t.Errorf("expected 1, got %d", len(events))
	}
}

func TestMemoryStorage_Query_ByResourceTypes(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	ev1 := makeMinimalEvent("e1")
	ev1.Resource = &audit.Resource{ID: "r1", Type: "document"}
	ev2 := makeMinimalEvent("e2")
	ev2.Resource = &audit.Resource{ID: "r2", Type: "config"}
	ev3 := makeMinimalEvent("e3")
	ev3.Resource = &audit.Resource{ID: "r3", Type: "document"}

	_ = s.Store(ctx, ev1)
	_ = s.Store(ctx, ev2)
	_ = s.Store(ctx, ev3)

	events, err := s.Query(ctx, &audit.AuditQuery{
		ResourceTypes: []string{"document"},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 2 {
		t.Errorf("expected 2, got %d", len(events))
	}
}

func TestMemoryStorage_Query_Pagination(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()

	for i := 0; i < 10; i++ {
		_ = s.Store(ctx, makeMinimalEvent(fmt.Sprintf("e%d", i)))
	}

	events, err := s.Query(ctx, &audit.AuditQuery{Limit: 3, Offset: 2})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 3 {
		t.Errorf("expected 3, got %d", len(events))
	}

	// Offset past end
	events, err = s.Query(ctx, &audit.AuditQuery{Offset: 100})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("expected 0, got %d", len(events))
	}
}

func TestMemoryStorage_Query_OrderByTimestamp(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	for i := 0; i < 5; i++ {
		ev := makeEvent(fmt.Sprintf("e%d", i), base.Add(time.Duration(i)*time.Hour), audit.EventTypeSystem, audit.SeverityInfo, "test", audit.OutcomeSuccess)
		_ = s.Store(ctx, ev)
	}

	// Ascending
	events, _ := s.Query(ctx, &audit.AuditQuery{OrderBy: "timestamp", Descending: false})
	for i := 1; i < len(events); i++ {
		if events[i].Timestamp.Before(events[i-1].Timestamp) {
			t.Errorf("events not in ascending order at index %d", i)
		}
	}

	// Descending
	events, _ = s.Query(ctx, &audit.AuditQuery{OrderBy: "timestamp", Descending: true})
	for i := 1; i < len(events); i++ {
		if events[i].Timestamp.After(events[i-1].Timestamp) {
			t.Errorf("events not in descending order at index %d", i)
		}
	}
}

func TestMemoryStorage_Query_OrderBySeverity(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ts := time.Now().UTC()

	_ = s.Store(ctx, makeEvent("e1", ts, audit.EventTypeSystem, audit.SeverityWarning, "test", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e2", ts, audit.EventTypeSystem, audit.SeverityCritical, "test", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e3", ts, audit.EventTypeSystem, audit.SeverityInfo, "test", audit.OutcomeSuccess))

	events, _ := s.Query(ctx, &audit.AuditQuery{OrderBy: "severity", Descending: true})
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	if events[0].Severity != audit.SeverityCritical {
		t.Errorf("expected critical first, got %s", events[0].Severity)
	}
}

func TestMemoryStorage_Count(t *testing.T) {
	s := NewMemoryStorage()
	ctx := context.Background()
	ts := time.Now().UTC()

	_ = s.Store(ctx, makeEvent("e1", ts, audit.EventTypeAuthentication, audit.SeverityInfo, "login", audit.OutcomeSuccess))
	_ = s.Store(ctx, makeEvent("e2", ts, audit.EventTypeSystem, audit.SeverityInfo, "start", audit.OutcomeSuccess))

	total, _ := s.Count(ctx, &audit.AuditQuery{})
	if total != 2 {
		t.Errorf("expected 2, got %d", total)
	}

	auth, _ := s.Count(ctx, &audit.AuditQuery{Types: []audit.EventType{audit.EventTypeAuthentication}})
	if auth != 1 {
		t.Errorf("expected 1 auth event, got %d", auth)
	}
}

func TestMemoryStorage_Close(t *testing.T) {
	s := NewMemoryStorage()
	if err := s.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if s.events != nil {
		t.Error("expected events to be nil after Close")
	}
}

func TestSeverityOrder(t *testing.T) {
	tests := []struct {
		sev      audit.Severity
		expected int
	}{
		{audit.SeverityInfo, 1},
		{audit.SeverityWarning, 2},
		{audit.SeverityError, 3},
		{audit.SeverityCritical, 4},
		{audit.Severity("unknown"), 0},
	}
	for _, tt := range tests {
		got := severityOrder(tt.sev)
		if got != tt.expected {
			t.Errorf("severityOrder(%s) = %d, want %d", tt.sev, got, tt.expected)
		}
	}
}

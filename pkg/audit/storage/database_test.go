// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package storage

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/audit"

	_ "modernc.org/sqlite"
)

// ===================== DatabaseStorage Constructor Tests =====================

func TestNewDatabaseStorage_NilDB(t *testing.T) {
	_, err := NewDatabaseStorage(nil, "")
	if err == nil {
		t.Fatal("expected error for nil db")
	}
	if !strings.Contains(err.Error(), "database connection is required") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestNewDatabaseStorage_DefaultTableName(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}
	defer db.Close()
	// No table: refused with ErrSchema, never created (the migrations own it).
	if _, err := NewDatabaseStorage(db, ""); !errors.Is(err, ErrSchema) {
		t.Fatalf("missing table: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE audit_events (id TEXT, occurred_at TEXT, event_type TEXT, severity TEXT,
		action TEXT, outcome TEXT, actor_id TEXT, actor_type TEXT, actor_name TEXT, resource_id TEXT,
		resource_type TEXT, source_ip TEXT, source_service TEXT, request_id TEXT, details TEXT,
		previous_hash TEXT, hash TEXT, signature TEXT, recorded_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	// 022 without 078: refused too, or every event would fail one by one.
	if _, err := NewDatabaseStorage(db, ""); !errors.Is(err, ErrSchema) {
		t.Fatalf("table without the chain's columns: %v", err)
	}
	for _, column := range []string{"hash_version INTEGER", "chain_seq INTEGER", "chain_hash TEXT"} {
		if _, err := db.Exec("ALTER TABLE audit_events ADD COLUMN " + column); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := NewDatabaseStorage(db, "")
	if err != nil {
		t.Fatalf("complete table refused: %v", err)
	}
	if _, err := NewDatabaseStorage(db, "other_table"); err == nil {
		t.Error("a table other than audit_events accepted")
	}
	_ = ds
}

func TestMaxDetails(t *testing.T) {
	for v, want := range map[string]int{"": 65536, "4096": 4096, "131072": 1 << 17} {
		t.Setenv(EnvMaxDetails, v)
		if n, err := maxDetails(); err != nil || n != want {
			t.Errorf("%q: %d, %v", v, n, err)
		}
	}
	for _, v := range []string{"0", "4095", "131073", "64k", "-1"} {
		t.Setenv(EnvMaxDetails, v)
		if n, err := maxDetails(); err == nil {
			t.Errorf("%q was taken as %d", v, n)
		}
	}
}

// Each writer has one login, and a mix-up is said with the variable to mend.
func TestCheckWriter(t *testing.T) {
	for _, c := range []struct {
		login   string
		may     bool
		service string
		want    string // in the error; "" for none
	}{
		{"audit_writer", true, "zhen-agentd", ""},
		{"audit_writer_claude", true, "zhen-claude", ""},
		{"well_owner", true, "zhen-claude", ""}, // no login of the two: the function binds it to nothing
		{"audit_writer", true, "zhen-claude", "V holds the Well login audit_writer, which records for zhen-agentd and not for zhen-claude: it takes audit_writer_claude ("},
		{"audit_writer_claude", true, "zhen-agentd", "V holds the Well login audit_writer_claude, which records for zhen-claude and not for zhen-agentd: it takes audit_writer ("},
		{"ops_writer", false, "zhen-agentd", "V holds the Well login ops_writer, which may not write the audit trail: it takes audit_writer ("},
	} {
		err := checkWriter(c.login, c.may, c.service, "V")
		if (err == nil) != (c.want == "") || err != nil && !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%s for %s: %v", c.login, c.service, err)
		}
	}
}

func TestLockTimeout(t *testing.T) {
	for v, want := range map[string]time.Duration{"": DefaultLockTimeout, "250ms": 250 * time.Millisecond, "30s": 30 * time.Second} {
		t.Setenv(EnvLockTimeout, v)
		if d, err := lockTimeout(); err != nil || d != want {
			t.Errorf("%q: %v, %v", v, d, err)
		}
	}
	for _, v := range []string{"0", "off", "31s", "-1s", "5"} {
		t.Setenv(EnvLockTimeout, v)
		if d, err := lockTimeout(); err == nil {
			t.Errorf("%q was taken as %v", v, d)
		}
	}
}

// ===================== buildWhereClause Tests =====================

func TestBuildWhereClause_Empty(t *testing.T) {
	ds := &DatabaseStorage{}
	where, args := ds.buildWhereClause(&audit.AuditQuery{})
	if where != "" {
		t.Errorf("expected empty where clause, got %s", where)
	}
	if len(args) != 0 {
		t.Errorf("expected no args, got %d", len(args))
	}
}

func TestBuildWhereClause_TimeRange(t *testing.T) {
	ds := &DatabaseStorage{}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2025, 12, 31, 23, 59, 59, 0, time.UTC)

	where, args := ds.buildWhereClause(&audit.AuditQuery{
		StartTime: start,
		EndTime:   end,
	})

	if where != "WHERE occurred_at >= $1 AND occurred_at <= $2" {
		t.Errorf("where clause %q", where)
	}
	if len(args) != 2 {
		t.Errorf("expected 2 args, got %d", len(args))
	}
}

func TestBuildWhereClause_Types(t *testing.T) {
	ds := &DatabaseStorage{}
	where, args := ds.buildWhereClause(&audit.AuditQuery{
		Types: []audit.EventType{audit.EventTypeAuthentication, audit.EventTypeSystem},
	})

	if !strings.Contains(where, "event_type IN") {
		t.Errorf("expected event_type IN clause, got %s", where)
	}
	if len(args) != 2 {
		t.Errorf("expected 2 args, got %d", len(args))
	}
}

func TestBuildWhereClause_Severities(t *testing.T) {
	ds := &DatabaseStorage{}
	where, args := ds.buildWhereClause(&audit.AuditQuery{
		Severities: []audit.Severity{audit.SeverityInfo, audit.SeverityCritical},
	})

	if !strings.Contains(where, "severity IN") {
		t.Errorf("expected severity IN clause, got %s", where)
	}
	if len(args) != 2 {
		t.Errorf("expected 2 args, got %d", len(args))
	}
}

func TestBuildWhereClause_ActorIDs(t *testing.T) {
	ds := &DatabaseStorage{}
	where, args := ds.buildWhereClause(&audit.AuditQuery{
		ActorIDs: []string{"alice", "bob"},
	})

	if !strings.Contains(where, "actor_id IN") {
		t.Errorf("expected actor_id IN clause, got %s", where)
	}
	if len(args) != 2 {
		t.Errorf("expected 2 args, got %d", len(args))
	}
}

func TestBuildWhereClause_Actions(t *testing.T) {
	ds := &DatabaseStorage{}
	where, args := ds.buildWhereClause(&audit.AuditQuery{
		Actions: []string{"login", "logout"},
	})

	if !strings.Contains(where, "action IN") {
		t.Errorf("expected action IN clause, got %s", where)
	}
	if len(args) != 2 {
		t.Errorf("expected 2 args, got %d", len(args))
	}
}

func TestBuildWhereClause_Outcomes(t *testing.T) {
	ds := &DatabaseStorage{}
	where, args := ds.buildWhereClause(&audit.AuditQuery{
		Outcomes: []audit.Outcome{audit.OutcomeSuccess, audit.OutcomeFailure},
	})

	if !strings.Contains(where, "outcome IN") {
		t.Errorf("expected outcome IN clause, got %s", where)
	}
	if len(args) != 2 {
		t.Errorf("expected 2 args, got %d", len(args))
	}
}

// Every filter of a query is in the clause, on its own column and with its
// own values: one that is dropped gives more events than were asked for.
func TestBuildWhereClause_AllFilters(t *testing.T) {
	ds := &DatabaseStorage{}
	start, end := time.Unix(1, 0), time.Unix(2, 0)
	where, args := ds.buildWhereClause(&audit.AuditQuery{
		StartTime:     start,
		EndTime:       end,
		Types:         []audit.EventType{audit.EventTypeAuthentication},
		Severities:    []audit.Severity{audit.SeverityInfo},
		ActorIDs:      []string{"alice", "bob"},
		ResourceTypes: []string{"tool"},
		Actions:       []string{"login"},
		Outcomes:      []audit.Outcome{audit.OutcomeSuccess},
	})
	const want = "WHERE occurred_at >= $1 AND occurred_at <= $2 AND event_type IN ($3) AND severity IN ($4)" +
		" AND actor_id IN ($5,$6) AND resource_type IN ($7) AND action IN ($8) AND outcome IN ($9)"
	if where != want {
		t.Errorf("%s\nwant %s", where, want)
	}
	if !reflect.DeepEqual(args, []any{start, end, "authentication", "info", "alice", "bob", "tool", "login", "success"}) {
		t.Errorf("values %v", args)
	}
}

// ===================== buildQuery Tests =====================

func TestBuildQuery_DefaultOrder(t *testing.T) {
	ds := &DatabaseStorage{}
	sqlQuery, _ := ds.buildQuery(&audit.AuditQuery{})

	if !strings.Contains(sqlQuery, "ORDER BY occurred_at ASC") {
		t.Errorf("expected ORDER BY occurred_at ASC, got %s", sqlQuery)
	}
}

func TestBuildQuery_Descending(t *testing.T) {
	ds := &DatabaseStorage{}
	sqlQuery, _ := ds.buildQuery(&audit.AuditQuery{Descending: true})

	if !strings.Contains(sqlQuery, "ORDER BY occurred_at DESC") {
		t.Errorf("expected ORDER BY occurred_at DESC, got %s", sqlQuery)
	}
}

func TestBuildQuery_ValidOrderBy(t *testing.T) {
	ds := &DatabaseStorage{}

	validColumns := []string{
		"timestamp", "id", "event_type", "severity", "action", "outcome",
		"actor_id", "actor_type", "actor_name", "resource_id", "resource_type",
		"source_ip", "source_service", "request_id",
	}

	for _, col := range validColumns {
		want := col
		if col == "timestamp" { // the API name for occurred_at
			want = "occurred_at"
		}
		sqlQuery, _ := ds.buildQuery(&audit.AuditQuery{OrderBy: col})
		if !strings.Contains(sqlQuery, "ORDER BY "+want+" ") {
			t.Errorf("expected ORDER BY %s, got %s", want, sqlQuery)
		}
	}
}

func TestBuildQuery_InvalidOrderBy_FallsBackToTimestamp(t *testing.T) {
	ds := &DatabaseStorage{}
	sqlQuery, _ := ds.buildQuery(&audit.AuditQuery{OrderBy: "DROP TABLE; --"})

	if !strings.Contains(sqlQuery, "ORDER BY occurred_at") || strings.Contains(sqlQuery, "DROP") {
		t.Errorf("expected fallback to ORDER BY occurred_at for invalid column, got %s", sqlQuery)
	}
}

func TestBuildQuery_LimitAndOffset(t *testing.T) {
	ds := &DatabaseStorage{}
	sqlQuery, args := ds.buildQuery(&audit.AuditQuery{Limit: 10, Offset: 20, ActorIDs: []string{"a"}})

	// Parameters, numbered after the WHERE clause's.
	if !strings.HasSuffix(sqlQuery, "LIMIT $2 OFFSET $3") || len(args) != 3 || args[1] != 10 || args[2] != 20 {
		t.Errorf("limit/offset: %s %v", sqlQuery, args)
	}
}

func TestBuildQuery_NoLimitOffset(t *testing.T) {
	ds := &DatabaseStorage{}
	sqlQuery, _ := ds.buildQuery(&audit.AuditQuery{})

	if strings.Contains(sqlQuery, "LIMIT") {
		t.Errorf("expected no LIMIT clause, got %s", sqlQuery)
	}
	if strings.Contains(sqlQuery, "OFFSET") {
		t.Errorf("expected no OFFSET clause, got %s", sqlQuery)
	}
}

// ===================== DatabaseStorage Close Tests =====================

func TestDatabaseStorage_Close(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}

	ds := &DatabaseStorage{db: db}
	err = ds.Close()
	if err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

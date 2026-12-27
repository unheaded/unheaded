// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package storage

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"unheaded/pkg/audit"
	"unheaded/pkg/audit/chain"
)

// Integration: a throwaway unheaded_ops with db/migrations/022 and 078 applied, as
// audit_writer_claude, and audit_verifier to read (scripts/well/test-compliance-schema.sh --go). Never The Well.
func TestIntegrationDatabaseStorage(t *testing.T) {
	dsn := os.Getenv("WELL_TEST_AUDIT_DSN")
	if dsn == "" {
		t.Skip("WELL_TEST_AUDIT_DSN not set")
	}
	ctx := context.Background()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	ds, err := NewDatabaseStorage(db, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ds.Close() }()
	readDB, err := sql.Open("postgres", os.Getenv("WELL_TEST_AUDIT_READ_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	reads, err := NewDatabaseStorage(readDB, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reads.Close() }()

	// The storage chains them: a hash or a predecessor of the caller's own is
	// not used.
	mk := func(id string, typ audit.EventType, actor string, details map[string]interface{}) *audit.AuditEvent {
		ev := &audit.AuditEvent{ID: id, Timestamp: time.Now().UTC().Truncate(time.Microsecond), Type: typ, Action: "login",
			Outcome: audit.OutcomeSuccess, Severity: audit.SeverityWarning, Actor: &audit.Actor{ID: actor, Type: "user", Name: "A"}}
		ev.Details = details
		ev.Source = &audit.Source{IP: "192.0.2.7", Service: "zhen-claude", RequestID: "r-" + id}
		ev.PreviousHash, ev.Hash = "the caller's", "the caller's"
		time.Sleep(time.Millisecond)
		return ev
	}
	e1 := mk("ev-1", audit.EventTypeAuthentication, "alice", nil)
	e2 := mk("ev-2", audit.EventTypeAuthorization, "bob", map[string]interface{}{"n": 1, "tags": []interface{}{"a", "b"}})
	e3 := mk("ev-3", audit.EventTypeSystem, "alice", map[string]interface{}{})
	if err := ds.Store(ctx, e1); err != nil {
		t.Fatal(err)
	}
	if err := ds.StoreBatch(ctx, []*audit.AuditEvent{e2, e3}); err != nil {
		t.Fatal(err)
	}

	for _, want := range []*audit.AuditEvent{e1, e2, e3} {
		got, err := reads.Get(ctx, want.ID)
		if err != nil {
			t.Fatalf("get %s: %v", want.ID, err)
		}
		if !got.VerifyHash() || got.Hash != want.Hash || got.PreviousHash != want.PreviousHash || got.ChainHash != want.ChainHash || got.ChainSeq != want.ChainSeq {
			t.Errorf("%s: hash does not verify after the round trip (timestamp %v vs %v)", want.ID, got.Timestamp, want.Timestamp)
		}
		if got.Type != want.Type || got.Severity != want.Severity || got.Actor.ID != want.Actor.ID || got.Source.RequestID != want.Source.RequestID {
			t.Errorf("%s: fields changed: %+v", want.ID, got)
		}
	}
	if e1.PreviousHash != "" || e2.PreviousHash != e1.ChainHash || e3.PreviousHash != e2.ChainHash || e3.ChainSeq != 3 || e3.HashVersion != 2 {
		t.Errorf("not one chain: %+v, %+v, %+v", e1, e2, e3)
	}
	last, err := reads.GetLastHash(ctx)
	if err != nil || last != e3.ChainHash {
		t.Errorf("last hash %q (%v), want e3's", last, err)
	}
	got, err := reads.Query(ctx, &audit.AuditQuery{ActorIDs: []string{"alice"}, OrderBy: "timestamp", Descending: true, Limit: 1})
	if err != nil || len(got) != 1 || got[0].ID != "ev-3" {
		t.Errorf("query newest alice: %v %v", got, err)
	}
	n, err := reads.Count(ctx, &audit.AuditQuery{Types: []audit.EventType{audit.EventTypeAuthentication, audit.EventTypeAuthorization}})
	if err != nil || n != 2 {
		t.Errorf("count: %d %v", n, err)
	}
	// The table is append-only for the writer.
	if _, err := db.ExecContext(ctx, `UPDATE audit_events SET action = 'x'`); err == nil {
		t.Error("a writer updated an audit event")
	}
	if rep, err := reads.VerifyIntegrity(ctx, chain.Options{}); err != nil || !rep.Whole() || rep.Rows != 3 {
		t.Errorf("the chain: %+v, %v", rep, err)
	}
	// The taxonomy is enforced, and keeps no event out: 004's old type is a
	// note beside one the table takes.
	bad := mk("ev-4", "auth.login", "carol", nil)
	if err := ds.Store(ctx, bad); err != nil {
		t.Fatal(err)
	}
	if got, err := reads.Get(ctx, "ev-4"); err != nil || got.Type != audit.EventTypeSystem || fmt.Sprint(got.Details) != "map[unstorable:map[event_type:auth.login]]" || !got.VerifyHash() {
		t.Errorf("an old-taxonomy event: %+v, %v", got, err)
	}
}

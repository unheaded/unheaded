// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

// The snapshot store against a real PostgreSQL holding the Well's schema, as
// app_zhen on unheaded_zhen (WELL_TEST_ZHEN_DSN; scripts/well/test-zhen-confirm.sh).
// Never pointed at the live Well.

package pgstore

import (
	"context"
	"database/sql"
	"os"
	"testing"

	_ "github.com/lib/pq"

	"unheaded/pkg/champion"
)

func TestWellSnapshots(t *testing.T) {
	dsn := os.Getenv("WELL_TEST_ZHEN_DSN")
	if dsn == "" {
		t.Skip("WELL_TEST_ZHEN_DSN unset (run scripts/well/test-zhen-confirm.sh)")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := New(db)
	ctx := context.Background()
	id, err := s.LogAction(ctx, &champion.Action{SessionID: "exec-test", ActionType: "file.write", Status: "planned", Intent: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSnapshot(ctx, id, "file", "/r/a.txt", "old", "new", map[string]string{"by": "test"}); err != nil {
		t.Fatal(err)
	}
	before, after, err := s.GetSnapshot(ctx, id)
	if err != nil || before != "old" || after != "new" {
		t.Fatalf("%q %q %v", before, after, err)
	}
	// The whole record, by row id, its metadata read back from JSONB and
	// its writer stamped by the Well (migration 067), whatever the insert
	// says (review 3 of the executor, F1).
	all, err := s.SnapshotsOfAction(ctx, id)
	if err != nil || len(all) != 1 || all[0].WrittenBy != "app_zhen" || all[0].ActionID != id {
		t.Fatalf("app_zhen's row: %+v %v", all, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO zhen_action_snapshots (action_id, resource_type, resource_id, content_before, content_after, written_by)
		VALUES ($1, 'file', '/r/a.txt', 'planted', 'new', 'app_zhen_exec')`, id); err != nil {
		t.Fatal(err)
	}
	trusted := s.RequireWriter("app_zhen_exec")
	if rows, err := trusted.SnapshotsOfAction(ctx, id); err != nil || len(rows) != 0 {
		t.Fatalf("app_zhen forged the executor's mark: %+v %v", rows, err)
	}
	if edsn := os.Getenv("WELL_TEST_ZHEN_EXEC_DSN"); edsn != "" {
		edb, err := sql.Open("postgres", edsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = edb.Close() }()
		es := New(edb).RequireWriter("app_zhen_exec")
		if err := es.SaveSnapshot(ctx, id, "file", "/r/b.txt", "", "made", map[string]string{"existed": "false"}); err != nil {
			t.Fatalf("the executor's login cannot snapshot: %v", err)
		}
		rows, err := es.SnapshotsOfAction(ctx, id)
		if err != nil || len(rows) != 1 {
			t.Fatalf("the executor's rows: %+v %v", rows, err)
		}
		r, err := es.GetSnapshotRecord(ctx, rows[0].ID)
		if err != nil || r.ResourceID != "/r/b.txt" || r.After != "made" || !r.HasExisted || r.Existed || r.WrittenBy != "app_zhen_exec" {
			t.Fatalf("record %+v %v", r, err)
		}
		if _, err := es.GetSnapshotRecord(ctx, all[0].ID); err == nil {
			t.Fatal("the executor's store trusted app_zhen's row")
		}
		if _, err := edb.ExecContext(ctx, `UPDATE zhen_action_snapshots SET content_before = 'x' WHERE action_id = $1`, id); err == nil {
			t.Fatal("the executor changed a snapshot")
		}
	} else {
		t.Error("WELL_TEST_ZHEN_EXEC_DSN unset: the executor's snapshots are not tested")
	}
	// app_zhen may add snapshots and read them, never change one.
	if _, err := db.ExecContext(ctx, `UPDATE zhen_action_snapshots SET content_before = 'x' WHERE action_id = $1`, id); err == nil {
		t.Fatal("a snapshot was changed")
	}
}

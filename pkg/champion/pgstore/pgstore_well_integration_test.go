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
	// The whole record, its metadata read back from JSONB (the revert
	// reads whether the file existed before the change).
	if err := s.SaveSnapshot(ctx, id, "file", "/r/b.txt", "", "made", map[string]string{"existed": "false"}); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetSnapshotRecord(ctx, id)
	if err != nil || r.ResourceID != "/r/b.txt" || r.After != "made" || !r.HasExisted || r.Existed {
		t.Fatalf("record %+v %v", r, err)
	}
	// app_zhen may add snapshots and read them, never change one.
	if _, err := db.ExecContext(ctx, `UPDATE zhen_action_snapshots SET content_before = 'x' WHERE action_id = $1`, id); err == nil {
		t.Fatal("a snapshot was changed")
	}
}

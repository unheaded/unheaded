// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package pgstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"unheaded/pkg/champion"
)

// CheckSchema only reads, and names every column the store writes: a
// table missing one is refused at startup, and the store never creates or
// alters it (the migrations own zhen_actions, ERDA 3.3).
func TestCheckSchema(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T, ddl string) *Store {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if ddl != "" {
			if _, err := db.ExecContext(ctx, ddl); err != nil {
				t.Fatal(err)
			}
		}
		return New(db)
	}
	const cols = `id INTEGER PRIMARY KEY, session_id TEXT, action_type TEXT, status TEXT, intent TEXT,
		parameters TEXT, result TEXT, result_summary TEXT, error TEXT, triggered_by TEXT,
		planned_at TEXT, completed_at TEXT`
	if err := open(t, "CREATE TABLE zhen_actions ("+cols+", elapsed_ms INTEGER)").CheckSchema(ctx); err != nil {
		t.Fatalf("complete table refused: %v", err)
	}
	if err := open(t, "CREATE TABLE zhen_actions ("+cols+")").CheckSchema(ctx); !errors.Is(err, ErrSchema) {
		t.Errorf("table without elapsed_ms: %v", err)
	}
	if err := open(t, "").CheckSchema(ctx); !errors.Is(err, ErrSchema) {
		t.Errorf("no table: %v", err)
	}
}

func TestNullableString(t *testing.T) {
	cases := []struct {
		in   string
		want any
	}{
		{"", nil},
		{"hello", "hello"},
		{" ", " "}, // whitespace is content
	}
	for _, c := range cases {
		got := nullableString(c.in)
		if got != c.want {
			t.Errorf("nullableString(%q) = %v; want %v", c.in, got, c.want)
		}
	}
}

func TestFit(t *testing.T) {
	plain := champion.Action{SessionID: "s", ActionType: "file.read", Intent: `Read C:\\x`, Parameters: `{"a":1}`, TriggeredBy: "12345678901234567890"}
	if got := fit(&plain); got != plain {
		t.Errorf("%+v, want it as it was", got)
	}
	got := fit(&champion.Action{SessionID: "a\x00", TriggeredBy: "zhen-agent/qwen2.5-coder", Intent: "b\xff", Parameters: `{"a":1}`})
	want := champion.Action{SessionID: `a\x00`, TriggeredBy: "zhen-agent/qwen2.5-…", Intent: `b\xff`,
		Parameters: `{"parameters":{"a":1},"unstorable":{"triggered_by":"zhen-agent/qwen2.5-coder"}}`}
	if got != want {
		t.Errorf("%+v\nwant %+v", got, want)
	}
	for _, bad := range []string{"{", `{"a":"\u0000"}`, "{\"a\":\"\xff\"}"} {
		if got := fit(&champion.Action{Parameters: bad}); !json.Valid([]byte(got.Parameters)) || strings.Contains(strings.ReplaceAll(got.Parameters, `\\`, ""), `\u0000`) || !strings.Contains(got.Parameters, `"unstorable":{"parameters":`) {
			t.Errorf("%q: %q", bad, got.Parameters)
		}
	}
	if got := fit(&champion.Action{Parameters: `{"a":"\\u0000"}`}); got.Parameters != `{"a":"\\u0000"}` {
		t.Errorf("a backslash and a text: %q", got.Parameters)
	}
}

func TestNew_NotNil(t *testing.T) {
	s := New(nil) // permissive constructor; nil DB is the caller's problem
	if s == nil {
		t.Fatal("New returned nil")
	}
}

// A write's before and after are kept, and the newest for an action is the
// one read back; an action with none is an error, not an empty file
// (review 2026-12-02, M3).
func TestSnapshots(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE zhen_action_snapshots (id INTEGER PRIMARY KEY AUTOINCREMENT, action_id BIGINT NOT NULL,
		resource_type TEXT NOT NULL, resource_id TEXT NOT NULL, content_before TEXT, content_after TEXT, metadata TEXT DEFAULT '{}',
		snapshot_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, written_by TEXT DEFAULT 'app_zhen_exec')`); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	ctx := context.Background()
	if _, _, err := s.GetSnapshot(ctx, 7); err == nil {
		t.Fatal("no snapshot: no error")
	}
	if err := s.SaveSnapshot(ctx, 7, "file", "/r/a.txt", "old", "new", map[string]string{"mode": "0644"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSnapshot(ctx, 7, "file", "/r/a.txt", "", "newer", nil); err != nil {
		t.Fatal(err)
	}
	before, after, err := s.GetSnapshot(ctx, 7)
	if err != nil || before != "" || after != "newer" {
		t.Fatalf("%q %q %v", before, after, err)
	}
	var meta string
	if err := db.QueryRow(`SELECT metadata FROM zhen_action_snapshots WHERE id = 1`).Scan(&meta); err != nil || meta != `{"mode":"0644"}` {
		t.Fatalf("%q %v", meta, err)
	}
	var champ champion.SnapshotStore = s
	_ = champ

	// The whole record by its row id (row 3), with the existed flag read
	// from the metadata and the writer the Well stamped.
	if err := s.SaveSnapshot(ctx, 8, "file", "/r/b.txt", "", "made", map[string]string{"existed": "false"}); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetSnapshotRecord(ctx, 3)
	if err != nil || r.ID != 3 || r.ActionID != 8 || r.WrittenBy != "app_zhen_exec" || r.ResourceType != "file" || r.ResourceID != "/r/b.txt" || r.After != "made" || !r.HasExisted || r.Existed {
		t.Fatalf("record %+v %v", r, err)
	}
	// A row from before the flag says it carries none.
	r, err = s.GetSnapshotRecord(ctx, 1)
	if err != nil || r.HasExisted || r.ActionID != 7 {
		t.Fatalf("old row %+v %v", r, err)
	}
	if _, err := s.GetSnapshotRecord(ctx, 99); err == nil {
		t.Fatal("no snapshot: no error")
	}
	if all, err := s.SnapshotsOfAction(ctx, 7); err != nil || len(all) != 2 || all[0].ID != 1 || all[1].ID != 2 {
		t.Fatalf("rows of action 7: %+v %v", all, err)
	}
	// A row another login wrote: read as it is, refused by a store that
	// trusts the executor alone, and left out of its list (review 3, F1).
	if _, err := db.Exec(`INSERT INTO zhen_action_snapshots (action_id, resource_type, resource_id, content_before, content_after, metadata, written_by) VALUES (8, 'file', '/r/b.txt', 'planted', 'made', '{"existed": "true"}', 'app_zhen')`); err != nil {
		t.Fatal(err)
	}
	if r, err := s.GetSnapshotRecord(ctx, 4); err != nil || r.WrittenBy != "app_zhen" {
		t.Fatalf("hand row %+v %v", r, err)
	}
	exec := s.RequireWriter("app_zhen_exec")
	if _, err := exec.GetSnapshotRecord(ctx, 4); err == nil {
		t.Fatal("a row app_zhen wrote was trusted")
	}
	if r, err := exec.GetSnapshotRecord(ctx, 3); err != nil || r.ID != 3 {
		t.Fatalf("the executor's own row: %+v %v", r, err)
	}
	if all, err := exec.SnapshotsOfAction(ctx, 8); err != nil || len(all) != 1 || all[0].ID != 3 {
		t.Fatalf("trusted rows of action 8: %+v %v", all, err)
	}
	if _, err := db.Exec(`INSERT INTO zhen_action_snapshots (action_id, resource_type, resource_id, metadata) VALUES (11, 'file', '/r/c', '{"existed": true}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSnapshotRecord(ctx, 5); err == nil {
		t.Fatal("metadata with a non-string value was accepted")
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"unheaded/pkg/champion"
	"unheaded/pkg/database"
)

// The Champion's kanban store against a throwaway Well, with other writers
// (scripts/well/test-board-writers.sh).
func TestBoardWriters_TheChampion(t *testing.T) {
	dsn := os.Getenv("WELL_TEST_KANBAN_DSN")
	if dsn == "" {
		t.Skip("WELL_TEST_KANBAN_DSN not set (run scripts/well/test-board-writers.sh)")
	}
	if strings.Contains(dsn, ":5432") {
		t.Fatal("WELL_TEST_KANBAN_DSN names port 5432, the live Well's: refusing")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	st, err := newPGKanbanStore(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	do := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	row := func(id string) (title, status, owner string, live bool) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT title, status, owner, deleted_at IS NULL FROM kanban_tasks WHERE id = $1`, id).
			Scan(&title, &status, &owner, &live); err != nil {
			t.Fatal(err)
		}
		return
	}
	var moved *database.CardConflict

	// The scheduler's way: create, work, update; a person moved the card.
	if err := st.CreateTask(ctx, &champion.KanbanTask{ID: "ch-1", Title: "t", Status: "in-progress", Owner: "zhen-scheduler"}); err != nil {
		t.Fatal(err)
	}
	var created time.Time
	if err := db.QueryRowContext(ctx, `SELECT created_at FROM kanban_tasks WHERE id = 'ch-1'`).Scan(&created); err != nil || time.Since(created) > time.Hour {
		t.Errorf("created_at = %v %v, want now", created, err)
	}
	if err := st.CreateTask(ctx, &champion.KanbanTask{ID: "ch-1", Title: "over", Status: "todo"}); !errors.Is(err, database.ErrCardExists) {
		t.Errorf("a create over a card: %v, want ErrCardExists", err)
	}
	do(`UPDATE kanban_tasks SET status = 'review', owner = 'stevie' WHERE id = 'ch-1'`)
	err = st.UpdateTask(ctx, "ch-1", map[string]any{"status": "done", "progress": 100})
	if !errors.As(err, &moved) || !strings.Contains(err.Error(), "status review") {
		t.Errorf("update of a card somebody moved: %v, want a refusal that says what it is", err)
	}
	if title, status, owner, _ := row("ch-1"); title != "t" || status != "review" || owner != "stevie" {
		t.Errorf("the refused update wrote: %s %s %s", title, status, owner)
	}
	// Told, the second try is made on the card as it is, and names its fields only.
	if err := st.UpdateTask(ctx, "ch-1", map[string]any{"status": "done", "progress": float64(100)}); err != nil {
		t.Fatal(err)
	}
	if title, status, owner, _ := row("ch-1"); title != "t" || status != "done" || owner != "stevie" {
		t.Errorf("after the second try: %s %s %s", title, status, owner)
	}

	// What this daemon wrote it has seen: the next update goes on top.
	if err := st.UpdateTask(ctx, "ch-1", map[string]any{"progress": 50}); err != nil {
		t.Errorf("a second update of our own: %v", err)
	}

	// What kanban_list showed is what the next update is made on.
	do(`INSERT INTO kanban_tasks (id, title) VALUES ('ch-2', 'listed')`)
	if _, err := st.ListTasks(ctx); err != nil {
		t.Fatal(err)
	}
	do(`UPDATE kanban_tasks SET title = 'theirs' WHERE id = 'ch-2'`)
	if err := st.UpdateTask(ctx, "ch-2", map[string]any{"title": "mine"}); !errors.As(err, &moved) {
		t.Errorf("update on an old list: %v", err)
	}
	// A version named by the caller counts before what the daemon saw.
	if err := st.UpdateTask(ctx, "ch-2", map[string]any{"title": "mine", "updated_at": "2026-01-01T00:00:00Z"}); !errors.As(err, &moved) {
		t.Errorf("update naming an old version: %v", err)
	}
	if err := st.UpdateTask(ctx, "ch-2", map[string]any{"title": "mine", "updated_at": 5}); err == nil {
		t.Error("an updated_at that is no time was taken")
	}
	if err := st.UpdateTask(ctx, "ch-2", map[string]any{"priority": 1}); err == nil {
		t.Error("an update that names no field of a card was taken")
	}
	if title, _, _, _ := row("ch-2"); title != "theirs" {
		t.Errorf("title = %q, want theirs", title)
	}

	// Deleted stays deleted, for a daemon that never saw the card too.
	do(`UPDATE kanban_tasks SET deleted_at = now() WHERE id = 'ch-2'`)
	fresh := &pgKanbanStore{inner: database.NewKanbanStore(db)}
	for _, s := range []*pgKanbanStore{st, fresh, fresh} {
		if err := s.UpdateTask(ctx, "ch-2", map[string]any{"title": "back"}); !errors.As(err, &moved) || moved.Now.DeletedAt == nil {
			t.Errorf("update of a deleted card: %v", err)
		}
	}
	if err := st.CreateTask(ctx, &champion.KanbanTask{ID: "ch-2", Title: "back", Status: "todo"}); !errors.Is(err, database.ErrCardExists) {
		t.Errorf("create over a deleted card: %v", err)
	}
	if title, _, _, live := row("ch-2"); live || title != "theirs" {
		t.Errorf("the deleted card was written: %q, live %v", title, live)
	}
}

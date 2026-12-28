// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"strings"
	"testing"

	"unheaded/pkg/champion"
)

// The daemon's own Champions keep a card in the Well's snapshot store before
// they change it.
func TestChampionPool_KeepsACardBeforeItsChange(t *testing.T) {
	cards := newMemKanbanStore()
	if err := cards.CreateTask(context.Background(), &champion.KanbanTask{ID: "task-1", Title: "x", Status: "todo"}); err != nil {
		t.Fatal(err)
	}
	var actions execActions
	var snaps execSnaps
	pool := newChampionPool(&actions, cards)
	pool.snaps = &snaps
	c, err := pool.get(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateKanbanTask(context.Background(), "task-1", map[string]any{"status": "done"}); err != nil {
		t.Fatal(err)
	}
	if len(snaps.before) != 1 || !strings.Contains(snaps.before[0], `"todo"`) {
		t.Fatalf("snapshots %q", snaps.before)
	}
}

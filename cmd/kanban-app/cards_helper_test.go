// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net/url"
	"testing"
	"time"

	"unheaded/pkg/database"
)

// UpdateTask saves a whole card as its test last saw it.
func (tm *TaskManager) UpdateTask(ctx context.Context, t *Task) error {
	saved, err := tm.ChangeCard(ctx, t.ID, t.UpdatedAt, wholeCard(t))
	if err == nil {
		*t = *saved
	}
	return err
}

// DeleteTask deletes a card as the board has it now.
func (tm *TaskManager) DeleteTask(ctx context.Context, id string) error {
	var seen time.Time
	if t := tm.get(id); t != nil {
		seen = t.UpdatedAt
	}
	return tm.DeleteCard(ctx, id, seen)
}

func (tm *TaskManager) addTask(t *Task)           { tm.put(t) }
func (tm *TaskManager) getTask(id string) *Task   { return tm.get(id) }
func (tm *TaskManager) taskExists(id string) bool { return tm.get(id) != nil }

func wholeCard(t *Task) database.CardChange {
	c := *t
	return database.CardChange{Title: &c.Title, Description: &c.Description, Status: &c.Status, Type: &c.Type, Owner: &c.Owner, Progress: &c.Progress}
}

// saveCard puts a card into a store behind the board's back.
func saveCard(t *testing.T, st TaskStore, task *Task) {
	t.Helper()
	if g, ok := st.(*wellGate); ok {
		st = g.store()
	}
	if err := st.(*Store).SaveTask(task); err != nil {
		t.Fatal(err)
	}
}

// asStored is a card's updated_at as a store has it.
func asStored(t *testing.T, st TaskStore, id string) time.Time {
	t.Helper()
	card, err := st.GetTask(id)
	if err != nil {
		t.Fatal(err)
	}
	return card.UpdatedAt
}

// seenQuery is the query a DELETE says what it saw with.
func seenQuery(at time.Time) string {
	return "updated_at=" + url.QueryEscape(at.Format(time.RFC3339Nano))
}

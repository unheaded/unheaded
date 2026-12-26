// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"unheaded/pkg/database"
)

// cardWriter is every way a card is written. A writer names the fields it
// changes and the card as it saw it (seen: the updated_at it read); a card
// that is no longer so is not written: *cardConflict.
type cardWriter interface {
	// CreateTask adds a new card and returns it as stored. ErrStoreExists:
	// the id is taken, by a deleted card too.
	CreateTask(task *Task) (*Task, error)
	ChangeTask(id string, seen time.Time, c database.CardChange) (*Task, error)
	DeleteTask(id string, seen time.Time) error
}

// TaskStore is the interface for kanban task persistence. The Well
// (PgStore) is the only production store: the SQLite fallback of
// 2026-10-28 is gone, and without the Well the board waits, read-only
// (well_wait.go). The SQLite Store lives on in sqlite_store_test.go as a
// test fixture.
type TaskStore interface {
	cardWriter
	GetAllTasks() ([]Task, error)
	GetTask(id string) (*Task, error)
	TaskCount() (int, error)
	Close() error
}

// digester is a store that can say cheaply whether any card changed.
type digester interface {
	Digest(ctx context.Context) (string, error)
}

// archiveStore is a store that keeps deleted and archived cards.
type archiveStore interface {
	GetDeletedTasks() ([]Task, error)
	GetArchivedTasks() ([]Task, error)
	RestoreTask(id string, seen time.Time) (*Task, error)
}

// ============================================================================
// ERRORS
// ============================================================================

var (
	ErrStoreNilTask     = errors.New("task cannot be nil")
	ErrStoreEmptyTaskID = errors.New("task ID cannot be empty")
	ErrStoreNotFound    = errors.New("task not found in store")
	ErrStoreExists      = errors.New("task already exists in store")

	// errNoArchive and errNoDigest are a store that lacks the ability.
	errNoArchive = errors.New("the store keeps no deleted or archived cards")
	errNoDigest  = errors.New("the store has no digest")
)

// cardConflict is a write refused because the card is no longer as its
// writer saw it. Nothing was written; Now is the card as it is.
type cardConflict struct{ Now Task }

// Reason is changed, deleted or archived.
func (e *cardConflict) Reason() string {
	switch {
	case e.Now.DeletedAt != nil:
		return "deleted"
	case e.Now.ArchivedAt != nil:
		return "archived"
	}
	return "changed"
}

func (e *cardConflict) Error() string {
	return fmt.Sprintf("the card was %s by someone else since you read it; nothing was saved", e.Reason())
}

// applyChange writes the fields c names into t.
func applyChange(t *Task, c database.CardChange) {
	for _, f := range []struct{ to, from *string }{
		{&t.Title, c.Title}, {&t.Description, c.Description}, {&t.Status, c.Status}, {&t.Type, c.Type}, {&t.Owner, c.Owner},
	} {
		if f.from != nil {
			*f.to = *f.from
		}
	}
	if c.Progress != nil {
		t.Progress = *c.Progress
	}
}

// without drops from c the fields t holds already.
func without(c database.CardChange, t *Task) database.CardChange {
	for _, f := range []struct {
		want **string
		have string
	}{
		{&c.Title, t.Title}, {&c.Description, t.Description}, {&c.Status, t.Status}, {&c.Type, t.Type}, {&c.Owner, t.Owner},
	} {
		if *f.want != nil && **f.want == f.have {
			*f.want = nil
		}
	}
	if c.Progress != nil && *c.Progress == t.Progress {
		c.Progress = nil
	}
	return c
}

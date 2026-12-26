// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"unheaded/pkg/database"
)

// PgStore adapts database.KanbanStore to the kanban-app TaskStore interface.
// It translates between the app-local Task type and database.KanbanTask,
// and injects a background context for each call (the SQLite Store methods
// do not accept contexts — the interface is kept simple for backwards compat).
type PgStore struct {
	inner *database.KanbanStore
	db    *sql.DB // retained for Close()
}

// kanbanMigrations are the ledger rows (ADR-101) the Postgres store needs
// in unheaded_app: 003 defines kanban_tasks, 007 grants app_kanban its
// rows. Reading the ledger as app_kanban needs 038's SELECT grant.
var kanbanMigrations = []string{"003_app_schema.sql", "007_grants.sql"}

// startupCheckTimeout bounds the ledger and shape checks at startup.
const startupCheckTimeout = 10 * time.Second

// NewPgStore creates a Postgres-backed TaskStore. It refuses to start when
// The Well's ledger lacks kanban's migrations or the kanban_tasks shape is
// incomplete (migrations define the table, never this process: M-073).
func NewPgStore(db *sql.DB) (*PgStore, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startupCheckTimeout)
	defer cancel()
	if err := database.RequireMigrations(ctx, db, kanbanMigrations...); err != nil {
		return nil, err
	}
	ks := database.NewKanbanStore(db)
	if err := ks.CheckSchema(ctx); err != nil {
		return nil, err
	}
	return &PgStore{inner: ks, db: db}, nil
}

// wellStore decides the store from database.Connect's result. A Well that
// is not configured or does not answer (connErr) gives (nil, nil): the
// caller falls back to SQLite, which is for dev runs without a Well. A Well
// that answers but whose ledger or shape is not kanban's gives an error and
// the caller refuses to start: falling back there would split the board
// between the Well and a local file (cards come from the Well).
func wellStore(db *sql.DB, connErr error) (TaskStore, error) {
	if connErr != nil || db == nil {
		return nil, nil
	}
	st, err := NewPgStore(db)
	if err != nil {
		db.Close() // #nosec G104 -- cleanup on an error path; the caller reports err
		return nil, err
	}
	return st, nil
}

func (p *PgStore) GetAllTasks() ([]Task, error) {
	return fromPgTasks(p.inner.GetAllTasks(context.Background()))
}

func (p *PgStore) GetTask(id string) (*Task, error) {
	pt, err := p.inner.GetTask(context.Background(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrStoreNotFound
		}
		return nil, err
	}
	t := fromPgTask(*pt)
	return &t, nil
}

// fromPg translates pkg/database's answer to a write.
func fromPg(pt *database.KanbanTask, err error) (*Task, error) {
	var moved *database.CardConflict
	switch {
	case err == nil:
		t := fromPgTask(*pt)
		return &t, nil
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrStoreNotFound
	case errors.Is(err, database.ErrCardExists):
		return nil, ErrStoreExists
	case errors.As(err, &moved):
		return nil, &cardConflict{Now: fromPgTask(moved.Now)}
	}
	return nil, err
}

func (p *PgStore) CreateTask(task *Task) (*Task, error) {
	if task == nil {
		return nil, ErrStoreNilTask
	}
	if task.ID == "" {
		return nil, ErrStoreEmptyTaskID
	}
	pt := toPgTask(*task)
	return fromPg(p.inner.CreateTask(context.Background(), &pt))
}

func (p *PgStore) ChangeTask(id string, seen time.Time, c database.CardChange) (*Task, error) {
	if id == "" {
		return nil, ErrStoreEmptyTaskID
	}
	return fromPg(p.inner.ChangeTask(context.Background(), id, seen, c))
}

func (p *PgStore) DeleteTask(id string, seen time.Time) error {
	if id == "" {
		return ErrStoreEmptyTaskID
	}
	if err := p.inner.DeleteTask(context.Background(), id, seen); err != nil {
		_, err = fromPg(nil, err)
		return err
	}
	return nil
}

// RestoreTask implements archiveStore.
func (p *PgStore) RestoreTask(id string, seen time.Time) (*Task, error) {
	return fromPg(p.inner.RestoreTask(context.Background(), id, seen))
}

func fromPgTasks(pts []database.KanbanTask, err error) ([]Task, error) {
	if err != nil {
		return nil, err
	}
	out := make([]Task, len(pts))
	for i, t := range pts {
		out[i] = fromPgTask(t)
	}
	return out, nil
}

// GetDeletedTasks implements archiveStore.
func (p *PgStore) GetDeletedTasks() ([]Task, error) {
	return fromPgTasks(p.inner.GetDeletedTasks(context.Background()))
}

// GetArchivedTasks implements archiveStore.
func (p *PgStore) GetArchivedTasks() ([]Task, error) {
	return fromPgTasks(p.inner.GetArchivedTasks(context.Background()))
}

// Digest implements digester.
func (p *PgStore) Digest(ctx context.Context) (string, error) { return p.inner.Digest(ctx) }

func (p *PgStore) TaskCount() (int, error) {
	return p.inner.TaskCount(context.Background())
}

// NewestChange is when any card last changed, as the Well says.
func (p *PgStore) NewestChange(ctx context.Context) (time.Time, bool, error) {
	return p.inner.NewestChange(ctx)
}

// Ping reports whether the Well answers on this store's connections.
func (p *PgStore) Ping(ctx context.Context) error { return p.db.PingContext(ctx) }

func (p *PgStore) Close() error {
	// Close the underlying Postgres connection.
	return p.db.Close()
}

// ============================================================================
// Conversion helpers
// ============================================================================

func fromPgTask(pt database.KanbanTask) Task {
	return Task{
		ID:          pt.ID,
		GUID:        pt.GUID,
		Title:       pt.Title,
		Description: pt.Description,
		Status:      pt.Status,
		Type:        pt.Type,
		Owner:       pt.Owner,
		Progress:    pt.Progress,
		CreatedAt:   pt.CreatedAt,
		UpdatedAt:   pt.UpdatedAt,
		DeletedAt:   pt.DeletedAt,
		ArchivedAt:  pt.ArchivedAt,
		Commits:     pt.Commits,
	}
}

func toPgTask(t Task) database.KanbanTask {
	return database.KanbanTask{
		ID:          t.ID,
		GUID:        t.GUID,
		Title:       t.Title,
		Description: t.Description,
		Status:      t.Status,
		Type:        t.Type,
		Owner:       t.Owner,
		Progress:    t.Progress,
		CreatedAt:   t.CreatedAt,
		UpdatedAt:   t.UpdatedAt,
		DeletedAt:   t.DeletedAt,
		ArchivedAt:  t.ArchivedAt,
		Commits:     t.Commits,
	}
}

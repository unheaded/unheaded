// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// KanbanTask mirrors the kanban-app Task type for Postgres persistence.
// Field names and JSON tags match the kanban-app's canonical Task struct.
type KanbanTask struct {
	ID          string     `json:"id"`
	GUID        string     `json:"guid,omitempty"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Status      string     `json:"status"`
	Type        string     `json:"type,omitempty"`
	Owner       string     `json:"owner,omitempty"`
	Progress    int        `json:"progress,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	DeletedAt   *time.Time `json:"deleted_at,omitempty"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	Commits     string     `json:"commits,omitempty"` // JSONB array of {hash, message, date}
}

// KanbanStore provides Postgres-backed task persistence.
// It implements the same operations as the SQLite Store in cmd/kanban-app/store.go,
// allowing the kanban-app to swap backends transparently.
type KanbanStore struct {
	db *sql.DB
}

// NewKanbanStore wraps an existing Postgres connection for kanban task CRUD.
// The caller must ensure the kanban_tasks table exists (created by migrations).
func NewKanbanStore(db *sql.DB) *KanbanStore {
	return &KanbanStore{db: db}
}

// NewestChange is the newest updated_at in kanban_tasks: any touch of any
// card, deleted and archived ones too. ok is false for an empty table. It
// reads one value and needs only SELECT.
func (s *KanbanStore) NewestChange(ctx context.Context) (at time.Time, ok bool, err error) {
	var t sql.NullTime
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(updated_at) FROM kanban_tasks`).Scan(&t); err != nil {
		return time.Time{}, false, err
	}
	return t.Time, t.Valid, nil
}

// ErrSchema reports that The Well lacks the kanban_tasks shape this store
// reads and writes.
var ErrSchema = errors.New("kanban_tasks schema missing or incomplete: run well-migrate (ADR-101)")

// CheckSchema confirms kanban_tasks has every column the store uses. The
// table is defined by db/migrations (003, applied by db/init.sh or
// well-migrate), never at startup: the store runs as app_kanban, which may
// read and write rows but not change the table (ERDA W-02, 3.3). It reads
// nothing (LIMIT 0), so it needs only SELECT.
func (s *KanbanStore) CheckSchema(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, guid, title, description, status, type, owner, progress,
		       created_at, updated_at, deleted_at, archived_at, commits
		FROM kanban_tasks LIMIT 0`)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSchema, err)
	}
	return rows.Close()
}

// GetAllTasks returns active tasks (not deleted, not archived) ordered by creation time.
func (s *KanbanStore) GetAllTasks(ctx context.Context) ([]KanbanTask, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(guid::text, ''), title, description, status, type, owner, progress,
		       created_at, updated_at, deleted_at, archived_at, COALESCE(commits::text, '[]')
		FROM kanban_tasks
		WHERE deleted_at IS NULL AND archived_at IS NULL
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query kanban tasks: %w", err)
	}
	defer rows.Close()

	var tasks []KanbanTask
	for rows.Next() {
		var t KanbanTask
		if err := rows.Scan(&t.ID, &t.GUID, &t.Title, &t.Description, &t.Status,
			&t.Type, &t.Owner, &t.Progress, &t.CreatedAt, &t.UpdatedAt,
			&t.DeletedAt, &t.ArchivedAt, &t.Commits); err != nil {
			return nil, fmt.Errorf("scan kanban task: %w", err)
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// GetTask returns a single task by ID or GUID, or sql.ErrNoRows if not found.
func (s *KanbanStore) GetTask(ctx context.Context, id string) (*KanbanTask, error) {
	var t KanbanTask
	err := s.db.QueryRowContext(ctx, `
		SELECT id, COALESCE(guid::text, ''), title, description, status, type, owner, progress,
		       created_at, updated_at, deleted_at, archived_at, COALESCE(commits::text, '[]')
		FROM kanban_tasks WHERE id = $1 OR guid::text = $1
	`, id).Scan(&t.ID, &t.GUID, &t.Title, &t.Description, &t.Status,
		&t.Type, &t.Owner, &t.Progress, &t.CreatedAt, &t.UpdatedAt,
		&t.DeletedAt, &t.ArchivedAt, &t.Commits)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// kanbanCols is every column of a card, in scanCard's order.
const kanbanCols = `id, COALESCE(guid::text, ''), title, description, status, type, owner, progress,
	created_at, updated_at, deleted_at, archived_at, COALESCE(commits::text, '[]')`

func scanCard(row *sql.Row) (*KanbanTask, error) {
	var t KanbanTask
	if err := row.Scan(&t.ID, &t.GUID, &t.Title, &t.Description, &t.Status,
		&t.Type, &t.Owner, &t.Progress, &t.CreatedAt, &t.UpdatedAt,
		&t.DeletedAt, &t.ArchivedAt, &t.Commits); err != nil {
		return nil, err
	}
	return &t, nil
}

// CardChange names the fields a writer changes; nil leaves a field as the
// Well holds it.
type CardChange struct {
	Title, Description, Status, Type, Owner *string
	Progress                                *int
}

// Empty reports a change that names no field.
func (c CardChange) Empty() bool { return c == CardChange{} }

// ErrCardExists is a create for an id the table has already, on the board,
// archived or deleted. Nothing was written.
var ErrCardExists = errors.New("a card with this id exists already")

// CardConflict is a write refused because the card is no longer as its
// writer saw it. Nothing was written; Now is the card as it is.
type CardConflict struct{ Now KanbanTask }

func (e *CardConflict) Error() string {
	what := "was changed"
	switch {
	case e.Now.DeletedAt != nil:
		what = "was deleted"
	case e.Now.ArchivedAt != nil:
		what = "was archived"
	}
	return fmt.Sprintf("card %s %s since it was read", e.Now.ID, what)
}

// refused says why a conditional write met no row: sql.ErrNoRows when there
// is no such card, else a *CardConflict with the card as it is now.
func (s *KanbanStore) refused(ctx context.Context, id string) error {
	now, err := scanCard(s.db.QueryRowContext(ctx, `SELECT `+kanbanCols+` FROM kanban_tasks WHERE id = $1`, id))
	if err != nil {
		return err
	}
	return &CardConflict{Now: *now}
}

// CreateTask inserts a new card and returns it as the Well holds it. An id
// the table has already is ErrCardExists: a create never overwrites a card
// and never brings a deleted one back.
func (s *KanbanStore) CreateTask(ctx context.Context, t *KanbanTask) (*KanbanTask, error) {
	if t == nil {
		return nil, fmt.Errorf("task cannot be nil")
	}
	created := sql.NullTime{Time: t.CreatedAt, Valid: !t.CreatedAt.IsZero()}
	got, err := scanCard(s.db.QueryRowContext(ctx, `
		INSERT INTO kanban_tasks (id, title, description, status, type, owner, progress, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, COALESCE($8::timestamptz, NOW()), NOW())
		ON CONFLICT (id) DO NOTHING
		RETURNING `+kanbanCols,
		t.ID, t.Title, t.Description, t.Status, t.Type, t.Owner, t.Progress, created))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCardExists
	}
	return got, err
}

// ChangeTask writes the fields c names, and only if the card is on the board
// and still as its writer saw it: seen is the updated_at they read (the
// table's trigger renews it on every update, whoever writes). Otherwise
// nothing is written and the error is refused's.
func (s *KanbanStore) ChangeTask(ctx context.Context, id string, seen time.Time, c CardChange) (*KanbanTask, error) {
	got, err := scanCard(s.db.QueryRowContext(ctx, `
		UPDATE kanban_tasks SET
			title       = COALESCE($3::text, title),
			description = COALESCE($4::text, description),
			status      = COALESCE($5::text, status),
			type        = COALESCE($6::text, type),
			owner       = COALESCE($7::text, owner),
			progress    = COALESCE($8::integer, progress),
			updated_at  = NOW()
		WHERE id = $1 AND updated_at = $2 AND deleted_at IS NULL AND archived_at IS NULL
		RETURNING `+kanbanCols,
		id, seen, c.Title, c.Description, c.Status, c.Type, c.Owner, c.Progress))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, s.refused(ctx, id)
	}
	return got, err
}

// DeleteTask soft-deletes a card (deleted_at; the row stays) if it is on the
// board and still as its writer saw it, as ChangeTask.
func (s *KanbanStore) DeleteTask(ctx context.Context, id string, seen time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE kanban_tasks SET deleted_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND updated_at = $2 AND deleted_at IS NULL AND archived_at IS NULL`, id, seen)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return s.refused(ctx, id)
	}
	return nil
}

// Digest is a short text that differs after any change to any card, by
// anyone: the number of rows and a sum over each row's id and version (xmin,
// the transaction that wrote it). MAX(updated_at) would miss a hard delete,
// and an update by a transaction that began before the newest one.
func (s *KanbanStore) Digest(ctx context.Context) (string, error) {
	var d string
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*)::text || ':' || COALESCE(sum(hashtextextended(id || ':' || xmin::text, 0)), 0)::text
		FROM kanban_tasks`).Scan(&d)
	return d, err
}

// ArchiveTask marks a task as archived (retained but hidden from board).
func (s *KanbanStore) ArchiveTask(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE kanban_tasks SET archived_at = NOW(), updated_at = NOW() WHERE id = $1 AND archived_at IS NULL
	`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// RestoreTask puts a deleted or archived card back on the board, if it is
// still as its writer saw it, as ChangeTask. This is the only way back.
func (s *KanbanStore) RestoreTask(ctx context.Context, id string, seen time.Time) (*KanbanTask, error) {
	got, err := scanCard(s.db.QueryRowContext(ctx, `
		UPDATE kanban_tasks SET deleted_at = NULL, archived_at = NULL, updated_at = NOW()
		WHERE id = $1 AND updated_at = $2 AND (deleted_at IS NOT NULL OR archived_at IS NOT NULL)
		RETURNING `+kanbanCols, id, seen))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, s.refused(ctx, id)
	}
	return got, err
}

// GetDeletedTasks returns soft-deleted tasks.
func (s *KanbanStore) GetDeletedTasks(ctx context.Context) ([]KanbanTask, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(guid::text, ''), title, description, status, type, owner, progress,
		       created_at, updated_at, deleted_at, archived_at, COALESCE(commits::text, '[]')
		FROM kanban_tasks WHERE deleted_at IS NOT NULL ORDER BY deleted_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []KanbanTask
	for rows.Next() {
		var t KanbanTask
		if err := rows.Scan(&t.ID, &t.GUID, &t.Title, &t.Description, &t.Status,
			&t.Type, &t.Owner, &t.Progress, &t.CreatedAt, &t.UpdatedAt,
			&t.DeletedAt, &t.ArchivedAt, &t.Commits); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// GetArchivedTasks returns archived tasks.
func (s *KanbanStore) GetArchivedTasks(ctx context.Context) ([]KanbanTask, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(guid::text, ''), title, description, status, type, owner, progress,
		       created_at, updated_at, deleted_at, archived_at, COALESCE(commits::text, '[]')
		FROM kanban_tasks WHERE archived_at IS NOT NULL AND deleted_at IS NULL ORDER BY archived_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []KanbanTask
	for rows.Next() {
		var t KanbanTask
		if err := rows.Scan(&t.ID, &t.GUID, &t.Title, &t.Description, &t.Status,
			&t.Type, &t.Owner, &t.Progress, &t.CreatedAt, &t.UpdatedAt,
			&t.DeletedAt, &t.ArchivedAt, &t.Commits); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

// HardDeleteTask permanently removes a task (admin use only).
func (s *KanbanStore) HardDeleteTask(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM kanban_tasks WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// TaskCount returns the number of rows in kanban_tasks.
func (s *KanbanStore) TaskCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM kanban_tasks`).Scan(&count)
	return count, err
}

// Close is a no-op — the underlying *sql.DB is owned by the caller.
func (s *KanbanStore) Close() error {
	return nil
}

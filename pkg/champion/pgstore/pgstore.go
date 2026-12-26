// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

// Package pgstore implements champion.ActionStore against PostgreSQL
// (The Well). Every Champion gate decision and every underlying tool
// op (file read/write/patch, kanban CRUD) is logged to the
// zhen_actions table for full auditability.
//
// Replaces the stderrActionStore stub that ships with the daemons —
// production deployments wire this in with a DSN to The Well's
// unheaded_zhen database (ADR-149; it was unheaded_app until migration 052).
//
// The table is defined by db/migrations (009, 011, 020), applied by
// db/init.sh or well-migrate (ADR-101), never at startup: the daemon runs
// as a role that may write rows but not change tables (ERDA W-02, 3.3).
// CheckSchema confirms the shape on startup. In unheaded_zhen (052) the
// columns this store leaves empty are NOT NULL with a default, so an empty
// Go string is written as that default (COALESCE), never as NULL; the
// readers below still accept NULL from rows written before the move.
//
//	zhen_actions (id, session_id, action_type, status, intent,
//	              parameters, result, result_summary, error,
//	              triggered_by, planned_at, completed_at, elapsed_ms)
package pgstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"unheaded/pkg/audit/chain"
	"unheaded/pkg/champion"
)

// ErrSchema reports that The Well lacks the zhen_actions shape this store
// writes.
var ErrSchema = errors.New("zhen_actions schema missing or incomplete: run well-migrate (ADR-101)")

// Store implements champion.ActionStore against PostgreSQL.
type Store struct {
	db     *sql.DB
	writer string // when set, snapshot reads return only rows this login wrote
}

// RequireWriter returns a store whose snapshot reads return only rows the
// login role wrote (zhen_action_snapshots.written_by, set by the Well itself:
// migration 067). The executor writes its snapshots as app_zhen_exec, and a
// revert trusts no other row: every Zhen service logs in as app_zhen and
// app_zhen may insert snapshot rows (review 3 of the executor, F1).
func (s *Store) RequireWriter(role string) *Store {
	return &Store{db: s.db, writer: role}
}

// New wraps an open *sql.DB. The DB must already be connected and
// pinged; call CheckSchema once on daemon startup.
func New(db *sql.DB) *Store {
	return &Store{db: db}
}

// CheckSchema confirms zhen_actions has every column the store uses. It
// reads nothing (LIMIT 0), so it needs only SELECT.
func (s *Store) CheckSchema(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, action_type, status, intent, parameters, result,
		       result_summary, error, triggered_by, planned_at, completed_at, elapsed_ms
		FROM zhen_actions LIMIT 0`)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSchema, err)
	}
	return rows.Close()
}

// The widths of zhen_actions' columns (db/migrations/052), in characters, and
// how many bytes a text without one may have.
const (
	maxSession     = 64
	maxActionType  = 50
	maxTriggeredBy = 20
	maxText        = 64 << 10
)

// short is s as a column of n characters takes it: escaped (chain.Escape), and
// ending in an ellipsis where it does not fit.
func short(s string, n int) string {
	r := []rune(chain.Escape(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

// fit is the action as the table takes it, whatever a caller or a model says of
// itself: an action the log refused was in no record at all, and a caller's name
// of more than 20 characters was enough. What a column does not hold whole is in
// the parameters, under "unstorable" by the column's name.
func fit(a *champion.Action) champion.Action {
	notes := map[string]string{}
	column := func(name, s string, n int) string {
		c := short(s, n)
		if whole := chain.Escape(s); c != whole {
			notes[name] = chain.Text(s, 1024)
		}
		return c
	}
	row := champion.Action{
		SessionID:   column("session_id", a.SessionID, maxSession),
		ActionType:  column("action_type", a.ActionType, maxActionType),
		TriggeredBy: column("triggered_by", a.TriggeredBy, maxTriggeredBy),
		Intent:      chain.Text(a.Intent, maxText),
		Parameters:  a.Parameters,
	}
	// jsonb refuses a \u0000, which only a backslash that is itself escaped may
	// come before.
	text := strings.ReplaceAll(a.Parameters, `\\`, "")
	if a.Parameters != "" && (!json.Valid([]byte(a.Parameters)) || !utf8.ValidString(a.Parameters) || strings.Contains(text, `\u0000`)) {
		notes["parameters"] = chain.Text(a.Parameters, maxText)
		row.Parameters = ""
	}
	if len(notes) > 0 {
		m := map[string]any{"unstorable": notes}
		if row.Parameters != "" {
			m["parameters"] = json.RawMessage(row.Parameters)
		}
		if b, err := json.Marshal(m); err == nil {
			row.Parameters = string(b)
		}
	}
	return row
}

// LogAction records a new action with status=planned. The returned id
// must be passed to UpdateAction to mark completion.
func (s *Store) LogAction(ctx context.Context, action *champion.Action) (int64, error) {
	if action.PlannedAt.IsZero() {
		action.PlannedAt = time.Now().UTC()
	}
	row := fit(action)
	var id int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO zhen_actions
		   (session_id, action_type, status, intent, parameters,
		    triggered_by, planned_at)
		 VALUES ($1, $2, $3, $4, COALESCE($5::jsonb, '{}'), COALESCE($6, 'user'), $7)
		 RETURNING id`,
		row.SessionID, row.ActionType, action.Status,
		row.Intent, nullableString(row.Parameters),
		nullableString(row.TriggeredBy), action.PlannedAt,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("insert action: %w", err)
	}
	action.ID = id
	return id, nil
}

// UpdateAction marks an in-flight action complete. The completed_at
// column is set by NOW() at the database side so the timestamp is
// authoritative across daemons sharing the same store.
func (s *Store) UpdateAction(ctx context.Context, id int64, status, result, errMsg string, elapsedMs int) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE zhen_actions
		    SET status         = $1,
		        result_summary = COALESCE($2, ''),
		        error          = COALESCE($3, ''),
		        elapsed_ms     = $4,
		        completed_at   = NOW()
		  WHERE id = $5`,
		status, nullableString(chain.Text(result, maxText)), nullableString(chain.Text(errMsg, maxText)), min(max(elapsedMs, 0), math.MaxInt32), id,
	)
	if err != nil {
		return fmt.Errorf("update action %d: %w", id, err)
	}
	return nil
}

// GetActions returns the most-recent `limit` actions for a session,
// newest-first.
func (s *Store) GetActions(ctx context.Context, sessionID string, limit int) ([]champion.Action, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, session_id, action_type, status, intent, parameters,
		        result, result_summary, error, triggered_by,
		        planned_at, completed_at, elapsed_ms
		   FROM zhen_actions
		  WHERE session_id = $1
		  ORDER BY id DESC
		  LIMIT $2`,
		short(sessionID, maxSession), limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query actions: %w", err)
	}
	defer rows.Close()

	var actions []champion.Action
	for rows.Next() {
		var (
			a           champion.Action
			intent      sql.NullString
			parameters  sql.NullString
			result      sql.NullString
			summary     sql.NullString
			errMsg      sql.NullString
			triggeredBy sql.NullString
			completedAt sql.NullTime
			elapsedMs   sql.NullInt64
		)
		if err := rows.Scan(
			&a.ID, &a.SessionID, &a.ActionType, &a.Status,
			&intent, &parameters, &result, &summary, &errMsg, &triggeredBy,
			&a.PlannedAt, &completedAt, &elapsedMs,
		); err != nil {
			return nil, fmt.Errorf("scan action: %w", err)
		}
		a.Intent = intent.String
		a.Parameters = parameters.String
		a.Result = result.String
		a.ResultSummary = summary.String
		a.Error = errMsg.String
		a.TriggeredBy = triggeredBy.String
		if completedAt.Valid {
			a.CompletedAt = completedAt.Time
		}
		if elapsedMs.Valid {
			a.ElapsedMs = int(elapsedMs.Int64)
		}
		actions = append(actions, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate actions: %w", err)
	}
	return actions, nil
}

// SaveSnapshot keeps the before and after of one change in
// zhen_action_snapshots (append-only: app_zhen may only INSERT and SELECT),
// so the change can be reverted (champion.SnapshotStore; review 2026-12-02,
// M3: nothing implemented it).
func (s *Store) SaveSnapshot(ctx context.Context, actionID int64, resourceType, resourceID, before, after string, metadata map[string]string) error {
	meta := "{}"
	if len(metadata) > 0 {
		b, err := json.Marshal(metadata)
		if err != nil {
			return fmt.Errorf("snapshot metadata: %w", err)
		}
		meta = string(b)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO zhen_action_snapshots (action_id, resource_type, resource_id, content_before, content_after, metadata)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		actionID, resourceType, resourceID, before, after, meta); err != nil {
		return fmt.Errorf("insert snapshot: %w", err)
	}
	return nil
}

// GetSnapshot reads the newest snapshot of an action.
func (s *Store) GetSnapshot(ctx context.Context, actionID int64) (string, string, error) {
	var before, after sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT content_before, content_after FROM zhen_action_snapshots WHERE action_id = $1 ORDER BY id DESC LIMIT 1`,
		actionID).Scan(&before, &after)
	if err != nil {
		return "", "", fmt.Errorf("snapshot of action %d: %w", actionID, err)
	}
	return before.String, after.String, nil
}

// snapshotCols is what a snapshot read selects, in scanSnapshot's order.
const snapshotCols = `id, action_id, COALESCE(written_by, ''), resource_type, resource_id, content_before, content_after, metadata`

func scanSnapshot(row interface{ Scan(...any) error }) (champion.SnapshotRecord, error) {
	var (
		id, actionID             int64
		writer                   string
		resourceType, resourceID string
		before, after, meta      sql.NullString
	)
	if err := row.Scan(&id, &actionID, &writer, &resourceType, &resourceID, &before, &after, &meta); err != nil {
		return champion.SnapshotRecord{}, err
	}
	var metadata map[string]string
	if meta.Valid && meta.String != "" {
		// A value that is not a string (a hand-written row) is refused,
		// not guessed at.
		if err := json.Unmarshal([]byte(meta.String), &metadata); err != nil {
			return champion.SnapshotRecord{}, fmt.Errorf("snapshot %d: metadata: %w", id, err)
		}
	}
	r := champion.NewSnapshotRecord(resourceType, resourceID, before.String, after.String, metadata)
	r.ID, r.ActionID, r.WrittenBy = id, actionID, writer
	return r, nil
}

// GetSnapshotRecord reads one snapshot row by its id, with its metadata (the
// revert reads whether the file existed before the change). With
// RequireWriter set, a row another login wrote is refused.
func (s *Store) GetSnapshotRecord(ctx context.Context, snapshotID int64) (champion.SnapshotRecord, error) {
	r, err := scanSnapshot(s.db.QueryRowContext(ctx,
		`SELECT `+snapshotCols+` FROM zhen_action_snapshots WHERE id = $1`, snapshotID))
	if err != nil {
		return champion.SnapshotRecord{}, fmt.Errorf("snapshot %d: %w", snapshotID, err)
	}
	if s.writer != "" && r.WrittenBy != s.writer {
		return champion.SnapshotRecord{}, fmt.Errorf("snapshot %d was written by %q, not %q: not trusted", snapshotID, r.WrittenBy, s.writer)
	}
	return r, nil
}

// SnapshotsOfAction reads an action's snapshot rows, oldest first; with
// RequireWriter set, only the rows that login wrote.
func (s *Store) SnapshotsOfAction(ctx context.Context, actionID int64) ([]champion.SnapshotRecord, error) {
	q := `SELECT ` + snapshotCols + ` FROM zhen_action_snapshots WHERE action_id = $1`
	args := []any{actionID}
	if s.writer != "" {
		q += ` AND written_by = $2`
		args = append(args, s.writer)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY id LIMIT 16`, args...)
	if err != nil {
		return nil, fmt.Errorf("snapshots of action %d: %w", actionID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []champion.SnapshotRecord
	for rows.Next() {
		r, err := scanSnapshot(rows)
		if err != nil {
			return nil, fmt.Errorf("snapshots of action %d: %w", actionID, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// nullableString converts an empty string to a SQL NULL via
// sql.NullString. Keeps the DB clean of empty-string placeholders.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

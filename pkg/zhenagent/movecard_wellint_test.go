// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package zhenagent

import (
	"context"
	"testing"
)

// moveCases against a throwaway Well, the worker as app_zhen
// (scripts/well/test-board-writers.sh, test-zhen-agent-runs.sh).
func TestWellMoveCard_LeavesOthersChanges(t *testing.T) {
	runs, board, kanban := splitPools(t)
	s, err := NewSQLStore(board, runs)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, tc := range moveCases {
		t.Run(tc.name, func(t *testing.T) {
			theirs := Card{ID: "move-" + string(rune('a'+i)), Title: "t", Owner: Owner, Status: "in-progress", Type: "task", Progress: 10}
			was := theirs
			tc.meanwhile(&theirs)
			if _, err := kanban.ExecContext(ctx, `INSERT INTO kanban_tasks (id, title, owner, status, type, progress, deleted_at, archived_at)
				VALUES ($1, 't', $2, $3, 'task', $4, CASE WHEN $5 THEN now() END, CASE WHEN $6 THEN now() END)`,
				theirs.ID, theirs.Owner, theirs.Status, theirs.Progress, theirs.Deleted, theirs.Archived); err != nil {
				t.Fatal(err)
			}
			merr := s.MoveCard(ctx, was, "review", 90, &CommitEntry{Hash: "h"})
			now := Card{ID: theirs.ID}
			var commits int
			if err := kanban.QueryRowContext(ctx, `SELECT title, owner, status, type, progress, deleted_at IS NOT NULL, archived_at IS NOT NULL,
				jsonb_array_length(commits) FROM kanban_tasks WHERE id = $1`, theirs.ID).
				Scan(&now.Title, &now.Owner, &now.Status, &now.Type, &now.Progress, &now.Deleted, &now.Archived, &commits); err != nil {
				t.Fatal(err)
			}
			checkMove(t, tc, theirs, now, commits, merr)
		})
	}
	// Without an entry the commits stay as they are.
	if _, err := kanban.ExecContext(ctx, `INSERT INTO kanban_tasks (id, title, owner, status, commits) VALUES ('move-z', 't', $1, 'in-progress', '[{"hash":"x"}]')`, Owner); err != nil {
		t.Fatal(err)
	}
	if err := s.MoveCard(ctx, Card{ID: "move-z", Owner: Owner}, "todo", KeepProgress, nil); err != nil {
		t.Fatal(err)
	}
	var commits string
	if err := kanban.QueryRowContext(ctx, `SELECT commits->0->>'hash' FROM kanban_tasks WHERE id = 'move-z'`).Scan(&commits); err != nil || commits != "x" {
		t.Errorf("commits after a move without an entry: %q %v", commits, err)
	}
}

// reviewCases against the same Well, the person's command as app_zhen.
func TestWellReviewCard_LeavesOthersChanges(t *testing.T) {
	runs, board, kanban := splitPools(t)
	s, err := NewSQLStore(board, runs)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, tc := range reviewCases {
		t.Run(tc.name, func(t *testing.T) {
			theirs := Card{ID: "decide-" + string(rune('a'+i)), Title: "t", Owner: Owner, Status: "review", Type: "task", Progress: 90}
			tc.meanwhile(&theirs)
			if _, err := kanban.ExecContext(ctx, `INSERT INTO kanban_tasks (id, title, owner, status, type, progress, deleted_at, archived_at)
				VALUES ($1, 't', $2, $3, 'task', $4, CASE WHEN $5 THEN now() END, CASE WHEN $6 THEN now() END)`,
				theirs.ID, theirs.Owner, theirs.Status, theirs.Progress, theirs.Deleted, theirs.Archived); err != nil {
				t.Fatal(err)
			}
			rerr := s.ReviewCard(ctx, theirs.ID, "done", 100)
			now := Card{ID: theirs.ID}
			if err := kanban.QueryRowContext(ctx, `SELECT title, owner, status, type, progress, deleted_at IS NOT NULL, archived_at IS NOT NULL
				FROM kanban_tasks WHERE id = $1`, theirs.ID).
				Scan(&now.Title, &now.Owner, &now.Status, &now.Type, &now.Progress, &now.Deleted, &now.Archived); err != nil {
				t.Fatal(err)
			}
			checkReview(t, tc, theirs, now, rerr)
		})
	}
}

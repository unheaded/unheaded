// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"unheaded/pkg/champion"
	"unheaded/pkg/database"
)

// pgKanbanStore adapts a *pkg/database.KanbanStore to the
// pkg/champion.KanbanStore interface. Two concerns:
//
//  1. The two packages each declare their own KanbanTask struct. Field
//     shapes are compatible, so we translate at the boundary instead of
//     refactoring either package's public types (which has churn cost
//     across kanban-app + dashboard-backend + tooling).
//
//  2. pkg/database.KanbanStore writes a card only as its writer saw it
//     (updated_at). pkg/champion's callers name fields and no version, so
//     the adapter remembers the version this daemon last showed or wrote
//     (kanban_list, kanban_create, kanban_update). A caller may name one in
//     updates.updated_at. A card this daemon never saw is read first.
//
// A refused update writes nothing; its error says what the card is now, and
// a second try then counts as made on that.
//
// This is the missing wire that closes hop 4 of the trust chain
// user → zhen-agentd → The Well → kanban-app → Champion. Without it,
// kanban_create / kanban_update tool calls passed through Champion's
// gate but failed at dispatch with "no kanban store configured".
type pgKanbanStore struct {
	inner *database.KanbanStore

	mu   sync.Mutex
	seen map[string]time.Time // card id -> updated_at as this daemon last saw it
}

// maxSeen bounds seen: past it the map starts again, and a card not in it is
// read before it is written.
const maxSeen = 4096

func (p *pgKanbanStore) saw(id string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.seen == nil || len(p.seen) >= maxSeen {
		p.seen = map[string]time.Time{}
	}
	p.seen[id] = at
}

func (p *pgKanbanStore) lastSeen(id string) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.seen[id]
	return at, ok
}

// newPGKanbanStore wraps an existing *sql.DB after checking The Well has
// the kanban_tasks shape (db/migrations defines it; no startup DDL).
func newPGKanbanStore(ctx context.Context, db *sql.DB) (*pgKanbanStore, error) {
	inner := database.NewKanbanStore(db)
	if err := inner.CheckSchema(ctx); err != nil {
		return nil, fmt.Errorf("check kanban_tasks schema: %w", err)
	}
	return &pgKanbanStore{inner: inner}, nil
}

func (p *pgKanbanStore) CreateTask(ctx context.Context, task *champion.KanbanTask) error {
	got, err := p.inner.CreateTask(ctx, toDBTask(task))
	if err != nil {
		return err
	}
	p.saw(got.ID, got.UpdatedAt)
	return nil
}

// changeOf is the fields a caller named. Numbers arrive as int (Go callers)
// or float64 (JSON callers).
func changeOf(updates map[string]any) database.CardChange {
	str := func(k string) *string {
		if v, ok := updates[k].(string); ok {
			return &v
		}
		return nil
	}
	c := database.CardChange{Title: str("title"), Description: str("description"), Status: str("status"), Type: str("type"), Owner: str("owner")}
	switch v := updates["progress"].(type) {
	case int:
		c.Progress = &v
	case float64:
		n := int(v)
		c.Progress = &n
	}
	return c
}

func (p *pgKanbanStore) UpdateTask(ctx context.Context, id string, updates map[string]any) error {
	c := changeOf(updates)
	if c.Empty() {
		return fmt.Errorf("task %q: no field to change (title, description, status, type, owner, progress)", id)
	}
	card, err := p.inner.GetTask(ctx, id) // by id or GUID
	if err != nil {
		return fmt.Errorf("fetch task %q: %w", id, err)
	}
	seen := card.UpdatedAt
	if at, ok := p.lastSeen(card.ID); ok {
		seen = at
	}
	if v, ok := updates["updated_at"]; ok {
		text, _ := v.(string)
		if seen, err = time.Parse(time.RFC3339Nano, text); err != nil {
			return fmt.Errorf("task %q: updated_at %v is not an RFC 3339 time", id, v)
		}
	}
	got, err := p.inner.ChangeTask(ctx, card.ID, seen, c)
	var moved *database.CardConflict
	if errors.As(err, &moved) {
		now := moved.Now
		p.saw(now.ID, now.UpdatedAt)
		return fmt.Errorf("%w; nothing was written. It is now: title %q, status %s, owner %q, progress %d", err, now.Title, now.Status, now.Owner, now.Progress)
	}
	if err != nil {
		return fmt.Errorf("update task %q: %w", id, err)
	}
	p.saw(got.ID, got.UpdatedAt)
	return nil
}

func (p *pgKanbanStore) GetTask(ctx context.Context, id string) (*champion.KanbanTask, error) {
	dbTask, err := p.inner.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if dbTask == nil {
		return nil, nil
	}
	return toChampionTask(dbTask), nil
}

func (p *pgKanbanStore) ListTasks(ctx context.Context) ([]champion.KanbanTask, error) {
	dbTasks, err := p.inner.GetAllTasks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]champion.KanbanTask, 0, len(dbTasks))
	for i := range dbTasks {
		p.saw(dbTasks[i].ID, dbTasks[i].UpdatedAt)
		out = append(out, *toChampionTask(&dbTasks[i]))
	}
	return out, nil
}

// toDBTask converts a champion.KanbanTask to a database.KanbanTask.
// Champion's KanbanTask is the lighter type (fewer timestamp / metadata
// fields); the missing fields default to zero / sensible empty values.
func toDBTask(t *champion.KanbanTask) *database.KanbanTask {
	return &database.KanbanTask{
		ID:          t.ID,
		Title:       t.Title,
		Description: t.Description,
		Status:      t.Status,
		Type:        t.Type,
		Owner:       t.Owner,
		Progress:    t.Progress,
	}
}

// toChampionTask converts the other direction. Database-only fields
// (CreatedAt, UpdatedAt, GUID, etc.) are dropped — Champion's gate +
// audit layer doesn't need them.
func toChampionTask(t *database.KanbanTask) *champion.KanbanTask {
	return &champion.KanbanTask{
		ID:          t.ID,
		Title:       t.Title,
		Description: t.Description,
		Status:      t.Status,
		Type:        t.Type,
		Owner:       t.Owner,
		Progress:    t.Progress,
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"sync"
	"time"

	"unheaded/pkg/database"
)

// boardCopy is the process's copy of the cards on the board: what the pages
// read. The Well is the board; wellSync (wellsync.go) renews the copy, and no
// write is ever made from it. A manager without a store (tests) keeps its
// cards here, under the same rule for a write.
type boardCopy struct {
	mu    sync.RWMutex
	tasks map[string]*Task
	// gen counts this process's own changes to the copy: a read of the Well
	// that began before one of them must not undo it.
	gen uint64
	// loaded is set by the first whole read of the store; failed says the
	// last attempt at a first read failed, and nothing may be written.
	loaded, failed bool
}

func (c *boardCopy) put(t *Task) {
	if t == nil || t.ID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tasks == nil {
		c.tasks = map[string]*Task{}
	}
	own := *t // the caller keeps its own
	c.tasks[t.ID] = &own
	c.gen++
}

func (c *boardCopy) drop(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tasks, id)
	c.gen++
}

// get returns a copy of a card, or nil.
func (c *boardCopy) get(id string) *Task {
	c.mu.RLock()
	defer c.mu.RUnlock()
	t, ok := c.tasks[id]
	if !ok {
		return nil
	}
	own := *t
	return &own
}

func (c *boardCopy) all() []*Task {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		own := *t
		out = append(out, &own)
	}
	return out
}

func (c *boardCopy) generation() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.gen
}

func (c *boardCopy) isLoaded() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.loaded
}

func (c *boardCopy) loadFailed(failed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failed = failed
}

func (c *boardCopy) hasFailed() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.failed
}

// cardEvent is one change the open pages are told.
type cardEvent struct {
	kind string // task.created, task.updated, task.deleted
	task *Task
}

// replace makes the copy the cards read from the store since generation gen,
// and says what is new. ok is false, and nothing changes, when this process
// changed the copy meanwhile: the read may be older than that.
func (c *boardCopy) replace(cards []Task, gen uint64) (news []cardEvent, first, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return nil, false, false
	}
	next := make(map[string]*Task, len(cards))
	for i := range cards {
		t := cards[i]
		next[t.ID] = &t
		own := t
		switch old := c.tasks[t.ID]; {
		case old == nil:
			news = append(news, cardEvent{"task.created", &own})
		case !sameCard(old, &t):
			news = append(news, cardEvent{"task.updated", &own})
		}
	}
	for id, old := range c.tasks {
		if next[id] == nil {
			news = append(news, cardEvent{"task.deleted", old})
		}
	}
	first = !c.loaded
	c.tasks, c.loaded, c.failed = next, true, false
	return news, first, true
}

// showFound puts the card a refused write found on the board, or takes it
// off, and tells the pages.
func (c *boardCopy) showFound(err error, tell func(string, interface{})) {
	var moved *cardConflict
	if !errors.As(err, &moved) {
		return
	}
	now := moved.Now
	if moved.Reason() != "changed" {
		c.drop(now.ID)
		tell("task.deleted", &now)
		return
	}
	c.put(&now)
	tell("task.updated", &now)
}

func sameCard(a, b *Task) bool {
	x, y := *a, *b
	if !x.UpdatedAt.Equal(y.UpdatedAt) || !x.CreatedAt.Equal(y.CreatedAt) {
		return false
	}
	// Cards on the board are neither deleted nor archived.
	x.CreatedAt, x.UpdatedAt, x.DeletedAt, x.ArchivedAt = time.Time{}, time.Time{}, nil, nil
	y.CreatedAt, y.UpdatedAt, y.DeletedAt, y.ArchivedAt = time.Time{}, time.Time{}, nil, nil
	return x == y
}

var _ cardWriter = (*boardCopy)(nil)

// CreateTask, ChangeTask and DeleteTask are the store's rule on the copy
// alone, for a manager without a store.

func (c *boardCopy) CreateTask(t *Task) (*Task, error) {
	if c.get(t.ID) != nil {
		return nil, ErrStoreExists
	}
	c.put(t)
	return c.get(t.ID), nil
}

func (c *boardCopy) asSeen(id string, seen time.Time) (*Task, error) {
	t := c.get(id)
	if t == nil {
		return nil, ErrStoreNotFound
	}
	if !t.UpdatedAt.Equal(seen) {
		return nil, &cardConflict{Now: *t}
	}
	return t, nil
}

func (c *boardCopy) ChangeTask(id string, seen time.Time, ch database.CardChange) (*Task, error) {
	t, err := c.asSeen(id, seen)
	if err != nil {
		return nil, err
	}
	applyChange(t, ch)
	t.UpdatedAt = time.Now()
	c.put(t)
	return t, nil
}

func (c *boardCopy) DeleteTask(id string, seen time.Time) error {
	if _, err := c.asSeen(id, seen); err != nil {
		return err
	}
	c.drop(id)
	return nil
}

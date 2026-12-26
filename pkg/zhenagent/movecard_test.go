// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenagent

import (
	"context"
	"errors"
	"testing"
)

// The worker ends its hold on a card only while it is the card it claimed:
// whoever moved, took, deleted or archived it meanwhile keeps their change.
// movecard_wellint_test.go asks the same of the Well.
func TestMoveCard_LeavesOthersChanges(t *testing.T) {
	was := Card{ID: "c", Owner: Owner, Progress: 10}
	for _, tc := range moveCases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMemStore()
			m.AddCard(Card{ID: "c", Owner: Owner, Status: "in-progress", Progress: 10})
			tc.meanwhile(&m.Cards["c"].Card)
			theirs := m.Cards["c"].Card
			err := m.MoveCard(context.Background(), was, "review", 90, &CommitEntry{Hash: "h"})
			checkMove(t, tc, theirs, m.Cards["c"].Card, len(m.Cards["c"].Commits), err)
		})
	}
}

type moveCase struct {
	name      string
	meanwhile func(*Card)
	moves     bool
	progress  int // after a move
}

var moveCases = []moveCase{
	{"as claimed", func(*Card) {}, true, 90},
	{"progress set by a person", func(c *Card) { c.Progress = 40 }, true, 40},
	{"done already", func(c *Card) { c.Status = "done" }, false, 0},
	{"taken by a person", func(c *Card) { c.Owner = "stevie" }, false, 0},
	{"deleted", func(c *Card) { c.Deleted = true }, false, 0},
	{"archived", func(c *Card) { c.Archived = true }, false, 0},
}

func checkMove(t *testing.T, tc moveCase, theirs, now Card, commits int, err error) {
	t.Helper()
	if !tc.moves {
		if !errors.Is(err, ErrCardChanged) {
			t.Errorf("err = %v, want ErrCardChanged", err)
		}
		if now != theirs || commits != 0 {
			t.Errorf("card = %+v with %d commits, want it as left: %+v", now, commits, theirs)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if now.Status != "review" || now.Progress != tc.progress || commits != 1 {
		t.Errorf("status %s, progress %d, %d commits; want review, %d, 1", now.Status, now.Progress, commits, tc.progress)
	}
}

// reviewCases: a card in review, changed by meanwhile before the decision.
var reviewCases = []moveCase{
	{"as the worker left it", func(*Card) {}, true, 100},
	{"taken by a person, still in review", func(c *Card) { c.Owner = "stevie" }, true, 100},
	{"sent back and claimed again", func(c *Card) { c.Status = "in-progress" }, false, 0},
	{"back in todo", func(c *Card) { c.Status = "todo" }, false, 0},
	{"deleted", func(c *Card) { c.Deleted = true }, false, 0},
	{"archived", func(c *Card) { c.Archived = true }, false, 0},
}

func checkReview(t *testing.T, tc moveCase, theirs, now Card, err error) {
	t.Helper()
	want, wantErr := theirs, ErrCardChanged
	if tc.moves {
		want.Status, want.Progress, wantErr = "done", tc.progress, nil
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("err = %v, want %v", err, wantErr)
	}
	if now != want {
		t.Errorf("card = %+v, want %+v", now, want)
	}
}

func TestReviewCard_LeavesOthersChanges(t *testing.T) {
	for _, tc := range reviewCases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMemStore()
			m.AddCard(Card{ID: "c", Owner: Owner, Status: "review", Progress: 90})
			tc.meanwhile(&m.Cards["c"].Card)
			theirs := m.Cards["c"].Card
			err := m.ReviewCard(context.Background(), "c", "done", 100)
			checkReview(t, tc, theirs, m.Cards["c"].Card, err)
		})
	}
}

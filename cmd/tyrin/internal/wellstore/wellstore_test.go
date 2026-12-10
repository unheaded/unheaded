// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wellstore

// Tests here need no database. The tests against a real PostgreSQL are in
// wellstore_well_test.go (build tag well, TYRIN_TEST_DSN).

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/verdict"
)

func catalog(t *testing.T) *verdict.Catalog {
	t.Helper()
	c, err := verdict.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestOpenSeededInputChecks(t *testing.T) {
	cat := catalog(t)
	ctx := context.Background()
	if _, err := OpenSeeded(ctx, nil, cat, nil); err == nil {
		t.Fatal("nil db accepted")
	}
	// db stays nil below: any I/O would panic, so these must fail on input.
	id := cat.Items[0].ID
	at := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	bad := [][]verdict.Event{
		{{ID: "nope", V: verdict.VerdictKeep, By: "m", At: at}},
		{{ID: id, V: "maybe", By: "m", At: at}},
		{{ID: id, V: verdict.VerdictKeep, By: "", At: at}},
		{{ID: id, V: verdict.VerdictKeep, By: "m"}},
		{{ID: id, V: verdict.VerdictKeep, By: "m", At: at, Note: strings.Repeat("x", verdict.MaxNoteRunes+1)}},
	}
	for i, seed := range bad {
		if _, err := checkInputs(cat, seed); err == nil {
			t.Errorf("case %d: bad seed accepted", i)
		}
	}
	if r, err := checkInputs(cat, []verdict.Event{{ID: id, V: verdict.VerdictKeep, By: "m", At: at}}); err != nil || r != cat.Rubric {
		t.Errorf("good input: %q %v", r, err)
	}
	c2 := *cat
	c2.Rubric = "15/11/2026"
	if _, err := checkInputs(&c2, nil); err == nil || !strings.Contains(err.Error(), "rubric") {
		t.Errorf("bad rubric: %v", err)
	}
}

func TestRecordValidatesBeforeIO(t *testing.T) {
	cat := catalog(t)
	s := &Store{cat: cat} // nil db: I/O would panic
	at := time.Now()
	_, _, err := s.Record(verdict.Event{ID: "nope", V: verdict.VerdictKeep, By: "m", At: at})
	if !errors.Is(err, verdict.ErrUnknownID) {
		t.Fatalf("unknown id: %v", err)
	}
	_, _, err = s.Record(verdict.Event{ID: cat.Items[0].ID, V: "maybe", By: "m", At: at})
	if !errors.Is(err, verdict.ErrBadInput) {
		t.Fatalf("bad verdict: %v", err)
	}
	_ = s.Close()
	_, _, err = s.Record(verdict.Event{ID: cat.Items[0].ID, V: verdict.VerdictKeep, By: "m", At: at})
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
	if _, _, err := s.SnapshotContext(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed snapshot: %v", err)
	}
	if m, seq := s.Snapshot(); len(m) != 0 || seq != 0 {
		t.Fatalf("closed snapshot fallback: %v %d", m, seq)
	}
}

func TestFoldAndApply(t *testing.T) {
	t0 := time.Date(2026, 11, 15, 17, 0, 0, 0, time.UTC)
	ev := []verdict.Event{
		{ID: "a", V: verdict.VerdictCut, By: "m", At: t0},
		{ID: "b", V: verdict.VerdictKeep, By: "m", At: t0.Add(time.Second)},
		{ID: "a", V: verdict.VerdictKeep, Note: "n", By: "m", At: t0.Add(-time.Hour)}, // older time, later insert: still wins
	}
	state := map[string]*verdict.State{}
	for _, e := range ev {
		apply(state, e)
	}
	snap := cloneAll(state)
	a := snap["a"]
	if a.V != verdict.VerdictKeep || a.Note != "n" || len(a.History) != 2 {
		t.Fatalf("a = %+v", a)
	}
	f := fold([]verdict.Event{ev[0], ev[2]})
	if f.V != a.V || f.Note != a.Note || !f.At.Equal(a.At) || len(f.History) != 2 {
		t.Fatalf("fold %+v != apply %+v", f, a)
	}
	// Clones must not share history backing arrays.
	snap["a"].History[0].Note = "changed"
	if state["a"].History[0].Note != "" {
		t.Fatal("cloneAll shares history")
	}
	if got := fold(nil); got.V != "" || got.History != nil {
		t.Fatalf("fold(nil) = %+v", got)
	}
}

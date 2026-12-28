// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenagent

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"
)

// pageWell answers Candidates' two statements from memory: the board's cards
// in order after the place the arguments name, and the runs of the cards
// asked for.
type pageWell struct {
	cards []boardCard
	spent map[string]bool
	reads int // board statements
}

type boardCard struct {
	id      string
	created time.Time
}

func (w *pageWell) Connect(context.Context) (driver.Conn, error) { return pageConn{w}, nil }
func (w *pageWell) Driver() driver.Driver                        { return nil }

type pageConn struct{ w *pageWell }

func (pageConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not prepared") }
func (pageConn) Close() error                        { return nil }
func (pageConn) Begin() (driver.Tx, error)           { return nil, errors.New("no transactions") }

func (c pageConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	board, runs := strings.Contains(q, "kanban_tasks"), strings.Contains(q, "zhen_agent_runs")
	switch {
	case board == runs:
		return nil, fmt.Errorf("a statement over both databases, or neither: %s", q)
	case runs:
		var out [][]driver.Value
		for _, id := range strings.Split(strings.Trim(args[0].Value.(string), "{}"), ",") {
			if id = strings.Trim(id, `"`); c.w.spent[id] {
				out = append(out, []driver.Value{id, false, int64(MaxAttempts)})
			}
		}
		return &pageRows{cols: 3, rows: out}, nil
	}
	c.w.reads++
	after, id, n := args[2].Value.(time.Time), args[3].Value.(string), int(args[4].Value.(int64))
	var out [][]driver.Value
	for _, k := range c.w.cards {
		if (k.created.After(after) || k.created.Equal(after) && k.id > id) && len(out) < n {
			out = append(out, []driver.Value{k.id, "t", "d", "todo", "task", Owner, int64(0), "sha", k.created})
		}
	}
	return &pageRows{cols: 9, rows: out}, nil
}

type pageRows struct {
	cols int
	rows [][]driver.Value
}

func (r *pageRows) Columns() []string { return make([]string, r.cols) }
func (r *pageRows) Close() error      { return nil }
func (r *pageRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

// newPageWell has n cards, three to a moment, of which the first spent are
// used up.
func newPageWell(n, spent int) *pageWell {
	w := &pageWell{spent: map[string]bool{}}
	for i := range n {
		w.cards = append(w.cards, boardCard{fmt.Sprintf("card-%05d", i), time.Unix(int64(1_700_000_000+i/3), 0).UTC()})
	}
	sort.Slice(w.cards, func(i, j int) bool { return w.cards[i].id < w.cards[j].id })
	for i := range spent {
		w.spent[w.cards[i].id] = true
	}
	return w
}

func (w *pageWell) store(t *testing.T) SQLStore {
	t.Helper()
	db := sql.OpenDB(w)
	t.Cleanup(func() { _ = db.Close() })
	return SQLStore{Board: db, Runs: db}
}

func TestCandidates_LooksPastTheSpentOnes(t *testing.T) {
	w := newPageWell(1005, 1000)
	s := w.store(t)
	s.ScanFull = func(n int) { t.Errorf("the bound was reported after %d", n) }
	got, err := s.Candidates(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got[0].ID != "card-01000" || got[4].ID != "card-01004" {
		t.Fatalf("candidates %+v", got)
	}
}

func TestCandidates_StopsWhenItHasEnough(t *testing.T) {
	w := newPageWell(1000, 10)
	s := w.store(t)
	got, err := s.Candidates(context.Background(), 20)
	if err != nil || len(got) != 20 || got[0].ID != "card-00010" || w.reads != 1 {
		t.Fatalf("%d candidates, %d board reads, %v", len(got), w.reads, err)
	}
}

func TestCandidates_TheBoundIsReported(t *testing.T) {
	for name, c := range map[string]struct{ cards, bound, want, told int }{
		"cards left": {1000, 450, 0, 450},
		"just all":   {450, 450, 0, 0},
		"the last":   {451, 451, 1, 0}, // one card is not spent
	} {
		t.Run(name, func(t *testing.T) {
			w := newPageWell(c.cards, min(c.cards, 450))
			s := w.store(t)
			told := 0
			s.ScanCards, s.ScanFull = c.bound, func(n int) { told = n }
			got, err := s.Candidates(context.Background(), 20)
			if err != nil || len(got) != c.want || told != c.told {
				t.Errorf("%d candidates, told %d, %v", len(got), told, err)
			}
			if w.reads != 3 {
				t.Errorf("%d board reads", w.reads)
			}
		})
	}
}

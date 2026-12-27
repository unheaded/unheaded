// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/compliance/crosswalk"
	"unheaded/pkg/compliance/remediation"
)

// fakeWell answers every query with held and counts what is written. The
// journal rules are Go's, so they are held here without a database; the
// SQL itself is the integration tests'.
type fakeWell struct {
	held                          [][]driver.Value
	inserts, commits, rolledBacks int
	failInsert                    int // this insert fails (1 is the first)
}

func (w *fakeWell) Connect(context.Context) (driver.Conn, error) { return w, nil }
func (w *fakeWell) Driver() driver.Driver                        { return nil }
func (w *fakeWell) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("not used") }
func (w *fakeWell) Close() error                                 { return nil }
func (w *fakeWell) Begin() (driver.Tx, error)                    { return w, nil }
func (w *fakeWell) Commit() error                                { w.commits++; return nil }
func (w *fakeWell) Rollback() error                              { w.rolledBacks++; return nil }

func (w *fakeWell) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.HasPrefix(q, "INSERT") {
		if w.inserts++; w.inserts == w.failInsert {
			return nil, errors.New("refused by the table")
		}
	}
	return driver.RowsAffected(1), nil
}

func (w *fakeWell) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &fakeRows{rows: w.held}, nil
}

type fakeRows struct{ rows [][]driver.Value }

func (*fakeRows) Columns() []string { return []string{"host_seq", "hash"} }
func (*fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func openFake(t *testing.T, w *fakeWell) *OpsStore {
	t.Helper()
	db := sql.OpenDB(w)
	t.Cleanup(func() { _ = db.Close() })
	return NewOpsStore(db)
}

// journalOf seals n entries of host; operator tells one history from another.
func journalOf(t *testing.T, host, operator string, n int) []remediation.JournalEntry {
	t.Helper()
	var out []remediation.JournalEntry
	prev := remediation.GenesisHash
	for i := range n {
		e := remediation.JournalEntry{Host: host, Seq: int64(i + 1), FixID: "kmod-cis", FixSHA256: strings.Repeat("a", 64),
			Action: "apply", Outcome: "success", Operator: operator, At: time.Date(2026, 10, 1, 4, i, 0, 0, time.UTC)}
		if err := e.Seal(prev); err != nil {
			t.Fatal(err)
		}
		prev = e.Hash
		out = append(out, e)
	}
	return out
}

// What The Well holds of a host's journal is never given up: a shorter, an
// empty or another history is refused and nothing is written.
func TestIngestJournalAgainstWhatIsHeld(t *testing.T) {
	five := journalOf(t, "east", "a", 5)
	other := journalOf(t, "east", "b", 5) // chains from genesis too
	edited := append([]remediation.JournalEntry(nil), five...)
	edited[1].Operator = "x"
	late := five[1]
	if err := late.Seal(remediation.GenesisHash); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		held    int // the first entries of five
		entries []remediation.JournalEntry
		added   int
		bad     bool
	}{
		"first ingest":   {0, five, 5, false},
		"two new":        {3, five, 2, false},
		"nothing new":    {5, five, 0, false},
		"none, none yet": {0, nil, 0, false},
		"emptied":        {3, nil, 0, true},
		"cut short":      {4, five[:3], 0, true},
		"rewritten":      {2, other, 0, true},
		"edited":         {0, edited, 0, true},
		"start missing":  {0, five[1:], 0, true},
		"starts at 2":    {0, []remediation.JournalEntry{late}, 0, true},
		"another host's": {0, journalOf(t, "west", "a", 2), 0, true},
	} {
		w := &fakeWell{}
		for _, e := range five[:c.held] {
			w.held = append(w.held, []driver.Value{e.Seq, e.Hash})
		}
		n, err := openFake(t, w).IngestJournal(context.Background(), "east", c.entries)
		if errors.Is(err, remediation.ErrChainBroken) != c.bad || (err != nil) != c.bad || n != c.added || w.inserts != c.added {
			t.Errorf("%s: %d added, %d inserts, err %v; want %d, refused %v", name, n, w.inserts, err, c.added, c.bad)
		}
		if c.bad && w.commits != 0 || !c.bad && w.commits != 1 {
			t.Errorf("%s: %d commits", name, w.commits)
		}
	}
	w := &fakeWell{failInsert: 2}
	if _, err := openFake(t, w).IngestJournal(context.Background(), "east", five); err == nil || w.commits != 0 || w.rolledBacks != 1 {
		t.Errorf("an insert that failed: err %v, %d commits, %d rollbacks", err, w.commits, w.rolledBacks)
	}
}

// One record the table would refuse stores none of the batch.
func TestAppendEvidenceIsAllOrNothing(t *testing.T) {
	good := crosswalk.Record{Source: crosswalk.Source{Kind: crosswalk.KindHostProbe, Ref: "west:auditd-running"}, Verdict: crosswalk.VerdictPass,
		ObservedAt: time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC)}
	unknown, long, undated := good, good, good
	unknown.Verdict = "maybe"
	long.Detail = strings.Repeat("x", maxDetail+1)
	undated.ObservedAt = time.Time{}
	w := &fakeWell{}
	if err := openFake(t, w).AppendEvidence(context.Background(), []crosswalk.Record{good, good}); err != nil || w.inserts != 2 || w.commits != 1 {
		t.Fatalf("good batch: %v, %d inserts, %d commits", err, w.inserts, w.commits)
	}
	for name, bad := range map[string]crosswalk.Record{"unknown verdict": unknown, "long detail": long, "no time": undated} {
		w := &fakeWell{}
		if err := openFake(t, w).AppendEvidence(context.Background(), []crosswalk.Record{good, bad}); !errors.Is(err, ErrInvalidChange) || w.commits != 0 || w.rolledBacks != 1 {
			t.Errorf("%s: %v, %d commits, %d rollbacks", name, err, w.commits, w.rolledBacks)
		}
	}
	w = &fakeWell{failInsert: 2}
	if err := openFake(t, w).AppendEvidence(context.Background(), []crosswalk.Record{good, good}); err == nil || w.commits != 0 {
		t.Errorf("an insert that failed: %v, %d commits", err, w.commits)
	}
}

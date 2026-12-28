// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wellstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/verdict"
)

var errGone = errors.New("connection reset by peer")

// fakeWell answers the store's statements for a log of one verdict. down: no
// answer at all. loseCommit: the connection breaks at the commit.
type fakeWell struct {
	id               string
	down, loseCommit bool
}

func (f *fakeWell) Connect(context.Context) (driver.Conn, error) { return fakeConn{f}, nil }
func (f *fakeWell) Driver() driver.Driver                        { return nil }

type fakeConn struct{ f *fakeWell }

func (c fakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (c fakeConn) Close() error                        { return nil }
func (c fakeConn) Begin() (driver.Tx, error)           { return c, nil }
func (c fakeConn) Rollback() error                     { return nil }
func (c fakeConn) Commit() error {
	if c.f.loseCommit {
		return errGone
	}
	return nil
}

func (c fakeConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}

func (c fakeConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if c.f.down {
		return nil, errGone
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	switch {
	case strings.Contains(q, "max(id)"):
		return &fakeRows{row: []driver.Value{int64(7)}}, nil
	case strings.Contains(q, "SELECT id, component_id"):
		return &fakeRows{row: []driver.Value{int64(7), c.f.id, "keep", "", "m", at}}, nil
	case strings.Contains(q, "SELECT 1 FROM tyrin.component"):
		return &fakeRows{row: []driver.Value{int64(1)}}, nil
	case strings.Contains(q, "SELECT verdict, note"):
		return &fakeRows{row: []driver.Value{"keep", "", "m", at}}, nil
	case strings.Contains(q, "INSERT INTO tyrin.verdict"):
		return &fakeRows{row: []driver.Value{at}}, nil
	}
	return nil, errors.New("a statement the fake does not know: " + q)
}

type fakeRows struct {
	row  []driver.Value
	done bool
}

func (r *fakeRows) Columns() []string { return make([]string, len(r.row)) }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(out []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	copy(out, r.row)
	return nil
}

func fakeStore(t *testing.T) (*Store, *fakeWell) {
	t.Helper()
	cat := catalog(t)
	f := &fakeWell{id: cat.Items[0].ID}
	db := sql.OpenDB(f)
	t.Cleanup(func() { _ = db.Close() })
	return &Store{db: db, cat: cat}, f
}

// While the Well is down the last verdicts are shown, with the time the Well
// last confirmed them: at the full read, and at each look that found nothing
// new.
func TestVerdictsOfAWellThatIsDownCarryTheirTime(t *testing.T) {
	s, f := fakeStore(t)
	for _, look := range []string{"the full read", "nothing new"} {
		before := time.Now()
		if m, seq, readAt := s.SnapshotAged(); len(m) != 1 || seq != 7 || !readAt.IsZero() {
			t.Fatalf("%s: %d verdicts, seq %d, read at %s: want them as of now", look, len(m), seq, readAt)
		}
		after := time.Now()
		f.down = true
		m, seq, readAt := s.SnapshotAged()
		if m[f.id].V != verdict.VerdictKeep || seq != 7 {
			t.Errorf("%s: the last verdicts are gone: %v, seq %d", look, m, seq)
		}
		if readAt.Before(before) || readAt.After(after) {
			t.Errorf("%s: read at %s, want between %s and %s", look, readAt, before, after)
		}
		f.down = false
	}
}

// A commit whose answer is lost may have been kept.
func TestALostCommitIsAnUnknownEnd(t *testing.T) {
	s, f := fakeStore(t)
	e := verdict.Event{ID: f.id, V: verdict.VerdictCut, By: "m", At: time.Now()}
	f.loseCommit = true
	if _, _, err := s.Record(e); !errors.Is(err, verdict.ErrUnsure) || !errors.Is(err, errGone) {
		t.Errorf("a lost commit: %v", err)
	}
	f.loseCommit, f.down = false, true
	if _, _, err := s.Record(e); err == nil || errors.Is(err, verdict.ErrUnsure) {
		t.Errorf("a Well that is down before the insert keeps nothing, and that is known: %v", err)
	}
	f.down = false
	if _, changed, err := s.Record(e); err != nil || !changed {
		t.Errorf("changed=%v %v", changed, err)
	}
}

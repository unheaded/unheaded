// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/rs/zerolog"

	"unheaded/pkg/database"
)

// fakeDB is a database/sql driver that records every statement and hands back
// the queued answers in order. It opens no connection to anything.
type fakeDB struct {
	mu      sync.Mutex
	calls   []call
	answers []answer
	pings   int
	pingErr error
	hung    bool // every call waits for its context
}

type call struct {
	sql  string
	args []any
}

type answer struct {
	rows [][]driver.Value
	err  error
}

// queue adds one answer: its rows.
func (f *fakeDB) queue(rows ...[]driver.Value) *fakeDB {
	f.answers = append(f.answers, answer{rows: rows})
	return f
}

func (f *fakeDB) fails(err error) *fakeDB {
	f.answers = append(f.answers, answer{err: err})
	return f
}

func (f *fakeDB) asked() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

func (f *fakeDB) setPing(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pingErr = err
}

func (f *fakeDB) pinged() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pings
}

func (f *fakeDB) hang() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hung = true
}

// wait returns at once, or when a hung server's caller gives up. A caller
// with no deadline waits 20 s, longer than any test allows.
func (f *fakeDB) wait(ctx context.Context) error {
	f.mu.Lock()
	hung := f.hung
	f.mu.Unlock()
	if !hung {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(20 * time.Second):
		return nil
	}
}

func (f *fakeDB) take(sql string, args []driver.NamedValue) (answer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := call{sql: sql}
	for _, a := range args {
		c.args = append(c.args, a.Value)
	}
	f.calls = append(f.calls, c)
	if len(f.answers) == 0 {
		return answer{}, nil
	}
	a := f.answers[0]
	f.answers = f.answers[1:]
	return a, a.err
}

func (f *fakeDB) Connect(context.Context) (driver.Conn, error) { return fakeConn{f}, nil }
func (f *fakeDB) Driver() driver.Driver                        { return nil }

type fakeConn struct{ f *fakeDB }

func (c fakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not prepared") }
func (c fakeConn) Close() error                        { return nil }
func (c fakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("no transaction") }
func (c fakeConn) Ping(ctx context.Context) error {
	if err := c.f.wait(ctx); err != nil {
		return err
	}
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.pings++
	return c.f.pingErr
}

func (c fakeConn) QueryContext(ctx context.Context, sql string, args []driver.NamedValue) (driver.Rows, error) {
	a, err := c.f.take(sql, args)
	if err == nil {
		err = c.f.wait(ctx)
	}
	if err != nil {
		return nil, err
	}
	r := &fakeRows{rows: a.rows}
	if len(a.rows) > 0 {
		r.columns = make([]string, len(a.rows[0]))
	}
	return r, nil
}

func (c fakeConn) ExecContext(ctx context.Context, sql string, args []driver.NamedValue) (driver.Result, error) {
	_, err := c.f.take(sql, args)
	if err == nil {
		err = c.f.wait(ctx)
	}
	return driver.RowsAffected(1), err
}

type fakeRows struct {
	rows    [][]driver.Value
	columns []string
}

func (r *fakeRows) Columns() []string { return r.columns }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

// bench is a Store on two fakes.
type bench struct {
	*Store
	zhen, board *fakeDB
	dialled     []database.Config
	dialErr     error
	clock       time.Time
	log         *bytes.Buffer
}

func testConfig() Config {
	return Config{Host: "well.test", Port: 6432, User: "app_zhen", Password: "canary-7731", Name: "unheaded_zhen",
		BoardName: "unheaded_app", SSLMode: "require", Timeout: 2 * time.Second, MaxSaved: testSaved}
}

// newBench opens a Store whose dial never leaves the process.
func newBench(t *testing.T, cfg Config) *bench {
	t.Helper()
	b := &bench{zhen: &fakeDB{}, board: &fakeDB{}, log: &bytes.Buffer{}, clock: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)}
	st, err := Open(cfg, zerolog.New(b.log))
	if err != nil {
		t.Fatal(err)
	}
	b.Store = st
	for _, p := range []*pool{st.zhen, st.board} {
		p.now = func() time.Time { return b.clock }
		p.dial = func(_ context.Context, c database.Config) (*sql.DB, error) {
			b.dialled = append(b.dialled, c)
			if b.dialErr != nil {
				return nil, b.dialErr
			}
			if c.DBName == cfg.BoardName {
				return sql.OpenDB(b.board), nil
			}
			return sql.OpenDB(b.zhen), nil
		}
	}
	t.Cleanup(func() { _ = st.Close() })
	return b
}

// up is newBench with both databases connected and the start's own statements
// forgotten.
func up(t *testing.T) *bench {
	t.Helper()
	b := newBench(t, testConfig())
	if !b.Connected() || b.Store.board.ready() == nil {
		t.Fatal("the fake Well is not connected")
	}
	b.zhen.calls, b.board.calls = nil, nil
	return b
}

func noWell(t *testing.T) *bench {
	t.Helper()
	cfg := testConfig()
	cfg.Password = ""
	return newBench(t, cfg)
}

// refusal is what a server says when it will not run a statement. The message
// carries a value, as PostgreSQL's do.
func refusal(code string) error {
	return &pq.Error{Severity: "ERROR", Code: pq.ErrorCode(code), Message: `bad value "canary-9914"`, Table: "zhen_conversations"}
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

var when = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

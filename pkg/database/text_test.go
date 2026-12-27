// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// strictDB is a server that refuses what PostgreSQL refuses in a text or
// jsonb value and an INTEGER column.
type strictDB struct{ refused []string }

func (d *strictDB) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d *strictDB) Driver() driver.Driver                        { return nil }
func (d *strictDB) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("not used") }
func (d *strictDB) Close() error                                 { return nil }
func (d *strictDB) Begin() (driver.Tx, error)                    { return d, nil }
func (d *strictDB) Commit() error                                { return nil }
func (d *strictDB) Rollback() error                              { return nil }

func (d *strictDB) check(args []driver.NamedValue) error {
	for _, a := range args {
		switch v := a.Value.(type) {
		case string:
			if !utf8.ValidString(v) || strings.ContainsAny(v, "\x00") || strings.Contains(v, `\u0000`) {
				d.refused = append(d.refused, v)
				return errors.New("invalid byte sequence for encoding \"UTF8\"")
			}
		case int64:
			if v > math.MaxInt32 || v < 0 {
				return errors.New("integer out of range")
			}
		}
	}
	return nil
}

func (d *strictDB) ExecContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), d.check(args)
}

func (d *strictDB) QueryContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	return noRows{}, d.check(args)
}

type noRows struct{}

func (noRows) Columns() []string         { return []string{"c"} }
func (noRows) Close() error              { return nil }
func (noRows) Next([]driver.Value) error { return io.EOF }

// A note is cut, or cleaned, to what the server takes: the change it goes
// with must not be lost for it.
func TestANoteNeverCostsTheWrite(t *testing.T) {
	d := &strictDB{}
	db := sql.OpenDB(d)
	defer db.Close()
	ctx := context.Background()
	slo := validSLO("one")
	for name, text := range map[string]string{
		"a character across the cut": strings.Repeat("x", 511) + "→ rest",
		"bytes that are not UTF-8":   "tail of a \xe2\x86 log",
		"a NUL":                      "a\x00b",
	} {
		if err := NewDeployStore(db).Transition(ctx, "d", "a", "b", text, json.RawMessage(`{}`)); err != nil {
			t.Errorf("deploy, %s: %v", name, err)
		}
		if err := NewChaosStore(db).MarkReverted(ctx, "e", text); err != nil {
			t.Errorf("chaos, %s: %v", name, err)
		}
		if _, err := NewSLOStore(db).Sync(ctx, []SLODefinition{slo}, text); err != nil {
			t.Errorf("slo, %s: %v", name, err)
		}
		p, err := json.Marshal(HealthReport{Service: "s", Reporter: name, Error: text, Latency: math.MaxInt64, Timestamp: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if err := NewWotanBridge(db).HandleHealthReport(ctx, p); err != nil {
			t.Errorf("health, %s: %v", name, err)
		}
	}
}

func TestClipText(t *testing.T) {
	for _, c := range []struct {
		in    string
		limit int
		want  string
	}{
		{"short", 512, "short"}, {"abcdef", 3, "abc"}, {"ab→", 5, "ab→"}, {"ab→c", 5, "ab→"},
		{"ab→c", 4, "ab"}, {"→", 1, ""}, {"a\x00b\xff", 9, "ab\uFFFD"},
	} {
		if got := clipText(c.in, c.limit); got != c.want {
			t.Errorf("clipText(%q, %d) = %q, want %q", c.in, c.limit, got, c.want)
		}
	}
}

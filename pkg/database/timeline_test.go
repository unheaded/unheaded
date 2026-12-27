// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// scriptDB writes down each statement's first word and its first argument, and
// refuses the one named in fail.
type scriptDB struct {
	log      []string
	fail     string
	affected int64
	row      string // what a query finds, "" for no row
}

type oneRow struct{ v *string }

func (oneRow) Columns() []string { return []string{"c"} }
func (oneRow) Close() error      { return nil }
func (r oneRow) Next(to []driver.Value) error {
	if *r.v == "" {
		return io.EOF
	}
	to[0], *r.v = *r.v, ""
	return nil
}

var errScript = errors.New("the server refused")

func (d *scriptDB) say(step string) error {
	d.log = append(d.log, step)
	if d.fail != "" && strings.HasPrefix(step, d.fail) {
		return errScript
	}
	return nil
}

func (d *scriptDB) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d *scriptDB) Driver() driver.Driver                        { return nil }
func (d *scriptDB) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("not used") }
func (d *scriptDB) Close() error                                 { return nil }
func (d *scriptDB) Begin() (driver.Tx, error)                    { return d, d.say("BEGIN") }
func (d *scriptDB) Commit() error                                { return d.say("COMMIT") }
func (d *scriptDB) Rollback() error                              { return d.say("ROLLBACK") }

func (d *scriptDB) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	step := strings.Fields(q)[0]
	if len(args) > 0 {
		step += fmt.Sprintf(" %v", args[0].Value)
	}
	return driver.RowsAffected(d.affected), d.say(step)
}

func (d *scriptDB) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	found := d.row
	return oneRow{&found}, d.say(strings.Fields(q)[0])
}

// Every row is written and the others are deleted in one transaction; a
// refusal anywhere leaves the table as it was.
func TestReplaceMilestones_AllOrNothing(t *testing.T) {
	rows := []MilestoneRow{{Key: "a", Name: "A", Status: "pending"}, {Key: "b", Name: "B", Status: "pending"}}
	for fail, want := range map[string][]string{
		"":         {"BEGIN", "INSERT a", "INSERT b", `DELETE {"a","b"}`, "COMMIT"},
		"INSERT b": {"BEGIN", "INSERT a", "INSERT b", "ROLLBACK"},
		"DELETE":   {"BEGIN", "INSERT a", "INSERT b", `DELETE {"a","b"}`, "ROLLBACK"},
		"COMMIT":   {"BEGIN", "INSERT a", "INSERT b", `DELETE {"a","b"}`, "COMMIT"},
	} {
		d := &scriptDB{fail: fail, affected: 1}
		db := sql.OpenDB(d)
		err := NewTimelineStore(db).ReplaceMilestones(t.Context(), rows)
		_ = db.Close()
		if (err == nil) != (fail == "") || (err != nil && !errors.Is(err, errScript)) {
			t.Errorf("%q refused: %v", fail, err)
		}
		if !slices.Equal(d.log, want) {
			t.Errorf("%q refused:\n got %q\nwant %q", fail, d.log, want)
		}
	}
	d := &scriptDB{}
	if err := NewTimelineStore(sql.OpenDB(d)).ReplaceMilestones(t.Context(), make([]MilestoneRow, maxMilestones+1)); err == nil || len(d.log) != 0 {
		t.Errorf("over the limit: %v after %q", err, d.log)
	}
}

func TestUpdateMilestone_NoSuchRow(t *testing.T) {
	for affected, want := range map[int64]error{0: ErrMilestoneNotFound, 1: nil} {
		d := &scriptDB{affected: affected}
		if err := NewTimelineStore(sql.OpenDB(d)).UpdateMilestone(t.Context(), "a", 1, "pending"); !errors.Is(err, want) {
			t.Errorf("%d rows: %v, want %v", affected, err, want)
		}
	}
}

// A health report whose write failed is not taken for written: the next one
// with the same status tries again.
func TestHealthReport_AFailedWriteIsTriedAgain(t *testing.T) {
	d := &scriptDB{fail: "COMMIT", affected: 1}
	b := NewWotanBridge(sql.OpenDB(d))
	p, err := json.Marshal(HealthReport{Service: "s", Reporter: "r", Timestamp: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := b.HandleHealthReport(t.Context(), p); !errors.Is(err, errScript) {
			t.Fatalf("a refused commit: %v", err)
		}
	}
	d.fail, d.log = "", nil
	if err := b.HandleHealthReport(t.Context(), p); err != nil || !slices.Contains(d.log, "COMMIT") {
		t.Errorf("third try: %v, %q", err, d.log)
	}
	d.log = nil
	if err := b.HandleHealthReport(t.Context(), p); err != nil || len(d.log) != 0 {
		t.Errorf("the same again after it was written: %v, %q", err, d.log)
	}
}

// A transition is written when the status changed, and with the row; a report
// older than the row (no row changed) writes none.
func TestHealthReport_Transitions(t *testing.T) {
	for name, tc := range map[string]struct {
		was      string
		affected int64
		want     int // inserts
	}{
		"first report": {"", 1, 1},
		"no change":    {"healthy", 1, 1},
		"a change":     {"unhealthy", 1, 2},
		"an older one": {"unhealthy", 0, 1},
	} {
		d := &scriptDB{affected: tc.affected, row: tc.was}
		p, err := json.Marshal(HealthReport{Service: "s", Reporter: "r", Healthy: true, Timestamp: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if err := NewWotanBridge(sql.OpenDB(d)).HandleHealthReport(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		got := 0
		for _, s := range d.log {
			if strings.HasPrefix(s, "INSERT") {
				got++
			}
		}
		if got != tc.want || d.log[len(d.log)-1] != "COMMIT" {
			t.Errorf("%s: %q, want %d inserts and a commit", name, d.log, tc.want)
		}
	}
}

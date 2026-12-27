// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// recordingDB keeps the statements it was asked to run.
type recordingDB struct{ ran []string }

func (d *recordingDB) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d *recordingDB) Driver() driver.Driver                        { return nil }
func (d *recordingDB) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("not used") }
func (d *recordingDB) Close() error                                 { return nil }
func (d *recordingDB) Begin() (driver.Tx, error)                    { return nil, errors.New("not used") }
func (d *recordingDB) ExecContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.ran = append(d.ran, q)
	return driver.RowsAffected(1), nil
}

// A class that was stopped has deleted rows, and its row in retention_runs
// is the only record of them.
func TestAStoppedClassIsRecorded(t *testing.T) {
	d := &recordingDB{}
	db := sql.OpenDB(d)
	defer db.Close()
	ctx, stop := context.WithCancel(context.Background())
	stop()
	r := &runner{ops: db, now: time.Now}
	if err := r.record(ctx, result{Class: "c", Deleted: 3000, Err: "purge after 3000 rows: context canceled"}); err != nil {
		t.Fatal(err)
	}
	if len(d.ran) != 1 || !strings.Contains(d.ran[0], "retention_runs") {
		t.Errorf("ran %q", d.ran)
	}
}

// Success is the whole policy applied, not one class of it.
func TestAPartOfThePolicyIsNoSuccess(t *testing.T) {
	const success = "unheaded_well_retention_last_success_timestamp_seconds"
	ok := []result{{Class: "one", Action: actionPurge}}
	if txt := metricsText(time.Now(), false, true, ok); !strings.Contains(txt, success) {
		t.Errorf("a whole run is no success:\n%s", txt)
	}
	if txt := metricsText(time.Now(), false, false, ok); strings.Contains(txt, success) {
		t.Errorf("a part of the policy is a success:\n%s", txt)
	}
}

// The archive copy is all that is left of a row: a large number keeps every
// digit.
func TestArchiveCopyKeepsNumbers(t *testing.T) {
	const row = `{"id":9007199254740993,"ratio":0.10000000000000000001}`
	m, err := decodeRow([]byte(row))
	if err != nil {
		t.Fatal(err)
	}
	red, _ := redactRow(m)
	b, err := json.Marshal(red)
	if err != nil || string(b) != row {
		t.Errorf("%s, %v", b, err)
	}
}

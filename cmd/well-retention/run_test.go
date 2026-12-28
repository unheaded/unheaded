// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// scriptedWell stands in for the Well's databases: it answers each statement
// from a function and keeps what happened, in order, across all of them.
type scriptedWell struct {
	log    []string
	args   map[string][]driver.NamedValue // the last arguments, by the log line
	answer func(db, q string) ([][]driver.Value, int64, error)
	commit func(db string) error
	// cut, when set, is the error after the last row of a statement: an answer
	// that broke off. timeout is the answer to setting the statement timeout.
	cut     func(l string) error
	timeout error
}

type scriptedDB struct {
	w  *scriptedWell
	db string
}

func (w *scriptedWell) open(t *testing.T, db string) *sql.DB {
	h := sql.OpenDB(scriptedDB{w, db})
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func (d scriptedDB) note(what string) string {
	l := d.db + " " + what
	d.w.log = append(d.w.log, l)
	return l
}

func (d scriptedDB) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d scriptedDB) Driver() driver.Driver                        { return nil }
func (d scriptedDB) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("not used") }
func (d scriptedDB) Close() error                                 { return nil }
func (d scriptedDB) Begin() (driver.Tx, error)                    { d.note("BEGIN"); return d, nil }
func (d scriptedDB) Rollback() error                              { d.note("ROLLBACK"); return nil }
func (d scriptedDB) Commit() error {
	if d.w.commit != nil {
		if err := d.w.commit(d.db); err != nil {
			d.note("COMMIT failed")
			return err
		}
	}
	d.note("COMMIT")
	return nil
}

// short is a statement in the log: its verb and the table or function.
func short(q string) string {
	f := strings.Fields(q)
	switch f[0] {
	case "DELETE", "INSERT":
		return f[0] + " " + f[2]
	}
	return strings.Join(f, " ")
}

func (d scriptedDB) run(q string, args []driver.NamedValue) ([][]driver.Value, int64, error) {
	if strings.Contains(q, "set_config") {
		return [][]driver.Value{{""}}, 1, d.w.timeout
	}
	l := d.note(short(q))
	d.w.args[l] = args
	return d.w.answer(d.db, l)
}

func (d scriptedDB) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	_, n, err := d.run(q, args)
	return driver.RowsAffected(n), err
}

func (d scriptedDB) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	rows, _, err := d.run(q, args)
	if err != nil {
		return nil, err
	}
	r := &scriptedRows{rows: rows, end: io.EOF}
	if d.w.cut != nil {
		if err := d.w.cut(d.w.log[len(d.w.log)-1]); err != nil {
			r.end = err
		}
	}
	return r, nil
}

type scriptedRows struct {
	rows [][]driver.Value
	end  error
}

func (r *scriptedRows) Columns() []string {
	if len(r.rows) == 0 {
		return []string{"a", "b"}
	}
	return make([]string, len(r.rows[0]))
}
func (r *scriptedRows) Close() error { return nil }
func (r *scriptedRows) Next(dst []driver.Value) error {
	if len(r.rows) == 0 {
		return r.end
	}
	copy(dst, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

var runAt = time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)

func scripted(t *testing.T, answer func(db, q string) ([][]driver.Value, int64, error)) (*scriptedWell, *runner) {
	w := &scriptedWell{args: map[string][]driver.NamedValue{}, answer: answer}
	return w, &runner{app: w.open(t, "app"), ops: w.open(t, "ops"), zhen: w.open(t, "zhen"), batch: 2, stmtTimeout: time.Minute,
		runID: "r", host: "h", now: func() time.Time { return runAt }}
}

func one(n int64) [][]driver.Value { return [][]driver.Value{{n}} }

// destroysText says whether a logged statement can lose anything.
func destroysText(l string) bool {
	return strings.Contains(l, "DELETE ") || strings.Contains(l, "_purge()") || strings.Contains(l, "_blank($") || strings.Contains(l, "_expire($")
}

// A dry run and a legal hold count and destroy nothing, whatever the table
// and the action; both leave their row in retention_runs. The same class run
// live does destroy: the check sees it.
func TestDryRunAndHoldDestroyNothing(t *testing.T) {
	for table, tg := range targets {
		for _, action := range tg.actions {
			if !destroys(action) {
				continue
			}
			for _, how := range []string{"dry run", "hold", "live"} {
				w, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
					if strings.Contains(q, "SELECT DISTINCT card_id") {
						return [][]driver.Value{{"card"}}, 0, nil
					}
					if strings.Contains(q, "DELETE FROM kanban_tasks") || strings.Contains(q, "DELETE kanban_tasks") {
						return nil, 0, nil
					}
					if destroysText(q) {
						return one(0), 0, nil
					}
					return one(5), 1, nil
				})
				r.dryRun = how == "dry run"
				res := r.runClass(t.Context(), Class{Name: "c", Table: table, Action: action, OnlineDays: 90, Hold: how == "hold"})
				if res.Err != "" {
					t.Fatalf("%s %s %s: %s", table, action, how, res.Err)
				}
				if got := slices.ContainsFunc(w.log, destroysText); got != (how == "live") {
					t.Errorf("%s %s %s: destroyed %v:\n%s", table, action, how, got, strings.Join(w.log, "\n"))
				}
				if res.Eligible != 5 || res.Deleted != 0 || res.Blanked != 0 {
					t.Errorf("%s %s %s: %+v", table, action, how, res)
				}
				if how == "hold" && (res.Action != actionHeld || res.Held < res.Eligible) {
					t.Errorf("%s: a hold is recorded as %s, %d held", table, res.Action, res.Held)
				}
				rec := w.args["ops INSERT retention_runs"]
				if len(rec) == 0 || rec[2].Value != res.Action || rec[3].Value != (how == "dry run") {
					t.Errorf("%s %s %s: recorded %v", table, action, how, rec)
				}
			}
		}
	}
}

// A purge goes in batches, each its own transaction, up to a short one; what
// is past its age is what is older than the class says, and a batch that
// fails leaves the count of what went before.
func TestPurgeInBatches(t *testing.T) {
	for _, fails := range []bool{false, true} {
		n := 0
		w, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
			if !strings.Contains(q, "DELETE") {
				return one(5), 1, nil
			}
			if n++; n == 3 {
				if fails {
					return nil, 0, errors.New("deadlock")
				}
				return nil, 1, nil
			}
			return nil, 2, nil
		})
		res := r.runClass(t.Context(), Class{Name: "c", Table: "zhen_conversations", Action: actionPurge, OnlineDays: 90})
		log := strings.Join(w.log, "; ")
		cut := w.args["zhen DELETE zhen_conversations"][0].Value
		if cut != runAt.AddDate(0, 0, -90) || w.args["zhen DELETE zhen_conversations"][1].Value != int64(2) {
			t.Errorf("deleted before %v", cut)
		}
		if !fails && (res.Err != "" || res.Deleted != 5 || strings.Count(log, "zhen COMMIT") != 3) {
			t.Errorf("%+v: %s", res, log)
		}
		if fails && (!strings.Contains(res.Err, "after 4 rows") || res.Deleted != 4 || strings.Count(log, "zhen COMMIT") != 2 || !strings.Contains(log, "zhen ROLLBACK")) {
			t.Errorf("%+v: %s", res, log)
		}
		if rec := w.args["ops INSERT retention_runs"]; rec[9].Value != res.Deleted || rec[14].Value != res.Err {
			t.Errorf("recorded %v", rec)
		}
	}
}

// A card is deleted only when its copy is committed: the copy that fails, or
// whose commit fails, takes the delete back, and a delete whose commit fails
// is not counted.
func TestArchivePurge_NoDeleteWithoutItsCopy(t *testing.T) {
	const del, ins = "app DELETE kanban_tasks", "ops INSERT retention_archive"
	for name, tc := range map[string]struct {
		insert, opsCommit, appCommit, runs error
		want                               []string
		deleted                            int64
		err                                string
	}{
		"kept":                 {want: []string{"app BEGIN", del, "ops BEGIN", ins, "ops COMMIT", "app COMMIT"}, deleted: 1},
		"no copy":              {insert: errors.New("disk full"), want: []string{"app BEGIN", del, "ops BEGIN", ins, "ops ROLLBACK", "app ROLLBACK"}, err: "nothing deleted"},
		"copy not committed":   {opsCommit: errors.New("gone"), want: []string{"app BEGIN", del, "ops BEGIN", ins, "ops COMMIT failed", "app ROLLBACK"}, err: "nothing deleted"},
		"delete not committed": {appCommit: errors.New("gone"), want: []string{"app BEGIN", del, "ops BEGIN", ins, "ops COMMIT", "app COMMIT failed"}, err: "still live"},
		"Zhen's runs not read": {runs: errors.New("refused"), err: "refused"},
	} {
		w, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
			switch {
			case strings.Contains(q, "SELECT DISTINCT card_id"):
				return [][]driver.Value{{"held-card"}}, 0, tc.runs
			case q == del:
				return [][]driver.Value{{"card-1", []byte(`{"id":"card-1","title":"t"}`)}}, 0, nil
			case q == ins:
				return nil, 1, tc.insert
			}
			return one(1), 1, nil
		})
		w.commit = func(db string) error {
			if db == "ops" {
				return tc.opsCommit
			}
			return tc.appCommit
		}
		res := r.runClass(t.Context(), Class{Name: "cards", Table: "kanban_tasks", Action: actionArchivePurge, OnlineDays: 90})
		var did []string
		for _, l := range w.log {
			if !strings.Contains(l, "SELECT") && !strings.Contains(l, "retention_runs") {
				did = append(did, l)
			}
		}
		if !slices.Equal(did, tc.want) || res.Deleted != tc.deleted || res.Archived != tc.deleted || (res.Err == "") != (tc.err == "") || !strings.Contains(res.Err, tc.err) {
			t.Errorf("%s: %+v\n%s", name, res, strings.Join(did, "\n"))
		}
		if tc.runs != nil {
			continue
		}
		if a := w.args[del]; a[0].Value != runAt.AddDate(0, 0, -90) || fmt.Sprint(a[2].Value) != `{"held-card"}` {
			t.Errorf("%s: deleted with %v", name, a)
		}
		if a := w.args[ins]; a[4].Value != "card-1" || a[3].Value != "kanban_tasks" || !strings.Contains(fmt.Sprint(a[5].Value), `"title":"t"`) {
			t.Errorf("%s: copied %v", name, a)
		}
	}
}

// A class nobody could write down has failed.
func TestAnUnrecordedClassHasFailed(t *testing.T) {
	_, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
		if strings.Contains(q, "retention_runs") {
			return nil, 0, errors.New("no space")
		}
		return one(0), 0, nil
	})
	if res := r.runClass(t.Context(), Class{Name: "c", Table: "zhen_conversations", Action: actionPurge, OnlineDays: 90}); !strings.Contains(res.Err, "no space") {
		t.Errorf("%+v", res)
	}
}

// A partition check that cannot read a bound, or find its table, is no
// answer that all is well.
func TestPartitionCheckThatSawNothing(t *testing.T) {
	c := Class{Name: "c", Table: "service_health_transitions", Action: actionPartitionCheck, OnlineDays: 90}
	far := runAt.AddDate(2, 0, 0)
	for name, tc := range map[string]struct {
		size, parts [][]driver.Value
		stray, due  bool
		err         string
	}{
		"no table":         {err: "does not exist"},
		"an unread bound":  {size: [][]driver.Value{{int64(1), int64(1), true}}, parts: [][]driver.Value{{"p1", false, nil}}, err: "upper bound"},
		"well":             {size: [][]driver.Value{{int64(1), int64(1), true}}, parts: [][]driver.Value{{"d", true, nil}, {"p1", false, far}}},
		"rows in the rest": {size: [][]driver.Value{{int64(1), int64(1), true}}, parts: [][]driver.Value{{"d", true, nil}, {"p1", false, far}}, stray: true, due: true},
	} {
		_, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
			switch {
			case strings.Contains(q, "pg_total_relation_size"):
				return tc.size, 0, nil
			case strings.Contains(q, "relpartbound"):
				return tc.parts, 0, nil
			case strings.Contains(q, "SELECT EXISTS"):
				return [][]driver.Value{{tc.stray}}, 0, nil
			case strings.Contains(q, "min("):
				return [][]driver.Value{{runAt}}, 0, nil
			}
			return nil, 1, nil
		})
		res := r.runClass(t.Context(), c)
		if (res.Err == "") != (tc.err == "") || !strings.Contains(res.Err, tc.err) || (tc.err == "") != (res.Verdict != nil) || (res.Verdict != nil && res.Verdict.Due != tc.due) {
			t.Errorf("%s: %+v %+v", name, res, res.Verdict)
		}
	}
}

// An answer that breaks off is not the whole of it: a hold list cut short
// would let the cards after the cut go, a batch cut short would lose rows, and
// partitions cut short would say all is well.
func TestAnAnswerCutShortIsAnError(t *testing.T) {
	for cutAt, c := range map[string]Class{
		"SELECT DISTINCT card_id": {Name: "c", Table: "kanban_tasks", Action: actionArchivePurge, OnlineDays: 90},
		"app DELETE kanban_tasks": {Name: "c", Table: "kanban_tasks", Action: actionArchivePurge, OnlineDays: 90},
		"relpartbound":            {Name: "c", Table: "service_health_transitions", Action: actionPartitionCheck, OnlineDays: 90},
	} {
		w, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
			switch {
			case strings.Contains(q, "SELECT DISTINCT card_id"):
				return [][]driver.Value{{"held-card"}}, 0, nil
			case strings.Contains(q, "DELETE"):
				return [][]driver.Value{{"card-1", []byte(`{"id":"card-1"}`)}}, 0, nil
			case strings.Contains(q, "pg_total_relation_size"):
				return [][]driver.Value{{int64(1), int64(1), true}}, 0, nil
			case strings.Contains(q, "relpartbound"):
				return [][]driver.Value{{"p1", false, runAt.AddDate(2, 0, 0)}}, 0, nil
			case strings.Contains(q, "min("):
				return [][]driver.Value{{runAt}}, 0, nil
			}
			return one(1), 1, nil
		})
		w.cut = func(l string) error {
			if strings.Contains(l, cutAt) {
				return errors.New("connection reset")
			}
			return nil
		}
		res := r.runClass(t.Context(), c)
		if !strings.Contains(res.Err, "connection reset") || res.Deleted != 0 || res.Verdict != nil || slices.Contains(w.log, "app COMMIT") {
			t.Errorf("%s: %+v\n%s", cutAt, res, strings.Join(w.log, "\n"))
		}
	}
}

// Without its statement timeout nothing is deleted.
func TestNoTimeoutNoDelete(t *testing.T) {
	for _, c := range []Class{
		{Name: "c", Table: "zhen_conversations", Action: actionPurge, OnlineDays: 90},
		{Name: "c", Table: "kanban_tasks", Action: actionArchivePurge, OnlineDays: 90},
	} {
		w, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
			if strings.Contains(q, "card_id") {
				return [][]driver.Value{{"card"}}, 0, nil
			}
			return one(1), 1, nil
		})
		w.timeout = errors.New("not allowed")
		if res := r.runClass(t.Context(), c); !strings.Contains(res.Err, "not allowed") || slices.ContainsFunc(w.log, destroysText) {
			t.Errorf("%s: %+v\n%s", c.Table, res, strings.Join(w.log, "\n"))
		}
	}
}

// Every batch counts, what lapsed and what was blanked, and the count is in
// the record.
func TestBlankInBatches(t *testing.T) {
	left := map[string]int64{"_expire($": 5, "_blank($": 3}
	w, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
		for fn := range left {
			if strings.Contains(q, fn) {
				n := min(left[fn], 2)
				left[fn] -= n
				return one(n), 0, nil
			}
		}
		return one(9), 1, nil
	})
	res := r.runClass(t.Context(), Class{Name: "c", Table: "zhen_pending_confirmations", Action: actionBlankFunction, OnlineDays: targets["zhen_pending_confirmations"].fixedDays})
	if res.Err != "" || res.Lapsed != 5 || res.Blanked != 3 {
		t.Errorf("%+v", res)
	}
	if rec := w.args["ops INSERT retention_runs"]; rec[12].Value != int64(3) || rec[13].Value != `{"lapsed":5}` {
		t.Errorf("recorded %v", rec)
	}
}

// What goes into the archive has no secret in it and every number as it was,
// batch after batch, and the record says how many were replaced.
func TestArchivedRowsAreRedacted(t *testing.T) {
	const del, ins = "app DELETE kanban_tasks", "ops INSERT retention_archive"
	batches := [][][]driver.Value{
		{{"c1", []byte(`{"n":9007199254740993,"password":"hunter2222"}`)}, {"c2", []byte(`{"title":"t"}`)}},
		{{"c3", []byte(`{"password":"hunter2222"}`)}},
	}
	var copies []string
	w, r := scripted(t, nil)
	w.answer = func(_, q string) ([][]driver.Value, int64, error) {
		switch {
		case strings.Contains(q, "SELECT DISTINCT card_id"):
			return [][]driver.Value{{"held-card"}}, 0, nil
		case q == del:
			b := batches[0]
			batches = batches[1:]
			return b, 0, nil
		case q == ins:
			copies = append(copies, fmt.Sprint(w.args[ins][5].Value))
		}
		return one(3), 1, nil
	}
	res := r.runClass(t.Context(), Class{Name: "c", Table: "kanban_tasks", Action: actionArchivePurge, OnlineDays: 90})
	if res.Err != "" || res.Archived != 3 || res.Deleted != 3 || res.Redactions != 2 || len(copies) != 3 {
		t.Fatalf("%+v %v", res, copies)
	}
	if all := strings.Join(copies, "\n"); strings.Contains(all, "hunter2222") || !strings.Contains(all, "9007199254740993") {
		t.Errorf("copied:\n%s", all)
	}
	if rec := w.args["ops INSERT retention_runs"]; rec[13].Value != `{"redactions":2}` {
		t.Errorf("recorded %v", rec[13].Value)
	}
}

// A default partition the job has no query for is an error, not "no rows in
// it"; and the verdict of a check is in its record.
func TestPartitionCheck_ADefaultItCannotRead(t *testing.T) {
	for table, tg := range targets {
		if !tg.allows(actionPartitionCheck) {
			continue
		}
		w, r := scripted(t, func(_, q string) ([][]driver.Value, int64, error) {
			switch {
			case strings.Contains(q, "pg_total_relation_size"):
				return [][]driver.Value{{int64(1), int64(1), true}}, 0, nil
			case strings.Contains(q, "relpartbound"):
				return [][]driver.Value{{"d", true, nil}, {"p1", false, runAt.AddDate(2, 0, 0)}}, 0, nil
			case strings.Contains(q, "SELECT EXISTS"):
				return [][]driver.Value{{false}}, 0, nil
			}
			return [][]driver.Value{{runAt}}, 1, nil
		})
		res := r.runClass(t.Context(), Class{Name: "c", Table: table, Action: actionPartitionCheck, OnlineDays: 90})
		if (res.Err == "") != (tg.stray != "") || (tg.stray == "" && !strings.Contains(res.Err, "no query for it")) {
			t.Errorf("%s: %+v", table, res)
		}
		if rec := fmt.Sprint(w.args["ops INSERT retention_runs"][13].Value); strings.Contains(rec, `"partition":`) != (res.Err == "") {
			t.Errorf("%s: recorded %s", table, rec)
		}
	}
}

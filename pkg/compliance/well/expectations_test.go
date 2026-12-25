// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/database"
)

var expT0 = time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)

func lasting(signal string, firstSeen time.Time) ExpectationFinding {
	return ExpectationFinding{Signal: signal, Kind: "unit", FirstSeen: firstSeen, Window: 5 * time.Minute,
		Absence: "the application is down and nobody can log in"}
}

func TestClosing(t *testing.T) {
	for state, want := range map[string]string{
		"missing": "", "unknown": "", "present": ExpectationCleared, "manual": ExpectationCleared,
		"planned": ExpectationWithdrawn, "waived": ExpectationWithdrawn, "gap": ExpectationWithdrawn,
		"off": ExpectationWithdrawn, "elsewhere": ExpectationWithdrawn, "": ExpectationWithdrawn,
	} {
		if got := closing(state); got != want {
			t.Errorf("closing(%q) = %q, want %q", state, got, want)
		}
	}
}

// What is refused before any connection is asked for anything.
func TestRecordExpectationsRefusesWithoutTheWell(t *testing.T) {
	s := NewOpsStore(nil) // never reached
	good := ExpectationsSeen{Host: "west", SeenAt: expT0.Add(time.Hour), States: map[string]string{"west/unit/app": "missing"},
		Lasting: []ExpectationFinding{lasting("west/unit/app", expT0)}}
	if err := good.validate(); err != nil {
		t.Fatalf("a good reading: %v", err)
	}
	for name, edit := range map[string]func(*ExpectationsSeen){
		"no host":                    func(r *ExpectationsSeen) { r.Host = "" },
		"no time":                    func(r *ExpectationsSeen) { r.SeenAt = time.Time{} },
		"no rows":                    func(r *ExpectationsSeen) { r.States = nil; r.Lasting = nil },
		"no signal":                  func(r *ExpectationsSeen) { r.Lasting[0].Signal = "" },
		"no kind":                    func(r *ExpectationsSeen) { r.Lasting[0].Kind = "" },
		"no first-seen time":         func(r *ExpectationsSeen) { r.Lasting[0].FirstSeen = time.Time{} },
		"a window below zero":        func(r *ExpectationsSeen) { r.Lasting[0].Window = -time.Second },
		"a window of half a second":  func(r *ExpectationsSeen) { r.Lasting[0].Window = 1500 * time.Millisecond },
		"inside its window":          func(r *ExpectationsSeen) { r.Lasting[0].Window = time.Hour },
		"lasting, and not missing":   func(r *ExpectationsSeen) { r.States["west/unit/app"] = "present" },
		"lasting, and not in a row":  func(r *ExpectationsSeen) { r.States = map[string]string{"west/unit/other": "present"} },
		"no absence":                 func(r *ExpectationsSeen) { r.Lasting[0].Absence = "" },
		"an absence of two lines":    func(r *ExpectationsSeen) { r.Lasting[0].Absence = "one\ntwo" },
		"an absence past the column": func(r *ExpectationsSeen) { r.Lasting[0].Absence = strings.Repeat("a", 301) },
	} {
		r := ExpectationsSeen{Host: good.Host, SeenAt: good.SeenAt, States: map[string]string{"west/unit/app": "missing"},
			Lasting: []ExpectationFinding{lasting("west/unit/app", expT0)}}
		edit(&r)
		if _, err := s.RecordExpectations(context.Background(), r); !errors.Is(err, ErrInvalidChange) {
			t.Errorf("%s: %v, want ErrInvalidChange", name, err)
		}
	}
}

// Integration: against a real unheaded_ops with migration 077, as ops_writer,
// when WELL_TEST_OPS_DSN is set (scripts/well/test-expectation-findings.sh
// starts a throwaway server and sets it). Never a live Well.
func TestIntegrationRecordExpectations(t *testing.T) {
	dsn := os.Getenv("WELL_TEST_OPS_DSN")
	if dsn == "" {
		t.Skip("WELL_TEST_OPS_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := database.OpenDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := NewOpsStore(db)
	host := "itest"
	count := func(where string) (n int) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM expectation_findings WHERE host = $1 AND `+where, host).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	record := func(at time.Time, states map[string]string, fs ...ExpectationFinding) ExpectationsRecorded {
		t.Helper()
		got, err := s.RecordExpectations(ctx, ExpectationsSeen{Host: host, SeenAt: at, States: states, Lasting: fs})
		if err != nil {
			t.Fatalf("reading of %s: %v", at.Format(time.TimeOnly), err)
		}
		return got
	}
	app, db2, gone := "itest/unit/app", "itest/unit/db", "itest/unit/gone"
	all := func(a, d, g string) map[string]string {
		m := map[string]string{app: a, db2: d, "itest/unit/fine": "present"}
		if g != "" {
			m[gone] = g
		}
		return m
	}

	// 1. Three findings outlive their windows.
	r1 := expT0.Add(time.Hour)
	if got := record(r1, all("missing", "missing", "missing"), lasting(app, expT0), lasting(db2, expT0), lasting(gone, expT0)); got != (ExpectationsRecorded{Lasting: 3}) {
		t.Fatalf("first reading: %+v", got)
	}
	// 2. The same file read again adds nothing.
	if got := record(r1, all("missing", "missing", "missing"), lasting(app, expT0), lasting(db2, expT0), lasting(gone, expT0)); got.Total() != 0 {
		t.Fatalf("the same reading again: %+v", got)
	}
	// 3. Still missing, or unreadable: nothing is closed. A later first-seen
	// time for an open signal (a warden that lost its state) opens no second
	// finding.
	r2 := r1.Add(2 * time.Hour)
	if got := record(r2, all("missing", "unknown", "missing"), lasting(app, r1.Add(time.Minute))); got.Total() != 0 {
		t.Fatalf("still missing: %+v", got)
	}
	if n := count("event = 'lasting' AND signal = '" + app + "'"); n != 1 {
		t.Fatalf("%d lasting rows for one open finding", n)
	}
	// 4. One comes back, one leaves what the warden looks at, one stays.
	r3 := r2.Add(time.Hour)
	if got := record(r3, all("present", "missing", "waived")); got != (ExpectationsRecorded{Cleared: 1, Withdrawn: 1}) {
		t.Fatalf("one back, one withdrawn: %+v", got)
	}
	var seenAt, firstSeen time.Time
	var window int
	var absence string
	if err := db.QueryRowContext(ctx, `SELECT first_seen, seen_at, window_seconds, absence FROM expectation_findings WHERE host = $1 AND signal = $2 AND event = 'cleared'`,
		host, app).Scan(&firstSeen, &seenAt, &window, &absence); err != nil {
		t.Fatal(err)
	}
	if !firstSeen.Equal(expT0) || !seenAt.Equal(r3) || window != 300 || absence != "the application is down and nobody can log in" {
		t.Errorf("the cleared row: first seen %s, seen %s, window %d, %q", firstSeen, seenAt, window, absence)
	}
	// 5. A row the file no longer names is withdrawn too; an older reading
	// closes nothing.
	if got := record(r1.Add(-time.Minute), map[string]string{"itest/unit/fine": "present"}); got.Total() != 0 {
		t.Fatalf("a reading from before the finding closed it: %+v", got)
	}
	r4 := r3.Add(time.Hour)
	if got := record(r4, map[string]string{"itest/unit/fine": "present"}); got != (ExpectationsRecorded{Withdrawn: 1}) {
		t.Fatalf("a row gone from the file: %+v", got)
	}
	var open int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM expectation_findings_open WHERE host = $1`, host).Scan(&open); err != nil || open != 0 {
		t.Fatalf("%d findings still open (%v)", open, err)
	}
	// 6. Missing again later is a new finding.
	r5 := r4.Add(24 * time.Hour)
	if got := record(r5, all("missing", "present", ""), lasting(app, r5.Add(-time.Hour))); got != (ExpectationsRecorded{Lasting: 1}) {
		t.Fatalf("missing again: %+v", got)
	}
	if n := count("true"); n != 7 {
		t.Errorf("%d rows, want 7", n)
	}
	// 7. A row the table refuses fails the whole reading: nothing of it stays.
	bad := lasting("itest/unit/ok", r5.Add(-time.Hour))
	worse := lasting("not a signal", r5.Add(-time.Hour))
	states := map[string]string{"itest/unit/ok": "missing", "not a signal": "missing", app: "missing"}
	if _, err := s.RecordExpectations(ctx, ExpectationsSeen{Host: host, SeenAt: r5.Add(time.Minute), States: states, Lasting: []ExpectationFinding{bad, worse}}); err == nil {
		t.Fatal("a signal of no form was taken")
	}
	if n := count("signal = 'itest/unit/ok'"); n != 0 {
		t.Errorf("half a reading stayed: %d rows", n)
	}
	// 8. The writer cannot change or remove what it wrote.
	for _, q := range []string{
		`UPDATE expectation_findings SET absence = 'x' WHERE host = 'itest'`,
		`DELETE FROM expectation_findings WHERE host = 'itest'`,
		`TRUNCATE expectation_findings`,
	} {
		if _, err := db.ExecContext(ctx, q); err == nil {
			t.Errorf("the writer ran: %s", q)
		}
	}
	if n := count("true"); n != 7 {
		t.Errorf("%d rows after the refusals, want 7", n)
	}
}

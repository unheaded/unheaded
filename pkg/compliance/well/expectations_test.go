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

// expT0: a finding first seen two days ago. The table holds a reading's own
// time to the server's clock (a day before it at most), so the readings of
// the integration test lie inside the last hours.
var expT0 = time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)

func lasting(signal string, firstSeen time.Time) ExpectationFinding {
	return ExpectationFinding{Signal: signal, Kind: "unit", FirstSeen: firstSeen, Window: 5 * time.Minute,
		Absence: "the application is down and nobody can log in"}
}

func TestClosing(t *testing.T) {
	for state, want := range map[string]string{
		"missing": "", "unknown": "", "present": ExpectationCleared, "manual": ExpectationWithdrawn,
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
	good := ExpectationsSeen{Host: "west", SeenAt: expT0.Add(time.Hour), States: map[string]string{"west/unit/app": "missing"}, SinceKnown: true,
		Lasting: []ExpectationFinding{lasting("west/unit/app", expT0)}}
	// What the registry takes as an absence, the store takes: one line of
	// valid text, a no-break space and a soft hyphen included.
	odd := good
	odd.Lasting = []ExpectationFinding{lasting("west/unit/app", expT0)}
	odd.Lasting[0].Absence = "nobody can log\u00a0in, and the sign\u00adin page says nothing"
	if err := odd.validate(); err != nil {
		t.Errorf("an absence the registry takes: %v", err)
	}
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
		"an absence with U+2028":     func(r *ExpectationsSeen) { r.Lasting[0].Absence = "one\u2028two" },
		"an absence that is no text": func(r *ExpectationsSeen) { r.Lasting[0].Absence = "one\xfftwo" },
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

// The record's own login, its own password, the Well's place as the other
// commands of the collector read it, and no password by default.
func TestRecorderConfigFromEnv(t *testing.T) {
	for _, k := range []string{"EXPECTATION_RECORDER_USER", "WELL_OPS_DB", "WELL_HOST", "WELL_PORT", "WELL_SSLMODE", "WELL_SSLROOTCERT"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("EXPECTATION_RECORDER_PASSWORD", "")
	t.Setenv("WELL_CONFIG_USER", "config_admin")
	t.Setenv("WELL_CONFIG_PASSWORD", "of-the-config-database")
	t.Setenv("WELL_OPS_USER", "ops_writer")
	t.Setenv("WELL_OPS_PASSWORD", "of-the-ops-writer")
	c := RecorderConfigFromEnv()
	if c.User != "expectation_recorder" || c.DBName != "unheaded_ops" || c.Password != "" || c.Host != "127.0.0.1" || c.SSLMode != "require" {
		t.Errorf("with no setting: user %q, database %q, host %q, sslmode %q, a password: %v", c.User, c.DBName, c.Host, c.SSLMode, c.Password != "")
	}
	t.Setenv("EXPECTATION_RECORDER_PASSWORD", "of-the-record")
	t.Setenv("EXPECTATION_RECORDER_USER", "recorder_2")
	t.Setenv("WELL_OPS_DB", "ops_2")
	t.Setenv("WELL_HOST", "well.invalid")
	if c := RecorderConfigFromEnv(); c.User != "recorder_2" || c.Password != "of-the-record" || c.DBName != "ops_2" || c.Host != "well.invalid" {
		t.Errorf("the settings were not taken: user %q, database %q, host %q", c.User, c.DBName, c.Host)
	}
}

// Integration: against a real unheaded_ops with migration 077, as
// expectation_recorder, when WELL_TEST_RECORDER_DSN is set
// (scripts/well/test-expectation-findings.sh starts a throwaway server and
// sets it, and WELL_TEST_OPS_READER_DSN for the counts). Never a live Well.
func TestIntegrationRecordExpectations(t *testing.T) {
	dsn, rdsn := os.Getenv("WELL_TEST_RECORDER_DSN"), os.Getenv("WELL_TEST_OPS_READER_DSN")
	if dsn == "" || rdsn == "" {
		t.Skip("WELL_TEST_RECORDER_DSN / WELL_TEST_OPS_READER_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db, err := database.OpenDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reader, err := database.OpenDSN(rdsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	s := NewOpsStore(db)
	host := "itest"
	count := func(where string) (n int) {
		t.Helper()
		if err := reader.QueryRowContext(ctx, `SELECT count(*) FROM expectation_findings WHERE host = $1 AND `+where, host).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	seen := func(at time.Time, known bool, states map[string]string, fs ...ExpectationFinding) ExpectationsSeen {
		return ExpectationsSeen{Host: host, SeenAt: at, States: states, Lasting: fs, SinceKnown: known}
	}
	record := func(at time.Time, states map[string]string, fs ...ExpectationFinding) ExpectationsRecorded {
		t.Helper()
		got, err := s.RecordExpectations(ctx, seen(at, true, states, fs...))
		if err != nil {
			t.Fatalf("reading of %s: %v", at.Format(time.TimeOnly), err)
		}
		return got
	}
	app, db2, gone, hand := "itest/unit/app", "itest/unit/db", "itest/unit/gone", "itest/unit/hand"
	all := func(a, d, g, h string) map[string]string {
		m := map[string]string{app: a, db2: d, "itest/unit/fine": "present"}
		if g != "" {
			m[gone] = g
		}
		if h != "" {
			m[hand] = h
		}
		return m
	}
	now := time.Now().UTC().Truncate(time.Second)

	// 1. Four findings outlive their windows.
	r1 := now.Add(-6 * time.Hour)
	if got := record(r1, all("missing", "missing", "missing", "missing"), lasting(app, expT0), lasting(db2, expT0), lasting(gone, expT0), lasting(hand, expT0)); got != (ExpectationsRecorded{Lasting: 4}) {
		t.Fatalf("first reading: %+v", got)
	}
	// 2. The same file read again adds nothing.
	if got := record(r1, all("missing", "missing", "missing", "missing"), lasting(app, expT0), lasting(db2, expT0), lasting(gone, expT0), lasting(hand, expT0)); got.Total() != 0 {
		t.Fatalf("the same reading again: %+v", got)
	}
	// 3. Still missing, or unreadable: nothing is closed. A later first-seen
	// time for an open signal (a warden that lost its state) opens no second
	// finding.
	r2 := r1.Add(time.Hour)
	if got := record(r2, all("missing", "unknown", "missing", "missing"), lasting(app, r1.Add(time.Minute))); got.Total() != 0 {
		t.Fatalf("still missing: %+v", got)
	}
	if n := count("event = 'lasting' AND signal = '" + app + "'"); n != 1 {
		t.Fatalf("%d lasting rows for one open finding", n)
	}
	// 4. A reading of a warden that lost its first-seen times closes
	// nothing, whatever it calls present: it may not have looked long enough.
	r3 := r2.Add(time.Hour)
	got, err := s.RecordExpectations(ctx, seen(r3, false, all("present", "present", "waived", "manual")))
	if err != nil || got.Total() != 0 {
		t.Fatalf("a reading with first-seen times begun anew closed something: %+v %v", got, err)
	}
	// 5. One comes back, one leaves what the warden looks at, one waits for
	// a hand, one stays.
	if got := record(r3, all("present", "missing", "waived", "manual")); got != (ExpectationsRecorded{Cleared: 1, Withdrawn: 2}) {
		t.Fatalf("one back, two withdrawn: %+v", got)
	}
	var seenAt, firstSeen time.Time
	var window int
	var absence, event string
	if err := reader.QueryRowContext(ctx, `SELECT first_seen, seen_at, window_seconds, absence FROM expectation_findings WHERE host = $1 AND signal = $2 AND event = 'cleared'`,
		host, app).Scan(&firstSeen, &seenAt, &window, &absence); err != nil {
		t.Fatal(err)
	}
	if !firstSeen.Equal(expT0) || !seenAt.Equal(r3) || window != 300 || absence != "the application is down and nobody can log in" {
		t.Errorf("the cleared row: first seen %s, seen %s, window %d, %q", firstSeen, seenAt, window, absence)
	}
	if err := reader.QueryRowContext(ctx, `SELECT event FROM expectation_findings WHERE host = $1 AND signal = $2 AND event <> 'lasting'`, host, hand).Scan(&event); err != nil || event != ExpectationWithdrawn {
		t.Errorf("waiting for a hand after missing is %q (%v), want withdrawn: nothing came back", event, err)
	}
	// 6. A row the file no longer names is withdrawn too; an older reading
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
	// 7. Missing again later is a new finding.
	r5 := r4.Add(time.Hour)
	if got := record(r5, all("missing", "present", "", ""), lasting(app, r5.Add(-30*time.Minute))); got != (ExpectationsRecorded{Lasting: 1}) {
		t.Fatalf("missing again: %+v", got)
	}
	if n := count("true"); n != 9 {
		t.Errorf("%d rows, want 9", n)
	}
	// 8. Missing again with the first-seen time of a finding that is closed:
	// the record cannot say it, and says so instead of taking it as done.
	if _, err := s.RecordExpectations(ctx, seen(r5.Add(time.Minute), true, map[string]string{db2: "missing", app: "missing"}, lasting(db2, expT0))); !errors.Is(err, ErrFindingClosed) {
		t.Fatalf("a closed finding's first-seen time again: %v, want ErrFindingClosed", err)
	}
	// 9. A row the table refuses fails the whole reading: nothing of it stays.
	bad := lasting("itest/unit/ok", r5.Add(-30*time.Minute))
	worse := lasting("not a signal", r5.Add(-30*time.Minute))
	states := map[string]string{"itest/unit/ok": "missing", "not a signal": "missing", app: "missing"}
	if _, err := s.RecordExpectations(ctx, seen(r5.Add(2*time.Minute), true, states, bad, worse)); err == nil {
		t.Fatal("a signal of no form was taken")
	}
	if n := count("signal = 'itest/unit/ok'"); n != 0 {
		t.Errorf("half a reading stayed: %d rows", n)
	}
	// 10. Two collectors at once: the second waits for the first, a host at
	// a time. Held here by a transaction that has the host's lock.
	other, err := database.OpenDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('expectation_findings:' || $1))`, host); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(ctx, 2*time.Second)
	_, err = s.RecordExpectations(short, seen(r5.Add(3*time.Minute), true, map[string]string{app: "missing"}))
	stop()
	if err == nil {
		t.Error("a reading went in while another held the host's lock")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordExpectations(ctx, seen(r5.Add(3*time.Minute), true, map[string]string{app: "missing"})); err != nil {
		t.Errorf("the same reading once the lock is free: %v", err)
	}
	// 11. The writer cannot read the table, nor change or remove what it wrote.
	for _, q := range []string{
		`SELECT count(*) FROM expectation_findings`,
		`UPDATE expectation_findings SET absence = 'x' WHERE host = 'itest'`,
		`DELETE FROM expectation_findings WHERE host = 'itest'`,
		`TRUNCATE expectation_findings`,
	} {
		if _, err := db.ExecContext(ctx, q); err == nil {
			t.Errorf("the writer ran: %s", q)
		}
	}
	if n := count("true"); n != 9 {
		t.Errorf("%d rows after the refusals, want 9", n)
	}
}

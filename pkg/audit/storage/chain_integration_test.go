// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package storage

// Runs only under scripts/well/test-audit-chain.sh, against a throwaway server
// bootstrapped from db/migrations. Never the Well: these tests take the
// table's rules off and write rows again.
//
//	WELL_TEST_CHAIN_WRITER    unheaded_ops as audit_writer_claude
//	WELL_TEST_CHAIN_OPS       unheaded_ops as ops_writer
//	WELL_TEST_CHAIN_ADDER     unheaded_ops as audit_writer
//	WELL_TEST_CHAIN_READER    unheaded_ops as audit_verifier
//	WELL_TEST_CHAIN_OWNER     unheaded_ops as the superuser

import (
	"bytes"
	"context"
	"crypto/sha512"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"unheaded/pkg/audit"
	"unheaded/pkg/audit/chain"
)

func open(t *testing.T, env string) *sql.DB {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Fatalf("%s is not set (scripts/well/test-audit-chain.sh)", env)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func storageOf(t *testing.T, env string) *DatabaseStorage {
	t.Helper()
	ds, err := NewDatabaseStorage(open(t, env), "")
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

func do(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// wipe empties the table and takes its rules off, as its owner can.
func wipe(t *testing.T, owner *sql.DB) {
	t.Helper()
	do(t, owner, `ALTER TABLE audit_events DISABLE TRIGGER USER`)
	do(t, owner, `TRUNCATE audit_events`)
	t.Cleanup(func() { do(t, owner, `ALTER TABLE audit_events ENABLE TRIGGER USER`) })
}

func event(id string) *audit.AuditEvent {
	return &audit.AuditEvent{ID: id, Timestamp: time.Now().UTC().Truncate(time.Microsecond), Type: audit.EventTypeAuthorization,
		Severity: audit.SeverityInfo, Action: "tool_call", Outcome: audit.OutcomeSuccess,
		Actor:    &audit.Actor{ID: "claude-api/m", Type: "model", Name: "M"},
		Resource: &audit.Resource{ID: "read_file", Type: "tool"},
		Source:   &audit.Source{IP: "192.0.2.7", Service: "zhen-claude", RequestID: "conv"},
		Details:  map[string]any{"decision": "allowed", "n": 1}}
}

func ptr[T any](v T) *T { return &v }

// ofAgentd is an event audit_writer may record.
func ofAgentd(id string) *audit.AuditEvent {
	e := event(id)
	e.Source.Service = "zhen-agentd"
	return e
}

// oldProgram writes n rows the way a program from before 078 does.
func oldProgram(t *testing.T, db *sql.DB, prefix string, n int, prev string) string {
	t.Helper()
	for i := range n {
		e := event(fmt.Sprintf("%s-%d", prefix, i+1))
		e.PreviousHash = prev
		e.Hash = e.ComputeHash()
		do(t, db, `INSERT INTO audit_events (id, occurred_at, event_type, severity, action, outcome, actor_id, actor_type, details, previous_hash, hash)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, '{"n": 1, "decision": "allowed"}', $9, $10)`,
			e.ID, e.Timestamp, string(e.Type), string(e.Severity), e.Action, string(e.Outcome), e.Actor.ID, e.Actor.Type, prev, e.Hash)
		prev = e.Hash
	}
	return prev
}

func verify(t *testing.T, ds *DatabaseStorage, opt chain.Options) *chain.Report {
	t.Helper()
	rep, err := ds.VerifyIntegrity(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// writers runs goroutines that store each their events, with a pool of their
// size, and returns what failed.
func writers(ds *DatabaseStorage, goroutines, each int, prefix string) error {
	ds.db.SetMaxOpenConns(goroutines)
	errs := make([]error, goroutines)
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range each {
				if err := ds.Store(context.Background(), event(fmt.Sprintf("%s-%d-%d", prefix, g, i))); err != nil {
					errs[g] = err
					return
				}
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// code is the SQLSTATE of an error of the server's.
func code(err error) string {
	var e *pq.Error
	if errors.As(err, &e) {
		return string(e.Code)
	}
	return ""
}

// TestChainWriterProcess is the second process of TestChain_ManyWritersOneChain:
// it does nothing unless that test starts it.
func TestChainWriterProcess(t *testing.T) {
	name := os.Getenv("WELL_TEST_CHAIN_PROCESS")
	if name == "" {
		t.Skip("started by TestChain_ManyWritersOneChain")
	}
	if err := writers(storageOf(t, "WELL_TEST_CHAIN_WRITER"), 10, 25, name); err != nil {
		t.Fatal(err)
	}
}

// Two processes of ten writers each, after rows of an old program: one chain,
// and nobody's event lost.
func TestChain_ManyWritersOneChain(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	oldProgram(t, owner, "old", 3, "")
	var out [2]bytes.Buffer
	var cmds [2]*exec.Cmd
	for i := range cmds {
		cmds[i] = exec.Command(os.Args[0], "-test.run=^TestChainWriterProcess$", "-test.count=1")
		cmds[i].Env = append(os.Environ(), "WELL_TEST_CHAIN_PROCESS=p"+strconv.Itoa(i))
		cmds[i].Stdout, cmds[i].Stderr = &out[i], &out[i]
		if err := cmds[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Errorf("process %d: %v\n%s", i, err, out[i].String())
		}
	}
	rep := verify(t, storageOf(t, "WELL_TEST_CHAIN_READER"), chain.Options{})
	if !rep.Whole() || rep.Rows != 500 || rep.LastSeq != 500 || rep.LegacyRows != 3 {
		t.Fatalf("%+v; first break %+v", rep, rep.Broken())
	}
}

// Without the unique index, only the lock keeps two writers from one place.
func TestChain_TheLockAloneIsEnough(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	do(t, owner, `DROP INDEX audit_events_chain_seq_key`)
	defer func() {
		do(t, owner, `TRUNCATE audit_events`)
		do(t, owner, `CREATE UNIQUE INDEX audit_events_chain_seq_key ON audit_events (chain_seq) WHERE chain_seq IS NOT NULL`)
	}()
	if err := writers(storageOf(t, "WELL_TEST_CHAIN_WRITER"), 20, 10, "w"); err != nil {
		t.Fatal(err)
	}
	if rep := verify(t, storageOf(t, "WELL_TEST_CHAIN_READER"), chain.Options{}); !rep.Whole() || rep.LastSeq != 200 {
		t.Fatalf("%+v; first break %+v", rep, rep.Broken())
	}
}

// A writer that waits for a lock somebody holds gives up in time and leaves
// nothing half done; the next one goes on where the chain ended.
func TestChain_LockTimeout(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	t.Setenv(EnvLockTimeout, "300ms")
	ds := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	if err := ds.Store(context.Background(), event("first")); err != nil {
		t.Fatal(err)
	}
	tx, err := owner.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`LOCK TABLE audit_events IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	// A check goes on beside a writer that holds it.
	verify(t, storageOf(t, "WELL_TEST_CHAIN_READER"), chain.Options{})
	began := time.Now()
	if err := ds.Store(context.Background(), event("late")); code(err) != "55P03" {
		t.Errorf("stored past a held lock: %v", err)
	}
	if took := time.Since(began); took < 250*time.Millisecond || took > time.Minute {
		t.Errorf("gave up after %v, want 300ms", took)
	}
	_ = tx.Rollback()
	e := event("second")
	if err := ds.Store(context.Background(), e); err != nil || e.ChainSeq != 2 {
		t.Errorf("after the lock: %v, place %d", err, e.ChainSeq)
	}
	// All of a batch or none, and no place is used up by what failed.
	do(t, owner, `ALTER TABLE audit_events ADD CONSTRAINT chain_test_no CHECK (id <> 'bad')`)
	defer do(t, owner, `ALTER TABLE audit_events DROP CONSTRAINT chain_test_no`)
	if err := ds.StoreBatch(context.Background(), []*audit.AuditEvent{event("third"), event("bad")}); code(err) != "23514" {
		t.Errorf("a batch with an event the table refuses: %v", err)
	}
	if e = event("third"); ds.Store(context.Background(), e) != nil || e.ChainSeq != 3 {
		t.Errorf("place %d after a batch that failed, want 3", e.ChainSeq)
	}
}

// What the database makes of odd details still gives the hash.
func TestChain_RoundTrip(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	ds := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	for i, details := range []map[string]any{
		nil, {}, {"zz": 1, "a": 2, "bbb": []any{1, "x", nil, map[string]any{"k": true}}},
		{"big": int64(math.MaxInt64), "float": 0.1, "huge": 1e300, "tiny": 5e-324, "e21": 1e21, "minus": math.Copysign(0, -1), "third": 1.0 / 3},
		{"html": "<a href='x'>&</a>", "line": "a\u2028b", "bad utf-8": "a\xffb", "replacement": "a\ufffdb", "emoji": "😀", "quote": `"\`},
		{"exact": json.RawMessage(`1.50`), "twice": json.RawMessage(`{"a":1,"a":2}`)},
	} {
		e := event("rt-" + strconv.Itoa(i))
		e.Details = details
		if err := ds.Store(context.Background(), e); err != nil {
			t.Errorf("%d: %v", i, err)
		}
	}
	bare := &audit.AuditEvent{ID: "bare", Timestamp: time.Date(1969, 7, 20, 20, 17, 40, 1000, time.UTC), Type: audit.EventTypeSystem, Severity: audit.SeverityInfo, Action: "x", Outcome: audit.OutcomePending, Source: &audit.Source{Service: "zhen-claude"}}
	if err := ds.Store(context.Background(), bare); err != nil {
		t.Error(err)
	}
	// The session's time zone and date style have no part in it.
	reader := open(t, "WELL_TEST_CHAIN_READER")
	reader.SetMaxOpenConns(1)
	do(t, reader, `SET timezone = 'Asia/Kathmandu'`)
	do(t, reader, `SET datestyle = 'German'`)
	rds, err := NewDatabaseStorage(reader, "")
	if err != nil {
		t.Fatal(err)
	}
	if rep := verify(t, rds, chain.Options{}); !rep.Whole() || rep.Rows != 7 {
		t.Errorf("%+v; first break %+v", rep, rep.Broken())
	}
}

// audit_writer can add to the end of the chain, and that is all.
func TestChain_AuditWriter(t *testing.T) {
	ctx := context.Background()
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	oldProgram(t, owner, "old", 2, "")
	ds := storageOf(t, "WELL_TEST_CHAIN_ADDER")
	for i := range 3 {
		if err := ds.Store(ctx, ofAgentd("w-"+strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := ds.Store(ctx, event("another's")); code(err) != "P0001" {
		t.Errorf("it recorded for another service: %v", err)
	}
	if err := storageOf(t, "WELL_TEST_CHAIN_WRITER").Store(ctx, ofAgentd("another's")); code(err) != "P0001" {
		t.Errorf("zhen-claude's login recorded for zhen-agentd: %v", err)
	}
	reader := storageOf(t, "WELL_TEST_CHAIN_READER")
	if rep := verify(t, reader, chain.Options{}); !rep.Whole() || rep.Rows != 3 || rep.LegacyRows != 2 {
		t.Fatalf("%+v; first break %+v", rep, rep.Broken())
	}
	if _, err := ds.Get(ctx, "w-1"); code(err) != "42501" {
		t.Errorf("it read a row: %v", err)
	}
	for _, q := range []string{
		`INSERT INTO audit_events (id, occurred_at, event_type, severity, action, outcome, hash) VALUES ('x', now(), 'system', 'info', 'x', 'success', repeat('0', 64))`,
		`UPDATE audit_events SET action = 'x'`, `DELETE FROM audit_events`, `TRUNCATE audit_events`, `SELECT 1 FROM llm_requests`, `SELECT 1 FROM service_health_current`,
	} {
		if _, err := ds.db.ExecContext(ctx, q); code(err) != "42501" {
			t.Errorf("%s: %v", q, err)
		}
	}
	// No one who only reads can hold the writers up.
	if held, err := reader.db.BeginTx(ctx, nil); err != nil {
		t.Fatal(err)
	} else if _, err := held.ExecContext(ctx, `LOCK TABLE audit_events IN SHARE ROW EXCLUSIVE MODE`); code(err) != "42501" {
		t.Errorf("a reader took the lock: %v", err)
	} else {
		_ = held.Rollback()
	}
	if _, err := reader.db.ExecContext(ctx, `SELECT audit_chain_head()`); code(err) != "42501" {
		t.Errorf("a reader called the writers' function: %v", err)
	}
	// What the function takes: the next place, the hash before it, the time now.
	tries := func(seq int64, change func(prev string, now int64) (string, int64)) error {
		tx, err := ds.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		var now, end int64
		var prev string
		if err := tx.QueryRowContext(ctx, `SELECT head_now, head_seq, head_hash FROM audit_chain_head()`).Scan(&now, &end, &prev); err != nil {
			t.Fatal(err)
		}
		r := chain.RowOf(ofAgentd("forged"), 0)
		prev, now = change(prev, now)
		if err := r.Place(end+seq, prev, now); err != nil {
			t.Fatal(err)
		}
		return appendRow(ctx, tx, r)
	}
	same := func(prev string, now int64) (string, int64) { return prev, now }
	if err := tries(1, same); err != nil {
		t.Errorf("the next row: %v", err)
	}
	for name, err := range map[string]error{
		"a place left out":  tries(2, same),
		"a place given":     tries(0, same),
		"another before it": tries(1, func(_ string, now int64) (string, int64) { return strings.Repeat("0", 96), now }),
		"an hour ago":       tries(1, func(prev string, now int64) (string, int64) { return prev, now - 3_600_000_000 }),
		"an hour from now":  tries(1, func(prev string, now int64) (string, int64) { return prev, now + 3_600_000_000 }),
	} {
		if code(err) != "P0001" {
			t.Errorf("%s: %v", name, err)
		}
	}
	tx, err := ds.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT audit_chain_head()`); code(err) != "P0001" {
		t.Errorf("a snapshot from before the lock: %v", err)
	}
}

// No login can add a row that ends the check, or that leaves no next place.
func TestChain_NoRowEndsIt(t *testing.T) {
	ctx := context.Background()
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	ops := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	if err := ops.Store(ctx, event("first")); err != nil {
		t.Fatal(err)
	}
	deep := strings.Repeat("[", 5000) + strings.Repeat("]", 5000)
	wide := `{"a": [` + strings.TrimSuffix(strings.Repeat("1e40,", 200_000), ",") + `]}`
	forge := func(change func(*chain.Row)) error {
		tx, err := ops.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		var now, end int64
		var prev string
		if err := tx.QueryRowContext(ctx, `SELECT head_now, head_seq, head_hash FROM audit_chain_head()`).Scan(&now, &end, &prev); err != nil {
			t.Fatal(err)
		}
		r := chain.RowOf(event("forged"), 0)
		if err := r.Place(end+1, prev, now); err != nil {
			t.Fatal(err)
		}
		change(r)
		if err := appendRow(ctx, tx, r); err != nil && !errors.Is(err, ErrNotReproducible) {
			return err
		}
		return tx.Commit()
	}
	for name, change := range map[string]func(*chain.Row){
		"a time before":  func(r *chain.Row) { *r.OccurredAt = -156_839_000_000_000_000 },
		"a time after":   func(r *chain.Row) { *r.OccurredAt = 253_402_300_800_000_000 },
		"deep":           func(r *chain.Row) { r.Details = deep },
		"a large number": func(r *chain.Row) { r.Details = `{"a": [1, 1e131000]}` },
		"a small number": func(r *chain.Row) { r.Details = `{"a": -1e-16000}` },
		"long as text":   func(r *chain.Row) { r.Details = wide },
		"long texts":     func(r *chain.Row) { r.ActorName = ptr(strings.Repeat("x", 70_000)) },
		"version 3":      func(r *chain.Row) { *r.Version = 3 },
	} {
		if err := forge(change); code(err) != "P0001" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// ops_writer has no way in: not a row, not a place, not through the functions.
	opsWriter := open(t, "WELL_TEST_CHAIN_OPS")
	if _, err := opsWriter.ExecContext(ctx, `INSERT INTO audit_events (id, occurred_at, event_type, severity, action, outcome, hash, details) VALUES ('x', now(), 'system', 'info', 'x', 'success', repeat('0', 64), to_jsonb(repeat(chr(1), 1000)))`); code(err) != "42501" {
		t.Errorf("an old program's row: %v", err)
	}
	if err := storageOf(t, "WELL_TEST_CHAIN_OPS").MayAppend(ctx, "zhen-claude", "X"); err == nil || !strings.Contains(err.Error(), "X holds the Well login ops_writer, which may not write") {
		t.Errorf("a program with the wrong login: %v", err)
	}
	if err := storageOf(t, "WELL_TEST_CHAIN_OPS").Store(ctx, event("x")); code(err) != "42501" {
		t.Errorf("ops_writer through the function: %v", err)
	}
	if err := ops.MayAppend(ctx, "zhen-claude", "X"); err != nil {
		t.Error(err)
	}
	// The floor holds for the owner too: a control character is one byte in the
	// table and six as text.
	for name, details := range map[string]string{"over a megabyte": `to_jsonb(repeat(chr(1), 200000))`, "past any text": `to_jsonb(repeat(chr(1), 180000000))`} {
		if _, err := owner.ExecContext(ctx, `INSERT INTO audit_events (id, occurred_at, event_type, severity, action, outcome, hash, details) VALUES ('x', now(), 'system', 'info', 'x', 'success', repeat('0', 64), `+details+`)`); code(err) != "23514" && code(err) != "54000" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Rows from before 078, when nothing stopped them, are named, and the check
	// goes on behind them.
	do(t, owner, `ALTER TABLE audit_events DROP CONSTRAINT audit_events_details_size`)
	defer func() {
		do(t, owner, `TRUNCATE audit_events`)
		do(t, owner, `ALTER TABLE audit_events ADD CONSTRAINT audit_events_details_size CHECK (octet_length(details::text) <= 1048576) NOT VALID`)
	}()
	old := func(id, at, details string) {
		do(t, owner, `INSERT INTO audit_events (id, occurred_at, event_type, severity, action, outcome, hash, details) VALUES ($1, $2::timestamptz, 'system', 'info', 'x', 'success', repeat('0', 64), $3::jsonb)`, id, at, details)
	}
	old("o-time", "294276-01-01", "{}")
	old("o-deep", "2026-01-01", deep)
	old("o-numbers", "2026-01-02", `{"a": [`+strings.TrimSuffix(strings.Repeat("1e131000,", 9000), ",")+`]}`)
	old("o-long", "2026-01-03", wide)
	for i := range 3 {
		if err := ops.Store(ctx, event("after-"+strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	reader := storageOf(t, "WELL_TEST_CHAIN_READER")
	if rep := verify(t, reader, chain.Options{}); rep.Breaks != 4 || rep.LegacyRows != 4 || rep.Rows != 4 {
		t.Errorf("late rows: %+v", rep)
	}
	// The same among the rows from before version 2, and in the chain by the
	// owner's hand: a break each, with its number, and the last one still found.
	do(t, owner, `UPDATE audit_events SET recorded_at = '2026-01-01' WHERE chain_seq IS NULL`)
	do(t, owner, `UPDATE audit_events SET details = $1::jsonb WHERE id = 'first'`, deep)
	do(t, owner, `UPDATE audit_events SET occurred_at = '-infinity' WHERE id = 'after-0'`)
	do(t, owner, `UPDATE audit_events SET actor_name = repeat('x', 300000) WHERE id = 'after-1'`)
	do(t, owner, `UPDATE audit_events SET actor_id = 'someone else' WHERE id = 'after-2'`)
	rep := verify(t, reader, chain.Options{})
	kinds := map[string]chain.Kind{}
	marks := map[string]string{}
	for _, f := range rep.Findings {
		kinds[f.ID] = f.Kind
		marks[f.Mark] = "seen"
	}
	want := map[string]chain.Kind{"o-time": chain.Unreadable, "o-deep": chain.Unreadable, "o-numbers": chain.Unreadable, "o-long": chain.Unreadable,
		"first": chain.Unreadable, "after-0": chain.Unreadable, "after-1": chain.Unreadable, "after-2": chain.Changed}
	if !maps.Equal(kinds, want) || rep.Rows != 4 {
		t.Errorf("%v\nwant %v", kinds, want)
	}
	if rep := verify(t, reader, chain.Options{Accepted: marks}); !rep.Whole() {
		t.Errorf("accepted: %+v", rep.Broken())
	}
	do(t, owner, `UPDATE audit_events SET actor_id = 'someone else' WHERE id = 'o-deep'`)
	if f := verify(t, reader, chain.Options{Accepted: marks}).Broken(); f == nil || f.ID != "o-deep" {
		t.Errorf("an unreadable row changed again: %+v", f)
	}
}

// A check goes on beside a writer that holds the lock. The reader's own limit
// tells a wait from a slow machine.
func TestChain_ReadersGoOn(t *testing.T) {
	ctx := context.Background()
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	tx, err := owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT audit_chain_head(), set_config('idle_in_transaction_session_timeout', '0', true)`); err != nil {
		t.Fatal(err)
	}
	reader := open(t, "WELL_TEST_CHAIN_READER")
	reader.SetMaxOpenConns(1)
	do(t, reader, `SET lock_timeout = '500ms'`)
	ds, err := NewDatabaseStorage(reader, "")
	if err != nil {
		t.Fatal(err)
	}
	verify(t, ds, chain.Options{})
}

// A program held up between the two calls loses its connection to the others'
// sake, and not its event.
func TestChain_HeldUpWriterTriesAgain(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	ds := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	calls := 0
	betweenCalls = func() {
		if calls++; calls == 1 {
			time.Sleep(3500 * time.Millisecond)
		}
	}
	defer func() { betweenCalls = func() {} }()
	if err := ds.Store(context.Background(), event("held")); err != nil || calls != 2 {
		t.Errorf("%v after %d tries", err, calls)
	}
	if rep := verify(t, storageOf(t, "WELL_TEST_CHAIN_READER"), chain.Options{}); !rep.Whole() || rep.Rows != 1 {
		t.Errorf("%+v", rep)
	}
}

// A commit whose answer is lost may have been taken: it is an error, and is not
// tried again, or the event would be there twice.
func TestChain_CommitNotTriedAgain(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	dsn := os.Getenv("WELL_TEST_CHAIN_WRITER")
	_, rest, _ := strings.Cut(dsn, "port=")
	port, _, _ := strings.Cut(rest, " ")
	db, err := sql.Open("postgres", dsn+" port="+loseCommitAnswers(t, "127.0.0.1:"+port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ds, err := NewDatabaseStorage(db, "")
	if err != nil {
		t.Fatal(err)
	}
	err = ds.Store(context.Background(), event("once"))
	if err == nil || !lostConnection(err) {
		t.Errorf("the answer was not lost: %v", err)
	}
	if rep := verify(t, storageOf(t, "WELL_TEST_CHAIN_READER"), chain.Options{}); rep.Rows != 1 {
		t.Errorf("%d rows of one event", rep.Rows)
	}
}

// loseCommitAnswers stands before the server, passes everything on, and ends a
// connection where the answer to a COMMIT would come back. It gives its port.
func loseCommitAnswers(t *testing.T, server string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			back, err := net.Dial("tcp", server)
			if err != nil {
				_ = client.Close()
				return
			}
			var committing atomic.Bool
			pass := func(to, from net.Conn, look func([]byte) bool) {
				defer func() { _, _ = to.Close(), from.Close() }()
				buf := make([]byte, 64<<10)
				for {
					n, err := from.Read(buf)
					if err != nil || !look(buf[:n]) {
						return
					}
					if _, err := to.Write(buf[:n]); err != nil {
						return
					}
				}
			}
			go pass(back, client, func(b []byte) bool {
				if bytes.Contains(b, []byte("COMMIT\x00")) { // and not READ COMMITTED
					committing.Store(true)
				}
				return true
			})
			go pass(client, back, func([]byte) bool { return !committing.Load() })
		}
	}()
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// A program that stops between the two calls lets the others go on.
func TestChain_StoppedWriterLetsGo(t *testing.T) {
	ctx := context.Background()
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	stopped := storageOf(t, "WELL_TEST_CHAIN_ADDER")
	tx, err := stopped.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT audit_chain_head()`); err != nil {
		t.Fatal(err)
	}
	// (Whoever reads does not wait for it at all: TestChain_ReadersGoOn.)
	if err := storageOf(t, "WELL_TEST_CHAIN_WRITER").Store(ctx, event("next")); err != nil {
		t.Errorf("the next writer: %v", err)
	}
}

// An id that is taken keeps no event out.
func TestChain_IDTwice(t *testing.T) {
	ctx := context.Background()
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	ds := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	for want, id := range []string{"same", `same\x5c(again, row 2)`, `same\x5c(again, row 3)`} {
		e := event("same")
		if err := ds.Store(ctx, e); err != nil || e.ID != id || e.ChainSeq != int64(want+1) {
			t.Errorf("%q at %d, %v; want %q", e.ID, e.ChainSeq, err, id)
		}
	}
	if rep := verify(t, storageOf(t, "WELL_TEST_CHAIN_READER"), chain.Options{}); !rep.Whole() || rep.Rows != 3 {
		t.Errorf("%+v", rep.Broken())
	}
}

// FuzzChain_EveryEventIsOneRow: whatever an event holds, it ends as one row at
// the end of the chain, and the row gives its hash.
func FuzzChain_EveryEventIsOneRow(f *testing.F) {
	f.Add("ev-1", "system", "act", "alice", "k", "v", 1.5, int64(1_766_000_000), byte(0))
	f.Add("", "", "", "", "", "", math.NaN(), int64(0), byte(1))
	f.Add("a\x00", "auth\xff.login", "\x00", `\x00`, "unstorable", "\xed\xa0\x80", math.Inf(1), int64(math.MaxInt64), byte(2))
	f.Add("ev-1", "system", "act", "bob", "k\x00", "-0.0e-0", math.Copysign(0, -1), int64(math.MinInt64), byte(4))
	f.Add("x", "system", "act", "bob", "k", `{"a":"\u0000","a":"\ud800"}`, 5e-324, int64(1), byte(5))
	f.Add("x", "system", "act", "bob", "k", `1e999999999999999999999`, math.MaxFloat64, int64(1), byte(4))
	f.Add("x", "system", "act", "bob", "k", "deep", 1.0, int64(255), byte(6))
	f.Add("x", "system", "act", "bob", "k", "ten thousand years before", 1.0, int64(-377_705_116_800), byte(0))
	noise, sum := "", sha512.Sum512(nil) // no index makes it smaller
	for range 60 {
		noise, sum = noise+hex.EncodeToString(sum[:]), sha512.Sum512(sum[:])
	}
	f.Add(noise, "system", noise, noise, "k", noise, 1.0, int64(1), byte(0))
	f.Add(strings.Repeat("i", 5000), "system", "act", strings.Repeat("\xff", 5000), "k", "long\x00\\x00", 1.0, int64(65535), byte(7))
	dsn := os.Getenv("WELL_TEST_CHAIN_ADDER")
	db, err := sql.Open("postgres", dsn+" synchronous_commit=off")
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = db.Close() })
	ds, err := NewDatabaseStorage(db, "")
	if err != nil {
		f.Fatal(err)
	}
	read, err := sql.Open("postgres", os.Getenv("WELL_TEST_CHAIN_READER"))
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = read.Close() })
	// Three processes run this, and audit_verifier may have three connections:
	// the one that hands out the work opens none.
	read.SetMaxOpenConns(1)
	db.SetMaxOpenConns(1)
	reader := &DatabaseStorage{db: read}
	f.Fuzz(func(t *testing.T, id, typ, action, actor, key, value string, number float64, at int64, shape byte) {
		var v any = value
		switch shape % 8 {
		case 1:
			v = number
		case 2:
			v = map[string]any{value: number, "unstorable": key}
		case 3:
			v = []any{value, []string{key}, nil}
		case 4:
			v = json.Number(value)
		case 5:
			v = json.RawMessage(value)
		case 6:
			for range int(at&0xff) + 1 {
				v = map[string]any{key: v}
			}
		case 7:
			v = strings.Repeat(value, min(int(at&0xffff), 1<<20/(len(value)+1)))
		}
		e := &audit.AuditEvent{ID: id, Timestamp: time.Unix(at, int64(shape)), Type: audit.EventType(typ), Severity: audit.Severity(key), Action: action,
			Outcome: audit.Outcome(value), Actor: &audit.Actor{ID: actor, Type: key, Name: value}, Resource: &audit.Resource{ID: value, Type: typ},
			Source: &audit.Source{IP: key, Service: "zhen-agentd", RequestID: value}, Signature: value, Details: map[string]any{key: v, "decision": actor}}
		if err := ds.Store(context.Background(), e); err != nil {
			t.Fatalf("content kept its own event out: %v", err)
		}
		if got, err := reader.Get(context.Background(), e.ID); err != nil || !got.VerifyHash() || got.ChainHash != e.ChainHash {
			t.Errorf("read back: %v", err)
		}
		rows, err := read.Query(rowsOfTable+` WHERE e.chain_seq = $1 OR e.id = $2`, e.ChainSeq, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		n := 0
		for rows.Next() {
			r, err := scanRow(rows)
			if err != nil {
				t.Fatal(err)
			}
			if h, err := r.ComputeV2(); err != nil || h != *r.ChainHash || h != e.ChainHash || !r.ValidV1() {
				t.Errorf("row %d does not give its hash (%v)", *r.Seq, err)
			}
			n++
		}
		if err := rows.Err(); err != nil || n != 1 {
			t.Errorf("%d rows of one event, %v", n, err)
		}
	})
}

// Every column of the table, changed by its owner, breaks the chain: the list
// is the database's, so a column added later has to be in the hash too.
func TestChain_EveryColumn(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	do(t, owner, `ALTER TABLE audit_events DROP CONSTRAINT audit_events_chain_shape`)
	defer func() {
		do(t, owner, `TRUNCATE audit_events`)
		do(t, owner, `ALTER TABLE audit_events ADD CONSTRAINT audit_events_chain_shape CHECK ((hash_version IS NULL AND chain_seq IS NULL AND chain_hash IS NULL)
			OR (hash_version IS NOT NULL AND hash_version >= 2 AND chain_seq IS NOT NULL AND chain_seq >= 1 AND chain_hash IS NOT NULL AND chain_hash ~ '^[0-9a-f]{96}$'))`)
	}()
	ds := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	for i := range 5 {
		if err := ds.Store(context.Background(), event("e-"+strconv.Itoa(i+1))); err != nil {
			t.Fatal(err)
		}
	}
	do(t, owner, `CREATE TABLE IF NOT EXISTS chain_test_copy AS SELECT * FROM audit_events`)
	defer func() { do(t, owner, `DROP TABLE chain_test_copy`) }()
	restore := func() {
		do(t, owner, `TRUNCATE audit_events`)
		do(t, owner, `INSERT INTO audit_events SELECT * FROM chain_test_copy`)
	}
	other := map[string]string{"event_type": "'system'", "severity": "'critical'", "outcome": "'failure'", "details": `details || '{"n": 2}'`,
		"occurred_at": "occurred_at + interval '1 microsecond'", "recorded_at": "'infinity'", "hash": "repeat('0', 64)", "chain_hash": "repeat('0', 96)",
		"chain_seq": "77", "hash_version": "3"}
	rows, err := owner.Query(`SELECT column_name, is_nullable = 'YES' FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'audit_events'`)
	if err != nil {
		t.Fatal(err)
	}
	type column struct {
		name     string
		nullable bool
	}
	var columns []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.nullable); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil || len(columns) < 22 {
		t.Fatalf("%d columns, %v", len(columns), err)
	}
	reader := storageOf(t, "WELL_TEST_CHAIN_READER")
	for _, c := range columns {
		value := other[c.name]
		if value == "" {
			value = c.name + " || 'x'"
		}
		values := []string{value}
		if c.nullable {
			values = append(values, "NULL")
		}
		for _, value := range values {
			do(t, owner, fmt.Sprintf(`UPDATE audit_events SET %s = %s WHERE id = 'e-3'`, c.name, value))
			rep := verify(t, reader, chain.Options{})
			if f := rep.Broken(); f == nil {
				t.Errorf("%s = %s: not seen", c.name, value)
			} else if want := "e-3"; f.ID != want && c.name != "chain_seq" && c.name != "id" {
				t.Errorf("%s = %s: %s at %s, want %s", c.name, value, f.Kind, f.ID, want)
			}
			restore()
			if f := verify(t, reader, chain.Options{}).Broken(); f != nil {
				t.Fatalf("not restored after %s: %+v", c.name, f)
			}
		}
	}
}

// Each kind of break, done with SQL by the owner, named through the login that
// can only read.
func TestChain_EachKind(t *testing.T) {
	ctx := context.Background()
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	reader := storageOf(t, "WELL_TEST_CHAIN_READER")
	// again hashes a row as it now stands, as someone would who knows how.
	again := func(id string) {
		r, err := scanRow(owner.QueryRow(rowsOfTable+` WHERE e.id = $1`, id))
		if err != nil {
			t.Fatal(err)
		}
		h, err := r.ComputeV2()
		if err != nil {
			t.Fatal(err)
		}
		do(t, owner, `UPDATE audit_events SET chain_hash = $1 WHERE id = $2`, h, id)
	}
	// put adds a row like another one, under an id of its own.
	put := func(id, like string) {
		do(t, owner, `INSERT INTO audit_events SELECT (jsonb_populate_record(e, jsonb_build_object('id', $1::text))).* FROM audit_events e WHERE id = $2`, id, like)
	}
	for _, c := range []struct {
		name  string
		spoil func()
		kind  chain.Kind
		id    string
	}{
		{"who acted", func() { do(t, owner, `UPDATE audit_events SET actor_id = 'someone else' WHERE id = 'n-3'`) }, chain.Changed, "n-3"},
		{"who acted, hashed again", func() {
			do(t, owner, `UPDATE audit_events SET actor_id = 'someone else' WHERE id = 'n-3'`)
			again("n-3")
		}, chain.Changed, "n-3"},
		{"an old row's action", func() { do(t, owner, `UPDATE audit_events SET action = 'nothing' WHERE id = 'old-2'`) }, chain.Changed, "old-2"},
		{"a row deleted", func() { do(t, owner, `DELETE FROM audit_events WHERE id = 'n-3'`) }, chain.Missing, "n-4"},
		{"an old row deleted", func() { do(t, owner, `DELETE FROM audit_events WHERE id = 'old-2'`) }, chain.Missing, "old-3"},
		{"a row put in", func() {
			put("intruder", "n-3")
		}, chain.Inserted, "intruder"},
		{"two rows after one", func() {
			put("z-second", "n-3")
			again("z-second")
		}, chain.Fork, "z-second"},
		{"two rows changed places", func() {
			do(t, owner, `UPDATE audit_events SET chain_seq = 7 - chain_seq WHERE id IN ('n-3', 'n-4')`)
		}, chain.Order, "n-4"},
		{"a version from tomorrow", func() { do(t, owner, `UPDATE audit_events SET hash_version = 3 WHERE id = 'n-3'`) }, chain.Version, "n-3"},
		{"an old program still running", func() {
			h, err := reader.GetLastHash(ctx)
			if err != nil {
				t.Fatal(err)
			}
			oldProgram(t, owner, "late", 1, h)
		}, chain.Version, "late-1"},
		{"the tail cut off", func() { do(t, owner, `DELETE FROM audit_events WHERE chain_seq >= 5`) }, chain.Cut, ""},
		{"the chain written again from row 4", func() {
			prev := ""
			if err := owner.QueryRow(`SELECT chain_hash FROM audit_events WHERE id = 'n-3'`).Scan(&prev); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"n-4", "n-5", "n-6"} {
				do(t, owner, `UPDATE audit_events SET actor_id = 'someone else', previous_hash = $1 WHERE id = $2`, prev, id)
				again(id)
				if err := owner.QueryRow(`SELECT chain_hash FROM audit_events WHERE id = $1`, id).Scan(&prev); err != nil {
					t.Fatal(err)
				}
			}
		}, chain.Rewritten, "n-6"},
		{"who acted in an old row", func() { do(t, owner, `UPDATE audit_events SET actor_id = 'someone else' WHERE id = 'old-2'`) }, chain.LegacyChanged, ""},
		{"everything", func() { do(t, owner, `TRUNCATE audit_events`) }, chain.Cut, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			wipe(t, owner)
			do(t, owner, `DROP INDEX IF EXISTS audit_events_chain_seq_key`)
			defer func() {
				do(t, owner, `TRUNCATE audit_events`)
				do(t, owner, `CREATE UNIQUE INDEX audit_events_chain_seq_key ON audit_events (chain_seq) WHERE chain_seq IS NOT NULL`)
			}()
			oldProgram(t, owner, "old", 3, "")
			w := storageOf(t, "WELL_TEST_CHAIN_WRITER")
			for i := range 6 {
				if err := w.Store(ctx, event("n-"+strconv.Itoa(i+1))); err != nil {
					t.Fatal(err)
				}
			}
			before := verify(t, reader, chain.Options{})
			if !before.Whole() {
				t.Fatalf("before: %+v", before.Broken())
			}
			anchor := before.Anchor(time.Now())
			c.spoil()
			needsAnchor := slices.Contains([]chain.Kind{chain.Cut, chain.Rewritten, chain.LegacyChanged}, c.kind)
			if f := verify(t, reader, chain.Options{}).Broken(); needsAnchor != (f == nil) {
				t.Errorf("without an anchor: %+v", f)
			}
			f := verify(t, reader, chain.Options{Anchor: &anchor}).Broken()
			if f == nil || f.Kind != c.kind || f.ID != c.id {
				t.Errorf("%+v, want %s at %q", f, c.kind, c.id)
			}
		})
	}
}

// Places become visible in their order: a reader that keeps the last place it
// saw and asks for what is after it gets every row once, none before its
// commit and none late. The lock is held past the commit, which is what a
// stream out of the Well would stand on.
func TestChain_ATailMissesNothing(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	const goroutines, each = 20, 15
	done := make(chan error, 1)
	writer := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	go func() { done <- writers(writer, goroutines, each, "tail") }()
	reader := open(t, "WELL_TEST_CHAIN_READER")
	last, polls := int64(0), 0
	for deadline := time.Now().Add(time.Minute); last < goroutines*each && time.Now().Before(deadline); polls++ {
		rows, err := reader.Query(`SELECT chain_seq FROM audit_events WHERE chain_seq > $1 ORDER BY chain_seq`, last)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var seq int64
			if err := rows.Scan(&seq); err != nil {
				t.Fatal(err)
			}
			if seq != last+1 {
				t.Fatalf("poll %d: place %d after %d: a row became visible before the one it follows", polls, seq, last)
			}
			last = seq
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
	if last != goroutines*each || polls < 2 {
		t.Errorf("saw %d rows in %d polls", last, polls)
	}
}

// The rows alone, as a stream would carry them, pass the same check with no
// database.
func TestChain_EventsAlone(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	oldProgram(t, owner, "old", 2, "")
	if err := writers(storageOf(t, "WELL_TEST_CHAIN_WRITER"), 4, 5, "w"); err != nil {
		t.Fatal(err)
	}
	rows, err := owner.Query(rowsOfTable + ` ORDER BY e.chain_seq NULLS FIRST, e.occurred_at, e.id`)
	if err != nil {
		t.Fatal(err)
	}
	var stream bytes.Buffer
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			t.Fatal(err)
		}
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		stream.Write(append(line, '\n'))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	far := chain.Events{Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(stream.Bytes())), nil }}
	rep, err := chain.Verify(context.Background(), far, chain.Options{})
	if err != nil || !rep.Whole() || rep.Rows != 20 || rep.LegacyRows != 2 {
		t.Fatalf("%+v, %v", rep, err)
	}
	here := verify(t, storageOf(t, "WELL_TEST_CHAIN_READER"), chain.Options{})
	if here.Head != rep.Head || here.LegacyDigest != rep.LegacyDigest {
		t.Errorf("here %+v, there %+v", here, rep)
	}
}

// An event the table stores otherwise than it was hashed could never be
// checked: it is refused, and says so.
func TestChain_RefusesWhatTheTableChanges(t *testing.T) {
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	do(t, owner, `CREATE FUNCTION chain_test_change() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.actor_id := 'someone else'; RETURN NEW; END $$`)
	do(t, owner, `CREATE TRIGGER chain_test_change BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION chain_test_change()`)
	defer do(t, owner, `DROP FUNCTION chain_test_change() CASCADE`)
	ds := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	if err := ds.Store(context.Background(), event("changed")); !errors.Is(err, ErrNotReproducible) {
		t.Errorf("got %v", err)
	}
	if n, err := storageOf(t, "WELL_TEST_CHAIN_READER").Count(context.Background(), &audit.AuditQuery{}); err != nil || n != 0 {
		t.Errorf("%d rows, %v", n, err)
	}
}

// What the lock and the second version cost a writer, and the check a reader.
// It asserts little: the numbers are for a person. The two ways take turns, so
// a busy disk is in both; without waiting for the disk what is left is the work.
func TestChain_Cost(t *testing.T) {
	ctx := context.Background()
	owner := open(t, "WELL_TEST_CHAIN_OWNER")
	wipe(t, owner)
	writer := storageOf(t, "WELL_TEST_CHAIN_WRITER")
	writer.db.SetMaxOpenConns(1)
	owner.SetMaxOpenConns(1) // the way before 078 has no login but the owner's now
	n := 0
	measure := func(rounds int) (before, now time.Duration) {
		var a, b []time.Duration
		for range rounds {
			n++
			// The way before 078: read the last hash, insert.
			began := time.Now()
			prev := ""
			_ = owner.QueryRowContext(ctx, `SELECT hash FROM audit_events ORDER BY occurred_at DESC, id DESC LIMIT 1`).Scan(&prev)
			oldProgram(t, owner, "cost-"+strconv.Itoa(n), 1, prev)
			a = append(a, time.Since(began))
			began = time.Now()
			if err := writer.Store(ctx, event("cost-new-"+strconv.Itoa(n))); err != nil {
				t.Fatal(err)
			}
			b = append(b, time.Since(began))
		}
		slices.Sort(a)
		slices.Sort(b)
		return a[len(a)/2], b[len(b)/2]
	}
	disk, diskNow := measure(200)
	do(t, writer.db, `SET synchronous_commit = off`)
	do(t, owner, `SET synchronous_commit = off`)
	work, workNow := measure(300)
	wipe(t, owner)
	oldProgram(t, owner, "old", 700, "")
	batch := make([]*audit.AuditEvent, 20_000)
	for i := range batch {
		batch[i] = event("bulk-" + strconv.Itoa(i))
	}
	if err := writer.StoreBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	rep := verify(t, storageOf(t, "WELL_TEST_CHAIN_READER"), chain.Options{})
	t.Logf("COST one event: before %v, now %v; without the disk: before %v, now %v; check of %d rows %v", disk, diskNow, work, workNow, rep.Rows+rep.LegacyRows, time.Since(began))
	if !rep.Whole() || rep.Rows != 20_000 || rep.LegacyRows != 700 {
		t.Errorf("%d and %d rows; first break %+v", rep.LegacyRows, rep.Rows, rep.Broken())
	}
	if workNow > work+time.Second {
		t.Errorf("an event costs %v, %v before", workNow, work)
	}
}

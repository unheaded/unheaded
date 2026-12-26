// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package storage

// Runs only under scripts/well/test-audit-chain.sh, against a throwaway server
// bootstrapped from db/migrations. Never the Well: these tests take the
// table's rules off and write rows again.
//
//	WELL_TEST_CHAIN_WRITER    unheaded_ops as ops_writer
//	WELL_TEST_CHAIN_READER    unheaded_ops as audit_verifier
//	WELL_TEST_CHAIN_OWNER     unheaded_ops as the superuser

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"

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
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1)`, chainLock); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := ds.Store(context.Background(), event("late")); err == nil || !strings.Contains(err.Error(), "waiting for the other writers") {
		t.Errorf("stored past a held lock: %v", err)
	}
	if took := time.Since(began); took < 250*time.Millisecond || took > 5*time.Second {
		t.Errorf("gave up after %v, want 300ms", took)
	}
	_ = tx.Rollback()
	e := event("second")
	if err := ds.Store(context.Background(), e); err != nil || e.ChainSeq != 2 {
		t.Errorf("after the lock: %v, place %d", err, e.ChainSeq)
	}
	// All of a batch or none, and no place is used up by what failed.
	bad := event("bad")
	bad.Type = "auth.login"
	if err := ds.StoreBatch(context.Background(), []*audit.AuditEvent{event("third"), bad}); err == nil {
		t.Error("a batch with an event the table refuses was stored")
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
	bare := &audit.AuditEvent{ID: "bare", Timestamp: time.Date(1969, 7, 20, 20, 17, 40, 1000, time.UTC), Type: audit.EventTypeSystem, Severity: audit.SeverityInfo, Action: "x", Outcome: audit.OutcomePending}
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
		r, err := scanRow(owner.QueryRow(`SELECT `+rowColumns+` FROM audit_events WHERE id = $1`, id))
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
	rows, err := owner.Query(`SELECT ` + rowColumns + ` FROM audit_events ORDER BY chain_seq NULLS FIRST, occurred_at, id`)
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
	if n, err := ds.Count(context.Background(), &audit.AuditQuery{}); err != nil || n != 0 {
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
	n := 0
	measure := func(rounds int) (before, now time.Duration) {
		var a, b []time.Duration
		for range rounds {
			n++
			// The way before 078: read the last hash, insert.
			began := time.Now()
			prev := ""
			_ = writer.db.QueryRowContext(ctx, `SELECT hash FROM audit_events ORDER BY occurred_at DESC, id DESC LIMIT 1`).Scan(&prev)
			oldProgram(t, writer.db, "cost-"+strconv.Itoa(n), 1, prev)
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
	if workNow > work+50*time.Millisecond {
		t.Errorf("an event costs %v, %v before", workNow, work)
	}
}

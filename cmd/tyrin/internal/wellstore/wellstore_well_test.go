//go:build well

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Tests of the Well store against a real PostgreSQL: a throwaway cluster,
// never the live Well (migration 065 creates cluster-wide roles).
//
// Set TYRIN_TEST_DSN to a lib/pq URL for a superuser of that cluster, e.g.
//
//	postgres://postgres:PASS@127.0.0.1:55432/postgres?sslmode=disable
//
// Each test creates and drops its own database. Tests skip when unset.
// Run: go test -tags well ./cmd/tyrin/internal/wellstore/
package wellstore_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"

	"unheaded/cmd/tyrin/internal/verdict"
	"unheaded/cmd/tyrin/internal/wellstore"
)

// repo is the repository root, from this package's directory.
const repo = "../../../.."

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// freshDB creates an empty database and returns its DSN.
func freshDB(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("TYRIN_TEST_DSN")
	if admin == "" {
		t.Skip("TYRIN_TEST_DSN not set")
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	// Never the live Well: 065 makes cluster-wide roles and some tests set
	// tyrin_svc's password, which the live service logs in with. A throwaway
	// server is on a port docker picked, the live one on 5432.
	if p := u.Port(); p == "" || p == "5432" {
		t.Fatalf("TYRIN_TEST_DSN names port %q, the live Well's: give these tests a throwaway server (scripts/well/test-tyrin-audit.sh starts one)", p)
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "tyrin_it_" + hex.EncodeToString(b) // [a-z0-9_] only; identifiers cannot be bound
	adb, err := sql.Open("postgres", admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { adb.Close() })
	ctx := ctxT(t)
	if _, err := adb.ExecContext(ctx, "CREATE DATABASE "+pq.QuoteIdentifier(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := adb.ExecContext(ctx, "DROP DATABASE "+pq.QuoteIdentifier(name)+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	u.Path = "/" + name
	return u.String()
}

func openDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { db.Close() })
	return db
}

// migrate applies 065 (roles), 066 (schema) and 075 (audit) to the database
// dsn names: their grant names unheaded_config, here it is the test's own
// database.
func migrate(t *testing.T, db *sql.DB, dsn string) {
	t.Helper()
	migrateFiles(t, db, dsn, "065_tyrin_roles.sql", "066_config_tyrin.sql", auditFile)
}

const auditFile = "075_config_tyrin_verdict_audit.sql"

func migrateFiles(t *testing.T, db *sql.DB, dsn string, files ...string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(repo, "db", "migrations", f))
		if err != nil {
			t.Fatal(err)
		}
		sqlText := strings.ReplaceAll(string(b), "DATABASE unheaded_config", "DATABASE "+pq.QuoteIdentifier(strings.TrimPrefix(u.Path, "/")))
		if _, err := db.ExecContext(ctxT(t), sqlText); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

func catalog(t *testing.T) *verdict.Catalog {
	t.Helper()
	c, err := verdict.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// seedEvents reads the real seed log, as verdict.SeedEvents will.
func seedEvents(t *testing.T) []verdict.Event {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo, "cmd", "tyrin", "internal", "verdict", "seed", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []verdict.Event
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e verdict.Event
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func setup(t *testing.T) (*sql.DB, *verdict.Catalog, []verdict.Event, string) {
	t.Helper()
	dsn := freshDB(t)
	db := openDB(t, dsn)
	migrate(t, db, dsn)
	return db, catalog(t), seedEvents(t), dsn
}

func count(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	// table is a constant from the test, never input.
	if err := db.QueryRowContext(ctxT(t), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSchemaMissing(t *testing.T) {
	dsn := freshDB(t)
	db := openDB(t, dsn)
	cat := catalog(t)
	if _, err := wellstore.OpenSeeded(ctxT(t), db, cat, nil); !errors.Is(err, wellstore.ErrSchema) {
		t.Fatalf("empty db: %v", err)
	}
	migrate(t, db, dsn)
	// A verdict log whose append-only trigger is gone is not one.
	if _, err := db.ExecContext(ctxT(t), `ALTER TABLE tyrin.verdict DISABLE TRIGGER verdict_no_update_delete`); err != nil {
		t.Fatal(err)
	}
	if _, err := wellstore.OpenSeeded(ctxT(t), db, cat, nil); !errors.Is(err, wellstore.ErrSchema) {
		t.Fatalf("trigger disabled: %v", err)
	}
}

func TestSeedMatchesJSONLStore(t *testing.T) {
	db, cat, seed, _ := setup(t)
	s, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, seq := s.Snapshot()
	if len(got) != 32 {
		t.Fatalf("current verdicts = %d, want 32", len(got))
	}
	if seq != uint64(len(seed)) {
		t.Fatalf("seq = %d, want %d", seq, len(seed))
	}
	mem, err := verdict.Open(cat, "")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := mem.Snapshot()
	if !reflect.DeepEqual(normalize(got), normalize(want)) {
		t.Fatal("well snapshot differs from JSONL store snapshot")
	}
	if n := count(t, db, "tyrin.component"); n != len(cat.Items) {
		t.Fatalf("components = %d", n)
	}
	if n := count(t, db, "tyrin.recommendation"); n != len(cat.Items) {
		t.Fatalf("recommendations = %d", n)
	}
	if n := count(t, db, "tyrin.current_verdict"); n != 32 {
		t.Fatalf("current_verdict view = %d", n)
	}
}

// normalize drops time zone pointers so DeepEqual compares instants.
func normalize(m map[string]verdict.State) map[string]verdict.State {
	out := map[string]verdict.State{}
	for id, st := range m {
		st.At = st.At.UTC()
		h := make([]verdict.Event, len(st.History))
		for i, e := range st.History {
			e.At = e.At.UTC()
			h[i] = e
		}
		st.History = h
		out[id] = st
	}
	return out
}

func TestReopenIdempotent(t *testing.T) {
	db, cat, seed, dsn := setup(t)
	db2 := openDB(t, dsn)
	// Two "instances" open a fresh Well at once: seed must land once.
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, d := range []*sql.DB{db, db2} {
		wg.Add(1)
		go func(d *sql.DB) {
			defer wg.Done()
			_, err := wellstore.OpenSeeded(ctxT(t), d, cat, seed)
			errs <- err
		}(d)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		s, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
		if err != nil {
			t.Fatal(err)
		}
		if _, seq := s.Snapshot(); seq != uint64(len(seed)) {
			t.Fatalf("reopen %d: seq = %d", i, seq)
		}
	}
	if n := count(t, db, "tyrin.verdict"); n != len(seed) {
		t.Fatalf("verdict rows = %d, want %d", n, len(seed))
	}
	if n := count(t, db, "tyrin.component"); n != len(cat.Items) {
		t.Fatalf("components = %d", n)
	}
	// A seed is ignored once the table has rows.
	s, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed[:1])
	if err != nil {
		t.Fatal(err)
	}
	if _, seq := s.Snapshot(); seq != uint64(len(seed)) {
		t.Fatalf("seq after short seed = %d", seq)
	}
}

// undecided returns n item ids that have no seed event.
func undecided(cat *verdict.Catalog, seed []verdict.Event, n int) []string {
	seen := map[string]bool{}
	for _, e := range seed {
		seen[e.ID] = true
	}
	var out []string
	for _, it := range cat.Items {
		if !seen[it.ID] && len(out) < n {
			out = append(out, it.ID)
		}
	}
	return out
}

func ev(id string, v verdict.Verdict, note string, at time.Time) verdict.Event {
	return verdict.Event{ID: id, V: v, Note: note, By: "it", At: at}
}

func TestRecordIdempotent(t *testing.T) {
	db, cat, seed, _ := setup(t)
	s, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	snap, seq0 := s.Snapshot()
	cur := seed[len(seed)-1]
	cs := snap[cur.ID]

	// Same verdict + note as current: no write.
	st, changed, err := s.Record(ev(cur.ID, cs.V, cs.Note, time.Now()))
	if err != nil || changed {
		t.Fatalf("same: changed=%v err=%v", changed, err)
	}
	if st.V != cs.V || len(st.History) != len(cs.History) {
		t.Fatalf("same: state %+v", st)
	}
	if _, seq := s.Snapshot(); seq != seq0 {
		t.Fatalf("seq moved on no-op: %d -> %d", seq0, seq)
	}

	// Change: written once.
	st, changed, err = s.Record(ev(cur.ID, verdict.VerdictReplace, "it test", time.Now()))
	if err != nil || !changed || st.V != verdict.VerdictReplace || len(st.History) != len(cs.History)+1 {
		t.Fatalf("change: %+v changed=%v err=%v", st, changed, err)
	}
	if _, changed, _ = s.Record(ev(cur.ID, verdict.VerdictReplace, "it test", time.Now())); changed {
		t.Fatal("repeat change written")
	}
	if _, seq := s.Snapshot(); seq <= seq0 {
		t.Fatalf("seq did not move: %d", seq)
	}

	// Clearing an item with no verdict: no write.
	var fresh string
	for _, it := range cat.Items {
		if _, ok := snap[it.ID]; !ok {
			fresh = it.ID
			break
		}
	}
	if st, changed, err := s.Record(ev(fresh, verdict.VerdictNone, "", time.Now())); err != nil || changed || st.V != "" {
		t.Fatalf("clear undecided: %+v %v %v", st, changed, err)
	}

	// Validation errors match verdict.Store.
	if _, _, err := s.Record(ev("nope", verdict.VerdictKeep, "", time.Now())); !errors.Is(err, verdict.ErrUnknownID) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, _, err := s.Record(ev(fresh, "maybe", "", time.Now())); !errors.Is(err, verdict.ErrBadInput) {
		t.Fatalf("bad verdict: %v", err)
	}
	// A note that is hostile SQL is stored as data.
	evil := "'); DELETE FROM tyrin.verdict; --"
	if st, _, err := s.Record(ev(fresh, verdict.VerdictCut, evil, time.Now())); err != nil || st.Note != evil {
		t.Fatalf("evil note: %+v %v", st, err)
	}
}

func TestConcurrentRecord(t *testing.T) {
	db, cat, seed, dsn := setup(t)
	db2 := openDB(t, dsn)
	s1, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := wellstore.OpenSeeded(ctxT(t), db2, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	id := seed[0].ID
	ids := undecided(cat, seed, 3)
	before := count(t, db, "tyrin.verdict")
	_, seq0 := s1.Snapshot()

	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	sameChanged := 0
	errs := make(chan error, 3*n)
	for i := 0; i < n; i++ {
		s := s1
		if i%2 == 1 {
			s = s2
		}
		wg.Add(3)
		go func(i int) { // distinct notes on one id: every one is written
			defer wg.Done()
			_, changed, err := s.Record(ev(id, verdict.VerdictKeep, fmt.Sprintf("w%02d", i), time.Now()))
			if err == nil && !changed {
				err = fmt.Errorf("w%02d not written", i)
			}
			errs <- err
		}(i)
		go func() { // identical event: written exactly once
			defer wg.Done()
			_, changed, err := s.Record(ev(ids[0], verdict.VerdictCut, "same", time.Now()))
			if changed {
				mu.Lock()
				sameChanged++
				mu.Unlock()
			}
			errs <- err
		}()
		go func(i int) { // spread across ids
			defer wg.Done()
			_, _, err := s.Record(ev(ids[1+i%2], verdict.VerdictReplace, fmt.Sprintf("x%02d", i), time.Now()))
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if sameChanged != 1 {
		t.Fatalf("identical event written %d times", sameChanged)
	}
	if got, want := count(t, db, "tyrin.verdict"), before+n+1+n; got != want {
		t.Fatalf("rows = %d, want %d", got, want)
	}

	// Both stores agree, and each sees the other's writes.
	a, seqA := s1.Snapshot()
	b, seqB := s2.Snapshot()
	if seqA != seqB || seqA <= seq0 {
		t.Fatalf("seq %d / %d (was %d)", seqA, seqB, seq0)
	}
	if !reflect.DeepEqual(normalize(a), normalize(b)) {
		t.Fatal("stores disagree")
	}
	var top uint64
	if err := db.QueryRowContext(ctxT(t), `SELECT max(id) FROM tyrin.verdict`).Scan(&top); err != nil {
		t.Fatal(err)
	}
	if seqA != top {
		t.Fatalf("seq %d != max(id) %d", seqA, top)
	}
	if h := a[id].History; len(h) != 1+n {
		t.Fatalf("history len %d", len(h))
	}
}

func TestHistoryOrderIsInsertOrder(t *testing.T) {
	db, cat, seed, _ := setup(t)
	s, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	id := undecided(cat, seed, 1)[0]
	base := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	// decided_at goes backwards; the last insert must still win (as in the JSONL log).
	for i, v := range []verdict.Verdict{verdict.VerdictKeep, verdict.VerdictCut, verdict.VerdictReplace} {
		if _, _, err := s.Record(ev(id, v, fmt.Sprint(i), base.Add(-time.Duration(i)*time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	snap, _ := s.Snapshot()
	st := snap[id]
	if st.V != verdict.VerdictReplace || len(st.History) != 3 {
		t.Fatalf("state %+v", st)
	}
	for i, e := range st.History {
		if e.Note != fmt.Sprint(i) {
			t.Fatalf("history[%d] = %+v", i, e)
		}
	}
	var view string
	if err := db.QueryRowContext(ctxT(t), `SELECT verdict FROM tyrin.current_verdict WHERE component_id = $1`, id).Scan(&view); err != nil {
		t.Fatal(err)
	}
	if view != string(verdict.VerdictReplace) {
		t.Fatalf("view says %q", view)
	}
	// Seed history order matches file order.
	byID := map[string][]verdict.Event{}
	for _, e := range seed {
		byID[e.ID] = append(byID[e.ID], e)
	}
	for sid, want := range byID {
		got := snap[sid].History
		if len(got) != len(want) {
			t.Fatalf("%s: %d events, want %d", sid, len(got), len(want))
		}
		for i := range want {
			if got[i].V != want[i].V || got[i].Note != want[i].Note || !got[i].At.Equal(want[i].At) {
				t.Fatalf("%s[%d]: %+v != %+v", sid, i, got[i], want[i])
			}
		}
	}
}

func TestAppendOnly(t *testing.T) {
	db, cat, seed, _ := setup(t)
	if _, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed); err != nil {
		t.Fatal(err)
	}
	// Since 075 the audit table references the verdicts, so a plain TRUNCATE
	// of them is refused before any trigger (0A000); with CASCADE it reaches
	// the triggers of both tables, which refuse it.
	for q, code := range map[string]string{
		`UPDATE tyrin.verdict SET note = 'x'`:        "23001",
		`DELETE FROM tyrin.verdict`:                  "23001",
		`TRUNCATE tyrin.verdict`:                     "0A000",
		`TRUNCATE tyrin.verdict CASCADE`:             "23001",
		`UPDATE tyrin.verdict_audit SET actor = 'x'`: "23001",
		`DELETE FROM tyrin.verdict_audit`:            "23001",
		`TRUNCATE tyrin.verdict_audit`:               "23001",
	} {
		_, err := db.ExecContext(ctxT(t), q)
		var pe *pq.Error
		if !errors.As(err, &pe) || string(pe.Code) != code {
			t.Fatalf("%s: err = %v, want code %s", q, err, code)
		}
	}
	if n := count(t, db, "tyrin.verdict"); n != len(seed) {
		t.Fatalf("rows = %d", n)
	}
	if n := count(t, db, "tyrin.verdict_audit"); n != len(seed) {
		t.Fatalf("audit rows = %d", n)
	}
}

func TestSnapshotSeesOtherWriter(t *testing.T) {
	db, cat, seed, dsn := setup(t)
	s1, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := wellstore.OpenSeeded(ctxT(t), openDB(t, dsn), cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	_, seq0 := s1.Snapshot()
	id := undecided(cat, seed, 1)[0]
	if _, _, err := s2.Record(ev(id, verdict.VerdictKeep, "from s2", time.Now())); err != nil {
		t.Fatal(err)
	}
	snap, seq := s1.Snapshot()
	if seq == seq0 || snap[id].Note != "from s2" {
		t.Fatalf("s1 stale: seq %d->%d, %+v", seq0, seq, snap[id])
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s1.Record(ev(id, verdict.VerdictCut, "", time.Now())); !errors.Is(err, wellstore.ErrClosed) {
		t.Fatalf("after close: %v", err)
	}
}

// The service runs as tyrin_svc (ADR-113 R2): it seeds and appends, and
// cannot rewrite, remove or unprotect a verdict, or create anything.
func TestServiceRoleBounds(t *testing.T) {
	admin, cat, seed, dsn := setup(t)
	pw := make([]byte, 16)
	if _, err := rand.Read(pw); err != nil {
		t.Fatal(err)
	}
	pass := hex.EncodeToString(pw)
	if _, err := admin.ExecContext(ctxT(t), "ALTER ROLE tyrin_svc PASSWORD "+pq.QuoteLiteral(pass)); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("tyrin_svc", pass)
	svc := openDB(t, u.String())
	s, err := wellstore.OpenSeeded(ctxT(t), svc, cat, seed)
	if err != nil {
		t.Fatalf("seed as tyrin_svc: %v", err)
	}
	id := undecided(cat, seed, 1)[0]
	if _, changed, err := s.Record(ev(id, verdict.VerdictKeep, "as svc", time.Now())); err != nil || !changed {
		t.Fatalf("record as tyrin_svc: %v %v", changed, err)
	}
	for _, q := range []string{
		`UPDATE tyrin.verdict SET note = 'x'`,
		`DELETE FROM tyrin.verdict`,
		`TRUNCATE tyrin.verdict`,
		`ALTER TABLE tyrin.verdict DISABLE TRIGGER verdict_no_update_delete`,
		`CREATE TABLE tyrin.extra (x int)`,
		`DELETE FROM tyrin.component`,
	} {
		_, err := svc.ExecContext(ctxT(t), q)
		var pe *pq.Error
		if !errors.As(err, &pe) || (pe.Code != "42501" && pe.Code != "23001") {
			t.Errorf("%s as tyrin_svc: err = %v, want refused", q, err)
		}
	}
	if n := count(t, admin, "tyrin.verdict"); n != len(seed)+1 {
		t.Fatalf("rows = %d, want %d", n, len(seed)+1)
	}
}

// A Well without 075 is refused: the service promises an audit row for every
// verdict, and without the table or its trigger there is none (ADR-113 R8).
func TestSchemaNeedsAudit(t *testing.T) {
	dsn := freshDB(t)
	db := openDB(t, dsn)
	cat := catalog(t)
	migrateFiles(t, db, dsn, "065_tyrin_roles.sql", "066_config_tyrin.sql")
	if _, err := wellstore.OpenSeeded(ctxT(t), db, cat, nil); !errors.Is(err, wellstore.ErrSchema) {
		t.Fatalf("before 075: %v, want ErrSchema", err)
	}
	migrateFiles(t, db, dsn, auditFile)
	if _, err := wellstore.OpenSeeded(ctxT(t), db, cat, nil); err != nil {
		t.Fatalf("after 075: %v", err)
	}
	for _, q := range []string{
		`ALTER TABLE tyrin.verdict DISABLE TRIGGER verdict_audit_insert`,
		`ALTER TABLE tyrin.verdict ENABLE TRIGGER verdict_audit_insert; ALTER TABLE tyrin.verdict_audit DISABLE TRIGGER verdict_audit_no_update_delete`,
	} {
		if _, err := db.ExecContext(ctxT(t), q); err != nil {
			t.Fatal(err)
		}
		if _, err := wellstore.OpenSeeded(ctxT(t), db, cat, nil); !errors.Is(err, wellstore.ErrSchema) {
			t.Fatalf("after %q: %v, want ErrSchema", q, err)
		}
	}
}

type auditRow struct {
	verdictID                                    int64
	item, old, new, actor, method, roles, dbRole string
	oldNull, noteChanged                         bool
	at                                           time.Time
}

func lastAudit(t *testing.T, db *sql.DB) auditRow {
	t.Helper()
	var r auditRow
	var old sql.NullString
	err := db.QueryRowContext(ctxT(t), `
SELECT verdict_id, component_id, old_verdict, new_verdict, note_changed, actor, auth_method, actor_roles, db_role, at
FROM tyrin.verdict_audit ORDER BY id DESC LIMIT 1`).Scan(&r.verdictID, &r.item, &old, &r.new, &r.noteChanged, &r.actor, &r.method, &r.roles, &r.dbRole, &r.at)
	if err != nil {
		t.Fatal(err)
	}
	r.old, r.oldNull = old.String, !old.Valid
	return r
}

// A changed verdict writes exactly one audit row, with the caller; an
// unchanged one writes none; the seed is marked as the seed.
func TestAuditOneRowPerChange(t *testing.T) {
	db, cat, seed, _ := setup(t)
	s, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "tyrin.verdict_audit"); n != len(seed) {
		t.Fatalf("audit rows after the seed = %d, want %d", n, len(seed))
	}
	if n := count(t, db, "tyrin.verdict_audit WHERE auth_method = 'seed'"); n != len(seed) {
		t.Fatalf("seed rows marked 'seed' = %d, want %d", n, len(seed))
	}
	var dbUser string
	if err := db.QueryRowContext(ctxT(t), `SELECT session_user`).Scan(&dbUser); err != nil {
		t.Fatal(err)
	}

	id := undecided(cat, seed, 1)[0]
	e := verdict.Event{ID: id, V: verdict.VerdictKeep, Note: "why", By: "stevie@example", At: time.Now().Add(-48 * time.Hour)}
	before := time.Now().Add(-time.Minute)
	if _, changed, err := s.RecordAs(e, verdict.Origin{Method: "session", Roles: []string{"operator", "admin"}}); err != nil || !changed {
		t.Fatalf("record: changed=%v err=%v", changed, err)
	}
	if n := count(t, db, "tyrin.verdict_audit"); n != len(seed)+1 {
		t.Fatalf("audit rows after one change = %d, want %d", n, len(seed)+1)
	}
	r := lastAudit(t, db)
	if r.actor != e.By || r.item != id || !r.oldNull || r.new != "keep" || !r.noteChanged {
		t.Fatalf("audit row = %+v", r)
	}
	if r.method != "session" || r.roles != "admin,operator" || r.dbRole != dbUser {
		t.Fatalf("audit row login = %q %q %q, want session, admin,operator, %s", r.method, r.roles, r.dbRole, dbUser)
	}
	if r.at.Before(before) {
		t.Fatalf("audit time %s is the writer's (%s), not the Well's", r.at, e.At)
	}
	var vid int64
	if err := db.QueryRowContext(ctxT(t), `SELECT max(id) FROM tyrin.verdict`).Scan(&vid); err != nil || vid != r.verdictID {
		t.Fatalf("audit row names verdict %d, the verdict is %d (%v)", r.verdictID, vid, err)
	}

	// The same verdict and note again: no verdict row, so no audit row.
	if _, changed, err := s.RecordAs(e, verdict.Origin{Method: "apikey"}); err != nil || changed {
		t.Fatalf("same again: changed=%v err=%v", changed, err)
	}
	if n := count(t, db, "tyrin.verdict_audit"); n != len(seed)+1 {
		t.Fatalf("audit rows after a no-op = %d", n)
	}

	// A second change by someone else, through an API key, with no roles named.
	e2 := verdict.Event{ID: id, V: verdict.VerdictCut, Note: "why", By: "muck", At: time.Now()}
	if _, changed, err := s.RecordAs(e2, verdict.Origin{Method: "apikey"}); err != nil || !changed {
		t.Fatalf("second: changed=%v err=%v", changed, err)
	}
	r = lastAudit(t, db)
	if r.actor != "muck" || r.old != "keep" || r.oldNull || r.new != "cut" || r.noteChanged || r.method != "apikey" || r.roles != "" {
		t.Fatalf("second audit row = %+v", r)
	}
	// Record, the store's plain form, says nothing of the login.
	if _, changed, err := s.Record(verdict.Event{ID: id, V: verdict.VerdictKeep, By: "it", At: time.Now()}); err != nil || !changed {
		t.Fatalf("plain: changed=%v err=%v", changed, err)
	}
	if r = lastAudit(t, db); r.method != "unknown" || r.actor != "it" {
		t.Fatalf("plain record audit row = %+v", r)
	}
	// A method that is not a short token is not written as given.
	if _, _, err := s.RecordAs(verdict.Event{ID: id, V: verdict.VerdictCut, By: "it", At: time.Now()}, verdict.Origin{Method: "x'; DROP TABLE tyrin.verdict; --", Roles: []string{"a,b", "ok"}}); err != nil {
		t.Fatal(err)
	}
	if r = lastAudit(t, db); r.method != "unknown" || r.roles != "ok" {
		t.Fatalf("hostile origin audit row = %+v", r)
	}
	if n, v := count(t, db, "tyrin.verdict_audit"), count(t, db, "tyrin.verdict"); n != v {
		t.Fatalf("audit rows %d, verdict rows %d", n, v)
	}

	// Audit reads newest first, bounded, with a cursor.
	rows, err := s.Audit(ctxT(t), 2, 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("Audit(2): %d rows, %v", len(rows), err)
	}
	if rows[0].ID <= rows[1].ID || rows[0].Item != id || rows[0].Actor != "it" || rows[0].New != verdict.VerdictCut || rows[0].Old == nil || *rows[0].Old != verdict.VerdictKeep {
		t.Fatalf("Audit rows = %+v", rows)
	}
	older, err := s.Audit(ctxT(t), 1000, rows[1].ID)
	if err != nil || len(older) != len(seed)+2 {
		t.Fatalf("Audit before %d: %d rows, %v; want %d", rows[1].ID, len(older), err, len(seed)+2)
	}
	for _, o := range older {
		if o.ID >= rows[1].ID {
			t.Fatalf("cursor returned row %d, not before %d", o.ID, rows[1].ID)
		}
	}
	if first := older[len(older)-1]; first.Method != "seed" || first.Old != nil {
		t.Fatalf("oldest row = %+v", first)
	}
	// A limit outside 1..MaxAuditPage is the bound, not zero rows and not
	// an error.
	for _, limit := range []int{wellstore.MaxAuditPage + 5000, 0, -3} {
		if all, err := s.Audit(ctxT(t), limit, 0); err != nil || len(all) != len(seed)+4 {
			t.Fatalf("Audit(%d): %d rows, %v", limit, len(all), err)
		}
	}
}

// The verdict and its audit row are one transaction: when the audit row
// cannot be written, Record fails and no verdict is added.
func TestAuditSameTransaction(t *testing.T) {
	db, cat, seed, _ := setup(t)
	s, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctxT(t), `ALTER TABLE tyrin.verdict_audit ADD CONSTRAINT it_block CHECK (actor <> 'blocked') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	id := undecided(cat, seed, 1)[0]
	_, seq0 := s.Snapshot()
	if _, changed, err := s.RecordAs(verdict.Event{ID: id, V: verdict.VerdictKeep, By: "blocked", At: time.Now()}, verdict.Origin{Method: "session"}); err == nil || changed {
		t.Fatalf("record with a refused audit row: changed=%v err=%v", changed, err)
	}
	if n := count(t, db, "tyrin.verdict"); n != len(seed) {
		t.Fatalf("verdict rows = %d, want %d: a verdict was kept without its audit row", n, len(seed))
	}
	if snap, seq := s.Snapshot(); seq != seq0 || snap[id].V != "" {
		t.Fatalf("snapshot moved: seq %d -> %d, %+v", seq0, seq, snap[id])
	}
}

// ReadCurrent is what the gate reads: every current, non-empty verdict, with
// no write and no catalog.
func TestReadCurrent(t *testing.T) {
	db, cat, seed, dsn := setup(t)
	if _, _, err := wellstore.ReadCurrent(ctxT(t), db); err != nil {
		t.Fatalf("empty schema: %v", err)
	}
	s, err := wellstore.OpenSeeded(ctxT(t), db, cat, seed)
	if err != nil {
		t.Fatal(err)
	}
	id := undecided(cat, seed, 1)[0]
	if _, _, err := s.Record(ev(id, verdict.VerdictCut, "", time.Now())); err != nil {
		t.Fatal(err)
	}
	cleared := seed[0].ID
	if _, _, err := s.Record(ev(cleared, verdict.VerdictNone, "cleared", time.Now())); err != nil {
		t.Fatal(err)
	}
	rows, vrows := count(t, db, "tyrin.verdict"), count(t, db, "tyrin.verdict_audit")
	got, seq, err := wellstore.ReadCurrent(ctxT(t), db)
	if err != nil {
		t.Fatal(err)
	}
	snap, wantSeq := s.Snapshot()
	want := map[string]string{}
	for k, st := range snap {
		if st.V != verdict.VerdictNone {
			want[k] = string(st.V)
		}
	}
	if !reflect.DeepEqual(got, want) || seq != wantSeq {
		t.Fatalf("ReadCurrent = %d verdicts seq %d, want %d seq %d", len(got), seq, len(want), wantSeq)
	}
	if got[id] != "cut" {
		t.Fatalf("%s = %q, want cut", id, got[id])
	}
	if _, ok := got[cleared]; ok {
		t.Fatalf("a cleared verdict (%s) is in the gate's set", cleared)
	}
	if count(t, db, "tyrin.verdict") != rows || count(t, db, "tyrin.verdict_audit") != vrows {
		t.Fatal("ReadCurrent wrote")
	}
	// A database without the schema is an error, never an empty set.
	if _, _, err := wellstore.ReadCurrent(ctxT(t), openDB(t, freshDB(t))); !errors.Is(err, wellstore.ErrSchema) {
		t.Fatalf("no schema: %v, want ErrSchema", err)
	}
	// It is within tyrin_svc's rights.
	pw := make([]byte, 16)
	if _, err := rand.Read(pw); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctxT(t), "ALTER ROLE tyrin_svc PASSWORD "+pq.QuoteLiteral(hex.EncodeToString(pw))); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(dsn)
	u.User = url.UserPassword("tyrin_svc", hex.EncodeToString(pw))
	if m, _, err := wellstore.ReadCurrent(ctxT(t), openDB(t, u.String())); err != nil || len(m) != len(want) {
		t.Fatalf("as tyrin_svc: %d verdicts, %v", len(m), err)
	}
}

// tyrin_svc reads the audit table and cannot write, change or remove a row
// of it: the rows are the database's.
func TestServiceRoleAuditBounds(t *testing.T) {
	admin, cat, seed, dsn := setup(t)
	pw := make([]byte, 16)
	if _, err := rand.Read(pw); err != nil {
		t.Fatal(err)
	}
	pass := hex.EncodeToString(pw)
	if _, err := admin.ExecContext(ctxT(t), "ALTER ROLE tyrin_svc PASSWORD "+pq.QuoteLiteral(pass)); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("tyrin_svc", pass)
	svc := openDB(t, u.String())
	s, err := wellstore.OpenSeeded(ctxT(t), svc, cat, seed)
	if err != nil {
		t.Fatalf("open as tyrin_svc: %v", err)
	}
	id := undecided(cat, seed, 1)[0]
	if _, changed, err := s.RecordAs(ev(id, verdict.VerdictKeep, "as svc", time.Now()), verdict.Origin{Method: "jwks", Roles: []string{"admin"}}); err != nil || !changed {
		t.Fatalf("record as tyrin_svc: %v %v", changed, err)
	}
	if r := lastAudit(t, admin); r.dbRole != "tyrin_svc" || r.method != "jwks" || r.actor != "it" {
		t.Fatalf("audit row = %+v", r)
	}
	if rows, err := s.Audit(ctxT(t), 5, 0); err != nil || len(rows) != 5 {
		t.Fatalf("tyrin_svc reads the audit: %d rows, %v", len(rows), err)
	}
	for _, q := range []string{
		`INSERT INTO tyrin.verdict_audit (verdict_id, component_id, new_verdict, note_changed, actor, auth_method, db_role) SELECT max(id) + 1000, '` + id + `', 'keep', false, 'forged', 'session', 'tyrin_svc' FROM tyrin.verdict`,
		`UPDATE tyrin.verdict_audit SET actor = 'x'`,
		`DELETE FROM tyrin.verdict_audit`,
		`TRUNCATE tyrin.verdict_audit`,
		`ALTER TABLE tyrin.verdict DISABLE TRIGGER verdict_audit_insert`,
		`DROP TRIGGER verdict_audit_insert ON tyrin.verdict`,
	} {
		_, err := svc.ExecContext(ctxT(t), q)
		var pe *pq.Error
		if !errors.As(err, &pe) || (pe.Code != "42501" && pe.Code != "23001") {
			t.Errorf("%s as tyrin_svc: err = %v, want refused", q, err)
		}
	}
	if n := count(t, admin, "tyrin.verdict_audit"); n != len(seed)+1 {
		t.Fatalf("audit rows = %d, want %d", n, len(seed)+1)
	}
}

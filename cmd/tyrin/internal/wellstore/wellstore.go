// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package wellstore keeps Tyrin's verdict log in the Well (PostgreSQL).
//
// It has the same semantics as verdict.Store: rows in tyrin.verdict are
// only appended, the latest row per component wins, and Record does not
// write when verdict and note are unchanged.
//
// Every row of tyrin.verdict gets one row in tyrin.verdict_audit from a
// trigger, in the same transaction (migration 075, ADR-113 R8): who, which
// verdict, when by the Well's clock. The store only says how the author
// logged in, as two transaction-local settings the trigger reads; it has no
// right to write an audit row itself.
//
// The package uses database/sql only. The caller opens the *sql.DB with a
// registered driver and owns it; Close does not close it.
//
// Schema: db/migrations/065_tyrin_roles.sql, 066_config_tyrin.sql and
// 075_config_tyrin_verdict_audit.sql (unheaded_config).
package wellstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"unheaded/cmd/tyrin/internal/verdict"
)

const (
	// CallTimeout bounds Record and Snapshot, which take no context.
	CallTimeout = 5 * time.Second
	// OpenTimeout bounds Open on top of the caller's context.
	OpenTimeout = 30 * time.Second

	maxSeedEvents = 100_000
	maxHistory    = 10_000  // rows per component
	maxRows       = 200_000 // rows per snapshot

	// MaxAuditPage is the most audit rows one Audit call returns.
	MaxAuditPage = 1000
)

// writeLockKey is the pg advisory lock taken by every transaction that
// inserts into tyrin.verdict (Record and seeding, through lockAs). One lock for all
// components keeps id order equal to commit order, so max(id) is a sound
// change marker. Value is "tyrin" in ASCII plus 0x0001.
const writeLockKey int64 = 0x0074797269_6e0001

var (
	// ErrSchema means the tyrin schema is missing or incomplete.
	ErrSchema = errors.New("wellstore: schema tyrin missing or incomplete: apply db/migrations/065, 066 and 075 (well-migrate)")
	// ErrClosed is returned after Close.
	ErrClosed = errors.New("wellstore: store closed")
)

// Store is the verdict log in the Well.
type Store struct {
	db     *sql.DB
	cat    *verdict.Catalog
	closed atomic.Bool

	mu     sync.Mutex // guards the three below
	cache  map[string]*verdict.State
	seq    uint64
	readAt time.Time // when the Well last said that cache is the present state
}

// OpenSeeded checks the schema, upserts cat into tyrin.component and
// tyrin.recommendation, and inserts seed into tyrin.verdict only if that
// table is empty. It is safe to call on every start and from several
// processes at once.
func OpenSeeded(ctx context.Context, db *sql.DB, cat *verdict.Catalog, seed []verdict.Event) (*Store, error) {
	if db == nil || cat == nil {
		return nil, errors.New("wellstore: nil db or catalog")
	}
	rubric, err := checkInputs(cat, seed)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, OpenTimeout)
	defer cancel()
	if err := checkSchema(ctx, db); err != nil {
		return nil, err
	}
	if err := sync0(ctx, db, cat, rubric, seed); err != nil {
		return nil, err
	}
	s := &Store{db: db, cat: cat}
	if _, _, err := s.SnapshotContext(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// checkInputs validates the catalog rubric and seed events without I/O.
func checkInputs(cat *verdict.Catalog, seed []verdict.Event) (rubric string, err error) {
	r, err := time.Parse(time.DateOnly, cat.Rubric)
	if err != nil {
		return "", fmt.Errorf("wellstore: rubric date %q: %w", cat.Rubric, err)
	}
	if len(seed) > maxSeedEvents {
		return "", fmt.Errorf("wellstore: %d seed events, limit %d", len(seed), maxSeedEvents)
	}
	for i, e := range seed {
		if err := e.Validate(cat.Known); err != nil {
			return "", fmt.Errorf("wellstore: seed event %d: %w", i, err)
		}
	}
	return r.Format(time.DateOnly), nil
}

// checkSchema needs the three tables and the append-only trigger (a verdict
// log that could be rewritten is not one), and the audit table's two
// triggers, the one that fills it and the one that keeps it (a verdict
// nobody is recorded as having given is not audited). A trigger on the audit
// table says the table is there.
func checkSchema(ctx context.Context, db *sql.DB) error {
	var ok bool
	err := db.QueryRowContext(ctx, `
SELECT to_regclass('tyrin.component') IS NOT NULL
   AND to_regclass('tyrin.recommendation') IS NOT NULL
   AND to_regclass('tyrin.verdict') IS NOT NULL
   AND EXISTS (SELECT 1 FROM pg_trigger
               WHERE tgrelid = to_regclass('tyrin.verdict')
                 AND tgname = 'verdict_no_update_delete' AND tgenabled = 'O')
   AND EXISTS (SELECT 1 FROM pg_trigger
               WHERE tgrelid = to_regclass('tyrin.verdict')
                 AND tgname = 'verdict_audit_insert' AND tgenabled = 'O')
   AND EXISTS (SELECT 1 FROM pg_trigger
               WHERE tgrelid = to_regclass('tyrin.verdict_audit')
                 AND tgname = 'verdict_audit_no_update_delete' AND tgenabled = 'O')`).Scan(&ok)
	if err != nil {
		return fmt.Errorf("wellstore: check schema: %w", err)
	}
	if !ok {
		return ErrSchema
	}
	return nil
}

// sync0 upserts the catalog and seeds verdicts in one transaction.
func sync0(ctx context.Context, db *sql.DB, cat *verdict.Catalog, rubric string, seed []verdict.Event) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("wellstore: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	// The seed's audit rows say they are the seed's, not a login's.
	if err := lockAs(ctx, tx, verdict.Origin{Method: OriginSeed}); err != nil {
		return err
	}

	comp, err := tx.PrepareContext(ctx, `
INSERT INTO tyrin.component (id, section, name, audit_note)
VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE
  SET section = EXCLUDED.section, name = EXCLUDED.name, audit_note = EXCLUDED.audit_note
  WHERE (tyrin.component.section, tyrin.component.name, tyrin.component.audit_note)
        IS DISTINCT FROM (EXCLUDED.section, EXCLUDED.name, EXCLUDED.audit_note)`)
	if err != nil {
		return fmt.Errorf("wellstore: prepare component: %w", err)
	}
	defer comp.Close()
	rec, err := tx.PrepareContext(ctx, `
INSERT INTO tyrin.recommendation (component_id, rubric, verdict, tier, reason)
VALUES ($1, $2::date, $3, $4, $5)
ON CONFLICT (component_id, rubric) DO UPDATE
  SET verdict = EXCLUDED.verdict, tier = EXCLUDED.tier, reason = EXCLUDED.reason
  WHERE (tyrin.recommendation.verdict, tyrin.recommendation.tier, tyrin.recommendation.reason)
        IS DISTINCT FROM (EXCLUDED.verdict, EXCLUDED.tier, EXCLUDED.reason)`)
	if err != nil {
		return fmt.Errorf("wellstore: prepare recommendation: %w", err)
	}
	defer rec.Close()

	for _, it := range cat.Items {
		note := sql.NullString{String: it.CN, Valid: it.CN != ""}
		if _, err := comp.ExecContext(ctx, it.ID, it.Sec, it.Name, note); err != nil {
			return fmt.Errorf("wellstore: upsert component %q: %w", it.ID, err)
		}
		r := cat.Recs[it.ID]
		if _, err := rec.ExecContext(ctx, it.ID, rubric, string(r.Verdict), string(r.Tier), r.Reason); err != nil {
			return fmt.Errorf("wellstore: upsert recommendation %q: %w", it.ID, err)
		}
	}

	var seeded bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tyrin.verdict)`).Scan(&seeded); err != nil {
		return fmt.Errorf("wellstore: check verdicts: %w", err)
	}
	if !seeded && len(seed) > 0 {
		ins, err := tx.PrepareContext(ctx, `
INSERT INTO tyrin.verdict (component_id, verdict, note, decided_by, decided_at)
VALUES ($1, $2, $3, $4, $5)`)
		if err != nil {
			return fmt.Errorf("wellstore: prepare seed: %w", err)
		}
		defer ins.Close()
		for i, e := range seed {
			if _, err := ins.ExecContext(ctx, e.ID, string(e.V), e.Note, e.By, e.At.UTC()); err != nil {
				return fmt.Errorf("wellstore: seed event %d: %w", i, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("wellstore: commit: %w", err)
	}
	return nil
}

// Close marks the store closed. The *sql.DB belongs to the caller and is
// left open.
func (s *Store) Close() error {
	s.closed.Store(true)
	return nil
}

// OriginSeed is the method recorded for the verdicts a fresh table is seeded
// with.
const OriginSeed = "seed"

// Source names this backend in an export.
func (s *Store) Source() string { return "well" }

// lockAs takes the write lock and tells the audit trigger how the author of
// the verdicts this transaction writes logged in, in one statement. The
// settings end with the transaction.
func lockAs(ctx context.Context, tx *sql.Tx, o verdict.Origin) error {
	method, roles := o.Clean()
	if _, err := tx.ExecContext(ctx, `
SELECT pg_advisory_xact_lock($1), set_config('tyrin.auth_method', $2, true), set_config('tyrin.actor_roles', $3, true)`,
		writeLockKey, method, roles); err != nil {
		return fmt.Errorf("wellstore: lock: %w", err)
	}
	return nil
}

// Record appends a verdict with CallTimeout and no origin: its audit row
// says "unknown" for how the author logged in. See RecordAsContext.
func (s *Store) Record(e verdict.Event) (verdict.State, bool, error) {
	return s.RecordAs(e, verdict.Origin{})
}

// RecordAs appends a verdict with CallTimeout. See RecordAsContext.
func (s *Store) RecordAs(e verdict.Event, o verdict.Origin) (verdict.State, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), CallTimeout)
	defer cancel()
	return s.RecordAsContext(ctx, e, o)
}

// RecordContext is RecordAsContext with no origin.
func (s *Store) RecordContext(ctx context.Context, e verdict.Event) (verdict.State, bool, error) {
	return s.RecordAsContext(ctx, e, verdict.Origin{})
}

// RecordAsContext appends a verdict. It is idempotent: an event that matches
// the current verdict and note is not written and changed=false is
// returned, as is clearing an item that has no verdict. A verdict that is
// written has its audit row from the database in the same transaction, with
// e.By as the actor and o as how they logged in; if that row cannot be
// written, neither is the verdict.
func (s *Store) RecordAsContext(ctx context.Context, e verdict.Event, o verdict.Origin) (st verdict.State, changed bool, err error) {
	if err := e.Validate(s.cat.Known); err != nil {
		return verdict.State{}, false, err
	}
	if s.closed.Load() {
		return verdict.State{}, false, ErrClosed
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return verdict.State{}, false, fmt.Errorf("wellstore: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	if err := lockAs(ctx, tx, o); err != nil {
		return verdict.State{}, false, err
	}
	var one int
	switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM tyrin.component WHERE id = $1`, e.ID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return verdict.State{}, false, fmt.Errorf("%w: not in tyrin.component", verdict.ErrUnknownID)
	case err != nil:
		return verdict.State{}, false, fmt.Errorf("wellstore: component: %w", err)
	}

	hist, err := history(ctx, tx, e.ID)
	if err != nil {
		return verdict.State{}, false, err
	}
	if n := len(hist); n > 0 && hist[n-1].V == e.V && hist[n-1].Note == e.Note {
		return fold(hist), false, nil
	} else if n == 0 && e.V == verdict.VerdictNone && e.Note == "" {
		return verdict.State{}, false, nil
	}
	if len(hist) >= maxHistory {
		return verdict.State{}, false, fmt.Errorf("wellstore: %q has %d verdicts, limit %d", e.ID, len(hist), maxHistory)
	}

	var at time.Time
	err = tx.QueryRowContext(ctx, `
INSERT INTO tyrin.verdict (component_id, verdict, note, decided_by, decided_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING decided_at`, e.ID, string(e.V), e.Note, e.By, e.At.UTC()).Scan(&at)
	if err != nil {
		return verdict.State{}, false, fmt.Errorf("wellstore: insert verdict: %w", err)
	}
	if err := tx.Commit(); err != nil { // the answer may be lost, and not the row
		return verdict.State{}, false, fmt.Errorf("%w: wellstore: commit: %w", verdict.ErrUnsure, err)
	}
	e.At = at.UTC()
	return fold(append(hist, e)), true, nil
}

func history(ctx context.Context, tx *sql.Tx, id string) ([]verdict.Event, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT verdict, note, decided_by, decided_at
FROM tyrin.verdict
WHERE component_id = $1
ORDER BY id
LIMIT $2`, id, maxHistory+1)
	if err != nil {
		return nil, fmt.Errorf("wellstore: history: %w", err)
	}
	defer rows.Close()
	var out []verdict.Event
	for rows.Next() {
		var v, note, by string
		var at time.Time
		if err := rows.Scan(&v, &note, &by, &at); err != nil {
			return nil, fmt.Errorf("wellstore: history scan: %w", err)
		}
		out = append(out, verdict.Event{ID: id, V: verdict.Verdict(v), Note: note, By: by, At: at.UTC()})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("wellstore: history: %w", err)
	}
	if len(out) > maxHistory {
		return nil, fmt.Errorf("wellstore: %q has more than %d verdicts", id, maxHistory)
	}
	return out, nil
}

// fold builds the state for one component from its history in id order.
func fold(hist []verdict.Event) verdict.State {
	if len(hist) == 0 {
		return verdict.State{}
	}
	last := hist[len(hist)-1]
	return verdict.State{V: last.V, Note: last.Note, By: last.By, At: last.At,
		History: append([]verdict.Event(nil), hist...)}
}

// Snapshot returns every current state and max(tyrin.verdict.id), with
// CallTimeout. On a database error it returns the last good snapshot;
// SnapshotAged says that it did, SnapshotContext returns the error.
func (s *Store) Snapshot() (map[string]verdict.State, uint64) {
	m, seq, _ := s.SnapshotAged()
	return m, seq
}

// SnapshotAged is Snapshot, and when the Well last answered if it does not
// answer now; the zero time says that it did.
func (s *Store) SnapshotAged() (map[string]verdict.State, uint64, time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), CallTimeout)
	defer cancel()
	m, seq, err := s.SnapshotContext(ctx)
	if err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return cloneAll(s.cache), s.seq, s.readAt
	}
	return m, seq, time.Time{}
}

// SnapshotContext returns every current state and max(tyrin.verdict.id).
// The full log is re-read only when max(id) has moved.
func (s *Store) SnapshotContext(ctx context.Context) (map[string]verdict.State, uint64, error) {
	if s.closed.Load() {
		return nil, 0, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var top uint64 // database/sql refuses a negative id here; ids are a bigserial
	if err := s.db.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM tyrin.verdict`).Scan(&top); err != nil {
		return nil, 0, fmt.Errorf("wellstore: max id: %w", err)
	}
	if s.cache != nil && top == s.seq {
		s.readAt = time.Now()
		return cloneAll(s.cache), s.seq, nil
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT id, component_id, verdict, note, decided_by, decided_at
FROM tyrin.verdict
ORDER BY id
LIMIT $1`, maxRows+1)
	if err != nil {
		return nil, 0, fmt.Errorf("wellstore: snapshot: %w", err)
	}
	defer rows.Close()
	state := map[string]*verdict.State{}
	var seq int64
	n := 0
	for rows.Next() {
		if n++; n > maxRows {
			return nil, 0, fmt.Errorf("wellstore: more than %d verdict rows", maxRows)
		}
		var id int64
		var cid, v, note, by string
		var at time.Time
		if err := rows.Scan(&id, &cid, &v, &note, &by, &at); err != nil {
			return nil, 0, fmt.Errorf("wellstore: snapshot scan: %w", err)
		}
		apply(state, verdict.Event{ID: cid, V: verdict.Verdict(v), Note: note, By: by, At: at.UTC()})
		seq = id
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("wellstore: snapshot: %w", err)
	}
	s.cache, s.seq, s.readAt = state, uint64(seq), time.Now()
	return cloneAll(state), s.seq, nil
}

// apply folds one event into state, as verdict.Store does on replay.
func apply(state map[string]*verdict.State, e verdict.Event) {
	st := state[e.ID]
	if st == nil {
		st = &verdict.State{}
		state[e.ID] = st
	}
	st.V, st.Note, st.By, st.At = e.V, e.Note, e.By, e.At
	st.History = append(st.History, e)
}

func cloneAll(in map[string]*verdict.State) map[string]verdict.State {
	out := make(map[string]verdict.State, len(in))
	for id, st := range in {
		c := *st
		c.History = append([]verdict.Event(nil), st.History...)
		out[id] = c
	}
	return out
}

// Audit returns at most limit rows of the audit table (1 to MaxAuditPage;
// anything else is MaxAuditPage), newest first; before > 0 returns only rows
// with a smaller id.
func (s *Store) Audit(ctx context.Context, limit int, before int64) ([]verdict.AuditRow, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	if limit < 1 || limit > MaxAuditPage {
		limit = MaxAuditPage
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, at, verdict_id, component_id, old_verdict, new_verdict, note_changed, actor, auth_method, actor_roles, db_role
FROM tyrin.verdict_audit
WHERE $1 <= 0 OR id < $1
ORDER BY id DESC
LIMIT $2`, before, limit)
	if err != nil {
		return nil, fmt.Errorf("wellstore: audit: %w", err)
	}
	defer rows.Close()
	out := []verdict.AuditRow{}
	for rows.Next() {
		var r verdict.AuditRow
		var old sql.NullString
		var nv string
		if err := rows.Scan(&r.ID, &r.At, &r.VerdictID, &r.Item, &old, &nv, &r.NoteChanged, &r.Actor, &r.Method, &r.Roles, &r.DBRole); err != nil {
			return nil, fmt.Errorf("wellstore: audit scan: %w", err)
		}
		r.At, r.New = r.At.UTC(), verdict.Verdict(nv)
		if old.Valid {
			v := verdict.Verdict(old.String)
			r.Old = &v
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("wellstore: audit: %w", err)
	}
	return out, nil
}

// ReadCurrent returns every item's current verdict that is not cleared, and
// max(tyrin.verdict.id): what a gate needs (tyrin check). It reads the view
// tyrin.current_verdict and writes nothing; it needs neither the catalog nor
// migration 075. A database without the view is ErrSchema, never an empty
// set.
func ReadCurrent(ctx context.Context, db *sql.DB) (map[string]string, uint64, error) {
	if db == nil {
		return nil, 0, errors.New("wellstore: nil db")
	}
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('tyrin.current_verdict') IS NOT NULL AND to_regclass('tyrin.verdict') IS NOT NULL`).Scan(&ok); err != nil {
		return nil, 0, fmt.Errorf("wellstore: check schema: %w", err)
	}
	if !ok {
		return nil, 0, ErrSchema
	}
	// One statement, so the set and its sequence number are one moment's.
	rows, err := db.QueryContext(ctx, `
SELECT c.component_id, c.verdict, (SELECT coalesce(max(id), 0) FROM tyrin.verdict)
FROM tyrin.current_verdict c
WHERE c.verdict <> ''
UNION ALL
SELECT NULL, NULL, (SELECT coalesce(max(id), 0) FROM tyrin.verdict)
LIMIT $1`, maxRows+2)
	if err != nil {
		return nil, 0, fmt.Errorf("wellstore: current verdicts: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	var seq uint64
	n := 0
	for rows.Next() {
		if n++; n > maxRows+1 {
			return nil, 0, fmt.Errorf("wellstore: more than %d current verdicts", maxRows)
		}
		var id, v sql.NullString
		if err := rows.Scan(&id, &v, &seq); err != nil {
			return nil, 0, fmt.Errorf("wellstore: current verdicts scan: %w", err)
		}
		if id.Valid {
			out[id.String] = v.String
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("wellstore: current verdicts: %w", err)
	}
	return out, seq, nil
}

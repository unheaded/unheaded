// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"unheaded/pkg/audit"
	"unheaded/pkg/audit/chain"
)

// chainLock is the advisory lock a writer holds from reading the newest row to
// the commit of its own. Every program that writes audit_events takes this
// number; two that do not would follow one row (a fork). The unique index on
// chain_seq (db/migrations/078) refuses the second of them.
const chainLock int64 = 0x756e_6865_6164_6564 // "unheaded"

// EnvLockTimeout is how long a writer waits for the others: a duration from
// 1ms to 30s. It stays under pkg/database's limit for a silent server
// (WELL_IO_TIMEOUT, 1m), so that a slow neighbour costs the event and not the
// connection.
const EnvLockTimeout = "WELL_AUDIT_LOCK_TIMEOUT"

// DefaultLockTimeout holds when EnvLockTimeout is not set.
const DefaultLockTimeout = 5 * time.Second

func lockTimeout() (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(EnvLockTimeout))
	if v == "" {
		return DefaultLockTimeout, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Millisecond || d > 30*time.Second {
		return 0, fmt.Errorf("%s=%q: want a duration from 1ms to 30s", EnvLockTimeout, v)
	}
	return d, nil
}

// ErrNotReproducible refuses an event whose stored row does not give the hash
// taken before it was stored: it could never be checked.
var ErrNotReproducible = errors.New("audit event does not give its hash when read back")

var _ audit.ChainStorage = (*DatabaseStorage)(nil)

// Chains implements audit.ChainStorage.
func (ds *DatabaseStorage) Chains() {}

// Store puts an event at the end of the chain and sets the event's hashes,
// place and predecessor.
func (ds *DatabaseStorage) Store(ctx context.Context, event *audit.AuditEvent) error {
	return ds.StoreBatch(ctx, []*audit.AuditEvent{event})
}

// StoreBatch puts events at the end of the chain in one transaction, in their
// order: all of them or none.
func (ds *DatabaseStorage) StoreBatch(ctx context.Context, events []*audit.AuditEvent) error {
	batch := make([]entry, 0, len(events))
	for _, event := range events {
		row, err := rowOf(event)
		if err != nil {
			return err
		}
		batch = append(batch, entry{row, event})
	}
	// Read committed: the statement after the lock has to see what the writer
	// before this one committed, whatever the role's default is.
	tx, err := ds.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", ds.lockTimeout.Milliseconds())); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, chainLock); err != nil {
		return fmt.Errorf("audit chain: waiting for the other writers: %w", err)
	}
	last, err := readHead(ctx, tx)
	if err != nil {
		return fmt.Errorf("audit chain: %w", err)
	}
	for _, e := range batch {
		if err := appendRow(ctx, tx, e.row, e.event, &last); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, e := range batch {
		e.event.PreviousHash, e.event.Hash = e.row.PreviousHash, e.row.Hash
		e.event.HashVersion, e.event.ChainSeq, e.event.ChainHash = chain.Version2, *e.row.Seq, *e.row.ChainHash
	}
	return nil
}

// entry is an event and the row it becomes.
type entry struct {
	row   *chain.Row
	event *audit.AuditEvent
}

func ptr[T any](v T) *T { return &v }

// optional is NULL for "".
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// rowOf is the event as a row, with no place yet.
func rowOf(event *audit.AuditEvent) (*chain.Row, error) {
	if !event.Timestamp.Equal(event.Timestamp.Truncate(time.Microsecond)) {
		return nil, fmt.Errorf("%w: %s", ErrTimestampPrecision, event.ID)
	}
	r := &chain.Row{
		ID: event.ID, OccurredAt: ptr(event.Timestamp.UnixMicro()), Type: string(event.Type), Severity: string(event.Severity),
		Action: event.Action, Outcome: string(event.Outcome), Details: "{}", Signature: event.Signature,
	}
	if event.Details != nil {
		details, err := json.Marshal(event.Details)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal details: %w", err)
		}
		r.Details = string(details)
	}
	if a := event.Actor; a != nil {
		r.ActorID, r.ActorType, r.ActorName = optional(a.ID), optional(a.Type), optional(a.Name)
	}
	if o := event.Resource; o != nil {
		r.ResourceID, r.ResourceType = optional(o.ID), optional(o.Type)
	}
	if s := event.Source; s != nil {
		r.SourceIP, r.SourceService, r.RequestID = optional(s.IP), optional(s.Service), optional(s.RequestID)
	}
	return r, nil
}

// head is the end of the chain: the newest row's hash and place, and the
// server's clock.
type head struct {
	hash string
	seq  int64
	now  int64
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readHead reads the end of the chain. Before the first version 2 row it is
// the last version 1 row, by the order its writers followed.
func readHead(ctx context.Context, q queryRower) (head, error) {
	const query = `SELECT (extract(epoch FROM clock_timestamp()) * 1000000)::bigint, coalesce(n.chain_seq, 0),
			coalesce(CASE WHEN n.chain_seq IS NULL THEN o.hash ELSE n.chain_hash END, '')
		FROM (SELECT 1) one
		LEFT JOIN (SELECT chain_seq, chain_hash FROM ` + Table + ` WHERE chain_seq IS NOT NULL ORDER BY chain_seq DESC LIMIT 1) n ON true
		LEFT JOIN (SELECT hash FROM ` + Table + ` WHERE chain_seq IS NULL ORDER BY occurred_at DESC, id DESC LIMIT 1) o ON true`
	var h head
	err := q.QueryRowContext(ctx, query).Scan(&h.now, &h.seq, &h.hash)
	return h, err
}

// appendRow gives r its place after last, hashes and inserts it, and holds the
// stored row to the hash.
func appendRow(ctx context.Context, tx *sql.Tx, r *chain.Row, event *audit.AuditEvent, last *head) error {
	last.seq++
	r.Version, r.Seq = ptr(int64(chain.Version2)), ptr(last.seq)
	r.RecordedAt, r.PreviousHash = ptr(last.now), last.hash
	v1 := *event
	v1.PreviousHash = last.hash
	r.Hash = v1.ComputeHash()
	hash, err := r.ComputeV2()
	if err != nil {
		return err
	}
	r.ChainHash = &hash

	const query = "INSERT INTO " + Table + " (" + columns + `)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16, $17, $18, $19, $20, $21, $22)
		RETURNING ` + rowColumns
	stored, err := scanRow(tx.QueryRowContext(ctx, query,
		r.ID, event.Timestamp, r.Type, r.Severity, r.Action, r.Outcome,
		r.ActorID, r.ActorType, r.ActorName,
		r.ResourceID, r.ResourceType,
		r.SourceIP, r.SourceService, r.RequestID,
		r.Details, r.PreviousHash, r.Hash, r.Signature,
		time.UnixMicro(last.now).UTC(), r.Version, r.Seq, r.ChainHash,
	))
	if err != nil {
		return err
	}
	if again, err := stored.ComputeV2(); err != nil || again != hash {
		return errors.Join(fmt.Errorf("%w: %s", ErrNotReproducible, r.ID), err)
	}
	last.hash = hash
	return nil
}

// rowColumns reads a chain.Row: the times as whole microseconds, so neither the
// session's time zone nor the driver has a part in the hash.
const rowColumns = `id, CASE WHEN isfinite(occurred_at) THEN (extract(epoch FROM occurred_at) * 1000000)::bigint END,
			event_type, severity, action, outcome,
			actor_id, actor_type, actor_name,
			resource_id, resource_type,
			source_ip, source_service, request_id,
			details::text, previous_hash, hash, signature,
			CASE WHEN isfinite(recorded_at) THEN (extract(epoch FROM recorded_at) * 1000000)::bigint END,
			hash_version, chain_seq, chain_hash`

func scanRow(row scanner) (*chain.Row, error) {
	var r chain.Row
	err := row.Scan(&r.ID, &r.OccurredAt, &r.Type, &r.Severity, &r.Action, &r.Outcome,
		&r.ActorID, &r.ActorType, &r.ActorName,
		&r.ResourceID, &r.ResourceType,
		&r.SourceIP, &r.SourceService, &r.RequestID,
		&r.Details, &r.PreviousHash, &r.Hash, &r.Signature,
		&r.RecordedAt, &r.Version, &r.Seq, &r.ChainHash)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// VerifyIntegrity checks the whole chain and says where it breaks. It reads
// one snapshot, a page at a time, and needs SELECT on the table alone. A
// broken chain is a report; the error is for one it could not read.
func (ds *DatabaseStorage) VerifyIntegrity(ctx context.Context, opt chain.Options) (*chain.Report, error) {
	tx, err := ds.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return chain.Verify(ctx, source{tx}, opt)
}

// source is chain.Source over one read-only transaction. The two streams are
// cursors, so a lookup can go between two pages on the same connection.
type source struct{ tx *sql.Tx }

func (s source) Legacy(ctx context.Context) (chain.Rows, error) {
	const declare = `DECLARE audit_legacy NO SCROLL CURSOR FOR SELECT ` + rowColumns + ` FROM ` + Table + ` WHERE chain_seq IS NULL ORDER BY occurred_at, id`
	_, err := s.tx.ExecContext(ctx, declare)
	return &pages{tx: s.tx, fetch: `FETCH FORWARD 500 FROM audit_legacy`}, err
}

func (s source) Chained(ctx context.Context) (chain.Rows, error) {
	const declare = `DECLARE audit_chained NO SCROLL CURSOR FOR SELECT ` + rowColumns + ` FROM ` + Table + ` WHERE chain_seq IS NOT NULL ORDER BY chain_seq, id`
	_, err := s.tx.ExecContext(ctx, declare)
	return &pages{tx: s.tx, fetch: `FETCH FORWARD 500 FROM audit_chained`}, err
}

func (s source) First(ctx context.Context) (*chain.Row, error) {
	const query = `SELECT ` + rowColumns + ` FROM ` + Table + ` WHERE chain_seq IS NOT NULL ORDER BY chain_seq, id LIMIT 1`
	return oneRow(s.tx.QueryRowContext(ctx, query))
}

func (s source) ByHash(ctx context.Context, hash string) (*chain.Row, error) {
	const query = `SELECT ` + rowColumns + ` FROM ` + Table + ` WHERE hash = $1::text OR chain_hash = $1::text LIMIT 1`
	return oneRow(s.tx.QueryRowContext(ctx, query, hash))
}

func (s source) Followers(ctx context.Context, hash string) (int, error) {
	const query = `SELECT count(*) FROM (SELECT 1 FROM ` + Table + ` WHERE previous_hash = $1 LIMIT 2) f`
	var n int
	err := s.tx.QueryRowContext(ctx, query, hash).Scan(&n)
	return n, err
}

func oneRow(row *sql.Row) (*chain.Row, error) {
	r, err := scanRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// pages reads a cursor.
type pages struct {
	tx    *sql.Tx
	fetch string
	page  []*chain.Row
}

// Next implements chain.Rows.
func (p *pages) Next(ctx context.Context) (*chain.Row, error) {
	if len(p.page) == 0 {
		if err := p.read(ctx); err != nil || len(p.page) == 0 {
			return nil, err
		}
	}
	r := p.page[0]
	p.page = p.page[1:]
	return r, nil
}

func (p *pages) read(ctx context.Context) error {
	rows, err := p.tx.QueryContext(ctx, p.fetch)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return err
		}
		p.page = append(p.page, r)
	}
	return rows.Err()
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"unheaded/pkg/audit"
	"unheaded/pkg/audit/chain"
)

// EnvLockTimeout is how long a writer waits for the others: a duration from
// 1ms to 30s. It stays under pkg/database's limit for a silent server
// (WELL_IO_TIMEOUT, 1m), so that a slow neighbour costs the event and not the
// connection.
const EnvLockTimeout = "WELL_AUDIT_LOCK_TIMEOUT"

// DefaultLockTimeout holds when EnvLockTimeout is not set.
const DefaultLockTimeout = 5 * time.Second

// EnvMaxDetails is how many bytes of JSON one event's details may be, 4096 to
// 131072; what is over it is kept as its size and hash (chain.RowOf).
const EnvMaxDetails = "WELL_AUDIT_MAX_DETAILS"

func maxDetails() (int, error) {
	v := strings.TrimSpace(os.Getenv(EnvMaxDetails))
	if v == "" {
		return chain.DefaultMaxDetails, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 4096 || n > 1<<17 {
		return 0, fmt.Errorf("%s=%q: want a number of bytes, 4096 to 131072", EnvMaxDetails, v)
	}
	return n, nil
}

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
// taken before it was stored: it could never be checked. No content does that
// (chain.RowOf); a table that changes what it is given does.
var ErrNotReproducible = errors.New("audit event does not give its hash when read back")

var _ audit.ChainStorage = (*DatabaseStorage)(nil)

// Chains implements audit.ChainStorage.
func (ds *DatabaseStorage) Chains() {}

// Store puts an event at the end of the chain and sets the event's id, hashes,
// place and predecessor to what is stored. What the event says never refuses it
// (chain.RowOf): an error is the Well's, not the content's.
func (ds *DatabaseStorage) Store(ctx context.Context, event *audit.AuditEvent) error {
	return ds.StoreBatch(ctx, []*audit.AuditEvent{event})
}

// StoreBatch puts events at the end of the chain in one transaction, in their
// order: all of them or none.
//
// A program that is held up for three seconds between the two calls has lost its
// connection to the others' sake (078). Nothing is stored then, so it is tried
// once more.
func (ds *DatabaseStorage) StoreBatch(ctx context.Context, events []*audit.AuditEvent) error {
	committing, err := ds.storeBatch(ctx, events)
	if err != nil && !committing && ctx.Err() == nil && lostConnection(err) {
		_, err = ds.storeBatch(ctx, events)
	}
	return err
}

// lostConnection reports whether the server or the network ended the connection.
func lostConnection(err error) bool {
	var e *pq.Error
	if errors.As(err, &e) {
		return e.Code == "25P03" || e.Code.Class() == "08" || e.Code == "57P01"
	}
	var network net.Error
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &network) && !network.Timeout()
}

// betweenCalls stands where a held up program stops. Tests replace it.
var betweenCalls = func() {}

// storeBatch says whether it had come to the commit, whose outcome an error
// leaves open.
func (ds *DatabaseStorage) storeBatch(ctx context.Context, events []*audit.AuditEvent) (committing bool, err error) {
	type entry struct {
		event *audit.AuditEvent
		row   *chain.Row
	}
	batch := make([]entry, 0, len(events))
	for _, event := range events {
		if event == nil {
			return false, errors.New("audit storage: no event")
		}
		batch = append(batch, entry{event, chain.RowOf(event, ds.maxDetails)})
	}
	// Read committed: the read after the lock has to see what the writer before
	// this one committed, whatever the role's default is.
	tx, err := ds.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", ds.lockTimeout.Milliseconds())); err != nil {
		return false, err
	}
	var now, seq int64
	var last string
	if err := tx.QueryRowContext(ctx, `SELECT head_now, head_seq, head_hash FROM audit_chain_head()`).Scan(&now, &seq, &last); err != nil {
		return false, fmt.Errorf("audit chain: its end, and the lock on it: %w", err)
	}
	betweenCalls()
	for _, e := range batch {
		r := e.row
		seq++
		if err := r.Place(seq, last, now); err != nil {
			return false, err
		}
		if err := appendRow(ctx, tx, r); err != nil {
			return false, err
		}
		last = *r.ChainHash
	}
	if err := tx.Commit(); err != nil {
		return true, err
	}
	for _, e := range batch {
		event, r := e.event, e.row
		event.ID, event.PreviousHash, event.Hash = r.ID, r.PreviousHash, r.Hash
		event.HashVersion, event.ChainSeq, event.ChainHash = chain.Version2, *r.Seq, *r.ChainHash
	}
	return true, nil
}

// trailLogins are the logins of the audit trail and the one service each may record
// for: audit_chain_append (db/migrations/078) holds them to it.
var trailLogins = map[string]string{"audit_writer": "zhen-agentd", "audit_writer_claude": "zhen-claude"}

// MayAppend says whether this login may write the trail for service, for a
// program to ask at its start and not to learn at its first record. variable is
// where the program has its login from: both writers read one of the same name,
// so the error says it.
func (ds *DatabaseStorage) MayAppend(ctx context.Context, service, variable string) error {
	var may bool
	var login string
	if err := ds.db.QueryRowContext(ctx, `SELECT session_user, has_function_privilege('audit_chain_head()', 'EXECUTE')`).Scan(&login, &may); err != nil {
		return fmt.Errorf("%w: %v", ErrSchema, err)
	}
	return checkWriter(login, may, service, variable)
}

func checkWriter(login string, may bool, service, variable string) error {
	takes := "a login of its own"
	for l, s := range trailLogins {
		if s == service {
			takes = l
		}
	}
	own, known := trailLogins[login]
	switch {
	case !may:
		return fmt.Errorf("%s holds the Well login %s, which may not write the audit trail: it takes %s (db/migrations/078)", variable, login, takes)
	case known && own != service:
		return fmt.Errorf("%s holds the Well login %s, which records for %s and not for %s: it takes %s (db/migrations/078)", variable, login, own, service, takes)
	}
	return nil
}

// appendRow inserts r at the end of the chain and holds the stored row to its
// hash. An id that is there already does not keep the event out: it gets one
// that says so.
func appendRow(ctx context.Context, tx *sql.Tx, r *chain.Row) error {
	const query = rowHead + `audit_chain_append($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16, $17, $18, $19, $20::smallint, $21, $22)` + rowTail
	insert := func() (*chain.Row, error) {
		return scanRow(tx.QueryRowContext(ctx, query,
			r.ID, time.UnixMicro(*r.OccurredAt).UTC(), r.Type, r.Severity, r.Action, r.Outcome,
			r.ActorID, r.ActorType, r.ActorName,
			r.ResourceID, r.ResourceType,
			r.SourceIP, r.SourceService, r.RequestID,
			r.Details, r.PreviousHash, r.Hash, r.Signature,
			time.UnixMicro(*r.RecordedAt).UTC(), r.Version, r.Seq, r.ChainHash,
		))
	}
	stored, err := insert()
	if errors.Is(err, sql.ErrNoRows) {
		if err := r.Again(); err != nil {
			return err
		}
		stored, err = insert()
	}
	if err != nil {
		return err
	}
	if again, err := stored.ComputeV2(); err != nil || again != *r.ChainHash {
		return errors.Join(fmt.Errorf("%w: %s", ErrNotReproducible, r.ID), err)
	}
	return nil
}

// headHash is the hash the next row will follow.
func (ds *DatabaseStorage) headHash(ctx context.Context) (string, error) {
	const query = `SELECT coalesce(CASE WHEN n.chain_seq IS NULL THEN o.hash ELSE n.chain_hash END, '')
		FROM (SELECT 1) one
		LEFT JOIN (SELECT chain_seq, chain_hash FROM ` + Table + ` WHERE chain_seq IS NOT NULL ORDER BY chain_seq DESC LIMIT 1) n ON true
		LEFT JOIN (SELECT hash FROM ` + Table + ` WHERE chain_seq IS NULL ORDER BY occurred_at DESC, id DESC LIMIT 1) o ON true`
	var hash string
	err := ds.db.QueryRowContext(ctx, query).Scan(&hash)
	return hash, err
}

// rowHead and rowTail read a chain.Row from what stands between them (e). The
// times are whole microseconds, so neither the session's time zone nor the
// driver has a part in the hash.
//
// A row that would end the check is not read: a time that does not fit, JSON
// nested so deep or so large that the server or this program could not hold it
// (078 takes none, but a row from before it may be so, and the owner's hand has
// no limit). It comes with what is left of it short, why, and
// a hash over the whole row, so that a mark on it is a mark on that row.
const (
	rowHead = `SELECT left(e.id, 1024),
			CASE WHEN u.why IS NULL THEN (extract(epoch FROM e.occurred_at) * 1000000)::bigint END,
			e.event_type, e.severity, CASE WHEN u.why IS NULL THEN e.action ELSE '' END, e.outcome,
			CASE WHEN u.why IS NULL THEN e.actor_id END, CASE WHEN u.why IS NULL THEN e.actor_type END, CASE WHEN u.why IS NULL THEN e.actor_name END,
			CASE WHEN u.why IS NULL THEN e.resource_id END, CASE WHEN u.why IS NULL THEN e.resource_type END,
			CASE WHEN u.why IS NULL THEN e.source_ip END, CASE WHEN u.why IS NULL THEN e.source_service END, CASE WHEN u.why IS NULL THEN e.request_id END,
			CASE WHEN u.why IS NULL THEN e.details::text ELSE '' END, left(e.previous_hash, 1024), e.hash, CASE WHEN u.why IS NULL THEN e.signature ELSE '' END,
			CASE WHEN ` + goodRecorded + ` THEN (extract(epoch FROM e.recorded_at) * 1000000)::bigint END,
			e.hash_version, e.chain_seq, e.chain_hash,
			coalesce(u.why || '; hash ' || hash_record_extended(e, 0), '')
		FROM `
	rowTail = ` e CROSS JOIN LATERAL (SELECT CASE
			WHEN NOT (` + goodOccurred + `) THEN 'occurred_at is outside the years 1 to 9999'
			WHEN NOT (` + goodRecorded + `) THEN 'recorded_at is outside the years 1 to 9999'
			WHEN octet_length(e.id) + octet_length(e.action) + octet_length(e.previous_hash) + octet_length(e.signature) + octet_length(concat(e.actor_id, e.actor_type,
				e.actor_name, e.resource_id, e.resource_type, e.source_ip, e.source_service, e.request_id)) > 262144 THEN 'its texts are over 256 KiB'
			WHEN jsonb_path_exists(e.details, '$.**{41 to last}') THEN 'details are nested deeper than 40'
			WHEN jsonb_path_exists(e.details, '$.** ? (@.type() == "number" && (@ >= 1e41 || @ <= -1e41 || (@ < 1e-41 && @ > -1e-41 && @ != 0)))') THEN 'details hold a number past 1e41'
			WHEN octet_length(e.details::text) > 1048576 THEN 'details are over 1 MiB as text'
			END AS why OFFSET 0) u`
	goodOccurred = `e.occurred_at >= '0001-01-01 00:00:00+00' AND e.occurred_at < '10000-01-01 00:00:00+00'`
	goodRecorded = `e.recorded_at >= '0001-01-01 00:00:00+00' AND e.recorded_at < '10000-01-01 00:00:00+00'`
	rowsOfTable  = rowHead + Table + rowTail
)

func scanRow(row scanner) (*chain.Row, error) {
	var r chain.Row
	err := row.Scan(&r.ID, &r.OccurredAt, &r.Type, &r.Severity, &r.Action, &r.Outcome,
		&r.ActorID, &r.ActorType, &r.ActorName,
		&r.ResourceID, &r.ResourceType,
		&r.SourceIP, &r.SourceService, &r.RequestID,
		&r.Details, &r.PreviousHash, &r.Hash, &r.Signature,
		&r.RecordedAt, &r.Version, &r.Seq, &r.ChainHash, &r.Unreadable)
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
	const declare = `DECLARE audit_legacy NO SCROLL CURSOR FOR ` + rowsOfTable + ` WHERE e.chain_seq IS NULL ORDER BY e.occurred_at, e.id`
	_, err := s.tx.ExecContext(ctx, declare)
	return &pages{tx: s.tx, fetch: `FETCH FORWARD 10 FROM audit_legacy`}, err
}

func (s source) Chained(ctx context.Context) (chain.Rows, error) {
	const declare = `DECLARE audit_chained NO SCROLL CURSOR FOR ` + rowsOfTable + ` WHERE e.chain_seq IS NOT NULL ORDER BY e.chain_seq, e.id`
	_, err := s.tx.ExecContext(ctx, declare)
	return &pages{tx: s.tx, fetch: `FETCH FORWARD 10 FROM audit_chained`}, err
}

func (s source) First(ctx context.Context) (*chain.Row, error) {
	const query = rowsOfTable + ` WHERE e.chain_seq IS NOT NULL ORDER BY e.chain_seq, e.id LIMIT 1`
	return oneRow(s.tx.QueryRowContext(ctx, query))
}

func (s source) ByHash(ctx context.Context, hash string) (*chain.Row, error) {
	const query = rowsOfTable + ` WHERE e.hash = $1::text OR e.chain_hash = $1::text LIMIT 1`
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

// pages reads a cursor, ten rows at a time: a row is 1.3 MiB at most, and
// the daily check has 256 MiB.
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

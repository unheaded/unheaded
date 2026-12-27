// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

// ERDA 5.4's partition trigger (WELL-ERDA-AUDIT-2026-10-13.md §5.4).
const (
	partitionRows     = 1_000_000
	partitionBytes    = 1 << 30
	partitionLeadDays = 90
)

const day = 24 * time.Hour

// verdict is one partition check, stored as retention_runs.detail.
type verdict struct {
	Rows        int64      `json:"rows"`
	Bytes       int64      `json:"bytes"`
	Oldest      *time.Time `json:"oldest,omitempty"`
	PartitionBy *time.Time `json:"partition_by,omitempty"`
	Partitioned bool       `json:"partitioned,omitempty"`
	Past        []string   `json:"past,omitempty"` // partitions wholly past the online age: to detach and archive
	Due         bool       `json:"due"`
	Reason      string     `json:"reason,omitempty"`
}

// result is one class in one run: a retention_runs row.
type result struct {
	Class, Table, Action string
	Started, Finished    time.Time
	Cutoff               *time.Time
	Eligible             int64
	Deleted              int64
	Archived             int64
	Held                 int64
	Blanked              int64
	Lapsed               int64 // pending rows past expires_at: expired by this run, or waiting (dry run, hold)
	Redactions           int
	Verdict              *verdict
	Err                  string
}

func cutoff(now time.Time, days int) time.Time { return now.Add(-time.Duration(days) * day) }

// partitionVerdict applies the trigger: due at 1 M rows, at 1 GB, or once
// the oldest row is within 90 days of the online age (partition_by).
func partitionVerdict(now time.Time, rows, bytes int64, oldest *time.Time, onlineDays int) verdict {
	v := verdict{Rows: rows, Bytes: bytes, Oldest: oldest}
	var why []string
	if rows >= partitionRows {
		why = append(why, fmt.Sprintf("%d rows >= %d", rows, partitionRows))
	}
	if bytes >= partitionBytes {
		why = append(why, fmt.Sprintf("%d bytes >= 1 GiB", bytes))
	}
	if oldest != nil && onlineDays > 0 {
		by := oldest.Add(time.Duration(onlineDays-partitionLeadDays) * day)
		v.PartitionBy = &by
		if !now.Before(by) {
			why = append(why, fmt.Sprintf("oldest row %s is within %d days of the %d-day online age",
				oldest.UTC().Format("2006-01-02"), partitionLeadDays, onlineDays))
		}
	}
	v.Due = len(why) > 0
	v.Reason = strings.Join(why, "; ")
	return v
}

// partition is one time partition of a table: its name and the exclusive end
// of its range.
type partition struct {
	Name string
	To   time.Time
}

// partitionedVerdict is the check for a table that has partitions: due when
// the last one ends within 90 days, when the default partition holds a row,
// or when a whole partition is past the online age. Size no longer counts.
func partitionedVerdict(now time.Time, rows, bytes int64, oldest *time.Time, onlineDays int, parts []partition, stray bool) verdict {
	v := verdict{Rows: rows, Bytes: bytes, Oldest: oldest, Partitioned: true}
	var why []string
	var last partition
	for _, p := range parts {
		if p.To.After(last.To) {
			last = p
		}
		if onlineDays > 0 && !now.Before(p.To.Add(time.Duration(onlineDays)*day)) {
			v.Past = append(v.Past, p.Name)
		}
	}
	switch {
	case len(parts) == 0:
		why = append(why, "no partitions")
	case last.To.Before(now.Add(partitionLeadDays * day)):
		why = append(why, fmt.Sprintf("the last partition, %s, ends %s: less than %d days ahead",
			last.Name, last.To.UTC().Format("2006-01-02"), partitionLeadDays))
	}
	if stray {
		why = append(why, "the default partition holds rows")
	}
	if len(v.Past) > 0 {
		why = append(why, fmt.Sprintf("past the %d-day online age, to detach and archive: %s", onlineDays, strings.Join(v.Past, ", ")))
	}
	v.Due = len(why) > 0
	v.Reason = strings.Join(why, "; ")
	return v
}

// runner executes classes against the databases and records each.
type runner struct {
	app, ops    *sql.DB
	zhen        *sql.DB // unheaded_zhen (ADR-149); nil when no class needs it or the connect failed
	zhenMissing bool    // the connect said SQLSTATE 3D000: the module is not installed
	zhenErr     error   // any other connect failure
	logLine     func(string, ...any)
	dryRun      bool
	batch       int
	stmtTimeout time.Duration
	runID, host string
	now         func() time.Time
}

func (r *runner) db(name string) *sql.DB {
	switch name {
	case dbApp:
		return r.app
	case dbZhen:
		return r.zhen
	}
	return r.ops
}

// errZhenNotInstalled: the connect to unheaded_zhen was refused with
// SQLSTATE 3D000 (invalid_catalog_name). Only that means the module is not
// installed here (or not yet moved, ADR-149).
var errZhenNotInstalled = errors.New("the Zhen module is not installed here (SQLSTATE 3D000)")

// isInvalidCatalog reports SQLSTATE 3D000 anywhere in err's chain.
func isInvalidCatalog(err error) bool {
	var st interface{ SQLState() string }
	return errors.As(err, &st) && st.SQLState() == "3D000"
}

// openZhen connects to unheaded_zhen. SQLSTATE 3D000 from the connect means
// the module is not installed: r.zhenMissing, one log line, no card held.
// Any other failure is kept in r.zhenErr: every class that needs the
// database (its own classes, and the board's purge, which holds cards by
// Zhen's runs) fails with it. A transient failure never reads as "nothing
// to hold" (REV-3, independent review 2026-11-15).
func (r *runner) openZhen(ctx context.Context, connect func(context.Context) (*sql.DB, error)) {
	db, err := connect(ctx)
	switch {
	case err == nil:
		r.zhen = db
	case isInvalidCatalog(err):
		r.zhenMissing = true
		r.logf("well-retention: %s: %v (Zhen classes fail; no card is held by a run)", dbZhen, err)
	default:
		r.zhenErr = err
		r.logf("well-retention: %s: %v (every class that needs it fails)", dbZhen, err)
	}
}

// zhenUnavailable is why r.zhen is nil.
func (r *runner) zhenUnavailable() error {
	switch {
	case r.zhenErr != nil:
		return fmt.Errorf("connect %s: %w", dbZhen, r.zhenErr)
	case r.zhenMissing:
		return fmt.Errorf("%s: %w", dbZhen, errZhenNotInstalled)
	}
	return fmt.Errorf("no connection to %s", dbZhen)
}

// heldCards returns the cards a Zhen run names: such a card is never
// purged (runs are never deleted, and the run is the record). read is the
// query on unheaded_zhen. Only errZhenNotInstalled (the connect's SQLSTATE
// 3D000) holds nothing, with one line in logf. Any other failure, a missing
// table included, is an error, never an empty hold.
func heldCards(ctx context.Context, read func(context.Context) ([]string, error), logf func(string, ...any)) ([]string, error) {
	ids, err := read(ctx)
	if err == nil {
		return ids, nil
	}
	if errors.Is(err, errZhenNotInstalled) {
		logf("well-retention: no Zhen runs to hold cards (%v)", err)
		return []string{}, nil
	}
	return nil, fmt.Errorf("read the cards Zhen runs name: %w", err)
}

// logf writes one diagnostic line (stderr in main); quiet when unset.
func (r *runner) logf(format string, args ...any) {
	if r.logLine != nil {
		r.logLine(format, args...)
	}
}

// readHeldCards is heldCards' query on r.zhen; with r.zhen nil it returns
// why (zhenUnavailable).
func (r *runner) readHeldCards(ctx context.Context) ([]string, error) {
	if r.zhen == nil {
		return nil, r.zhenUnavailable()
	}
	rows, err := r.zhen.QueryContext(ctx, `SELECT DISTINCT card_id FROM zhen_agent_runs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if ids == nil {
		ids = []string{}
	}
	return ids, rows.Err()
}

// runClass runs one class and records it in retention_runs; a failure to
// record is a failure of the class.
func (r *runner) runClass(ctx context.Context, c Class) result {
	res := result{Class: c.Name, Table: c.Table, Action: c.Action, Started: r.now()}
	err := r.do(ctx, c, &res)
	res.Finished = r.now()
	if err != nil {
		res.Err = clip(err.Error(), 512)
	}
	if rerr := r.record(ctx, res); rerr != nil {
		msg := "record retention_runs: " + rerr.Error()
		if res.Err != "" {
			msg = res.Err + "; " + msg
		}
		res.Err = clip(msg, 512)
	}
	return res
}

func (r *runner) do(ctx context.Context, c Class, res *result) error {
	tg := targets[c.Table]
	db := r.db(tg.db)
	if db == nil {
		if tg.db == dbZhen {
			return r.zhenUnavailable()
		}
		return fmt.Errorf("no connection to %s", tg.db)
	}
	if c.Action == actionPartitionCheck {
		return r.partitionCheck(ctx, db, c, tg, res)
	}
	cut := cutoff(res.Started, c.OnlineDays)
	res.Cutoff = &cut
	var held []string
	if tg.heldCards {
		ids, err := heldCards(ctx, r.readHeldCards, r.logf)
		if err != nil {
			return err
		}
		held = ids
	}
	var err error
	switch {
	case c.Action == actionPurgeFunction:
		err = db.QueryRowContext(ctx, tg.count).Scan(&res.Eligible)
	case tg.heldCards:
		err = db.QueryRowContext(ctx, tg.count, cut, pq.Array(held)).Scan(&res.Eligible)
	default:
		err = db.QueryRowContext(ctx, tg.count, cut).Scan(&res.Eligible)
	}
	if err != nil {
		return fmt.Errorf("count: %w", err)
	}
	if tg.held != "" {
		args := []any{cut}
		if tg.heldCards {
			args = append(args, pq.Array(held))
		}
		if err := db.QueryRowContext(ctx, tg.held, args...).Scan(&res.Held); err != nil {
			return fmt.Errorf("count held: %w", err)
		}
	}
	if tg.expireCount != "" {
		if err := db.QueryRowContext(ctx, tg.expireCount).Scan(&res.Lapsed); err != nil {
			return fmt.Errorf("count lapsed: %w", err)
		}
	}
	if c.Hold {
		res.Action = actionHeld
		res.Held += res.Eligible
		return nil
	}
	if r.dryRun {
		return nil
	}
	switch c.Action {
	case actionPurge:
		return r.purge(ctx, db, tg, cut, res)
	case actionPurgeFunction:
		return r.inTx(ctx, db, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, tg.purgeFn).Scan(&res.Deleted)
		})
	case actionBlankFunction:
		if tg.expireFn != "" {
			res.Lapsed = 0
			if err := r.expire(ctx, db, tg, res); err != nil {
				return err
			}
		}
		return r.blank(ctx, db, tg, cut, res)
	case actionArchivePurge:
		return r.archivePurge(ctx, db, c, tg, cut, held, res)
	}
	return fmt.Errorf("action %q has no executor", c.Action)
}

func (r *runner) partitionCheck(ctx context.Context, db *sql.DB, c Class, tg target, res *result) error {
	var rows, bytes int64
	var partitioned bool
	if err := db.QueryRowContext(ctx, sizeQuery, c.Table).Scan(&rows, &bytes, &partitioned); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("table %s does not exist in %s (migration not applied?)", c.Table, tg.db)
		}
		return fmt.Errorf("size: %w", err)
	}
	var oldest sql.NullTime
	if err := db.QueryRowContext(ctx, tg.oldest).Scan(&oldest); err != nil {
		return fmt.Errorf("oldest row: %w", err)
	}
	var o *time.Time
	if oldest.Valid {
		t := oldest.Time.UTC()
		o = &t
	}
	var v verdict
	if partitioned {
		parts, stray, err := readPartitions(ctx, db, c.Table)
		if err != nil {
			return fmt.Errorf("partitions: %w", err)
		}
		v = partitionedVerdict(res.Started, rows, bytes, o, c.OnlineDays, parts, stray)
	} else {
		v = partitionVerdict(res.Started, rows, bytes, o, c.OnlineDays)
	}
	res.Verdict = &v
	return nil
}

// readPartitions lists table's time partitions from the catalog and says
// whether its default partition holds a row. A bound that is not one
// timestamp range is an error: a check that cannot read the bounds must not
// report that all is well.
func readPartitions(ctx context.Context, db *sql.DB, table string) (parts []partition, stray bool, err error) {
	rows, err := db.QueryContext(ctx, partitionsQuery, table)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }() // read to the end; rows.Err is checked
	def := ""
	for rows.Next() {
		var name string
		var isDefault bool
		var to sql.NullTime
		if err := rows.Scan(&name, &isDefault, &to); err != nil {
			return nil, false, err
		}
		switch {
		case isDefault:
			def = name
		case !to.Valid:
			return nil, false, fmt.Errorf("%s: the upper bound is not a timestamp", name)
		default:
			parts = append(parts, partition{Name: name, To: to.Time.UTC()})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if def == "" {
		return parts, false, nil
	}
	// The grant to read the default partition's age column is 061's.
	q := targets[table].stray
	if q == "" {
		return nil, false, fmt.Errorf("%s has a default partition and the job has no query for it", table)
	}
	if err := db.QueryRowContext(ctx, q).Scan(&stray); err != nil {
		return nil, false, err
	}
	return parts, stray, nil
}

// inTx runs fn in a transaction with the run's statement timeout.
func (r *runner) inTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := r.setTimeout(ctx, tx); err != nil {
		_ = tx.Rollback() // the timeout error is the one returned
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback() // fn's error is the one returned
		return err
	}
	return tx.Commit()
}

func (r *runner) setTimeout(ctx context.Context, tx *sql.Tx) error {
	ms := fmt.Sprintf("%d", r.stmtTimeout.Milliseconds())
	_, err := tx.ExecContext(ctx, `SELECT set_config('statement_timeout', $1, true)`, ms)
	return err
}

// purge deletes in batches, one transaction each, until a batch is short.
func (r *runner) purge(ctx context.Context, db *sql.DB, tg target, cut time.Time, res *result) error {
	for {
		var n int64
		err := r.inTx(ctx, db, func(tx *sql.Tx) error {
			out, err := tx.ExecContext(ctx, tg.purge, cut, r.batch)
			if err != nil {
				return err
			}
			n, err = out.RowsAffected()
			return err
		})
		if err != nil {
			return fmt.Errorf("purge after %d rows: %w", res.Deleted, err)
		}
		res.Deleted += n
		if n < int64(r.batch) {
			return nil
		}
	}
}

// expire marks lapsed rows decided, in batches, until a batch is short.
func (r *runner) expire(ctx context.Context, db *sql.DB, tg target, res *result) error {
	for {
		var n int64
		err := r.inTx(ctx, db, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, tg.expireFn, r.batch).Scan(&n)
		})
		if err != nil {
			return fmt.Errorf("expire after %d rows: %w", res.Lapsed, err)
		}
		res.Lapsed += n
		if n < int64(r.batch) {
			return nil
		}
	}
}

// blank calls the table's blank function in batches, one transaction each,
// until a batch is short.
func (r *runner) blank(ctx context.Context, db *sql.DB, tg target, cut time.Time, res *result) error {
	for {
		var n int64
		err := r.inTx(ctx, db, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, tg.blankFn, cut, r.batch).Scan(&n)
		})
		if err != nil {
			return fmt.Errorf("blank after %d rows: %w", res.Blanked, err)
		}
		res.Blanked += n
		if n < int64(r.batch) {
			return nil
		}
	}
}

type archived struct {
	key string
	row []byte
	n   int
}

// archivePurge deletes a batch, copies it (redacted) into
// retention_archive and commits the copy, and only then commits the
// delete. A failed copy rolls the delete back; a failed delete commit
// leaves extra copies of rows that are still live, never a lost row.
func (r *runner) archivePurge(ctx context.Context, db *sql.DB, c Class, tg target, cut time.Time, held []string, res *result) error {
	for {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		batch, err := r.deleteBatch(ctx, tx, tg, cut, held)
		if err != nil {
			_ = tx.Rollback() // the batch error is the one returned
			return fmt.Errorf("archive batch after %d rows: %w", res.Deleted, err)
		}
		if len(batch) == 0 {
			return tx.Rollback()
		}
		if err := r.insertArchive(ctx, c, tg, batch); err != nil {
			_ = tx.Rollback() // the archive error is the one returned; nothing was deleted
			return fmt.Errorf("archive copy (nothing deleted): %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("delete commit failed after the archive copy: %d rows of run %s are in retention_archive and still live: %w",
				len(batch), r.runID, err)
		}
		for _, a := range batch {
			res.Redactions += a.n
		}
		res.Archived += int64(len(batch))
		res.Deleted += int64(len(batch))
		if len(batch) < r.batch {
			return nil
		}
	}
}

func (r *runner) deleteBatch(ctx context.Context, tx *sql.Tx, tg target, cut time.Time, held []string) ([]archived, error) {
	if err := r.setTimeout(ctx, tx); err != nil {
		return nil, err
	}
	args := []any{cut, r.batch}
	if tg.heldCards {
		args = append(args, pq.Array(held))
	}
	rows, err := tx.QueryContext(ctx, tg.archive, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []archived
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		m, err := decodeRow(raw)
		if err != nil {
			return nil, fmt.Errorf("row %s: %w", key, err)
		}
		red, n := redactRow(m)
		b, err := json.Marshal(red)
		if err != nil {
			return nil, err
		}
		out = append(out, archived{key: key, row: b, n: n})
	}
	return out, rows.Err()
}

// decodeRow reads one row's jsonb. Numbers stay as they are written: a
// float64 would round a large one, and the copy is all that is left of it.
func decodeRow(raw []byte) (map[string]any, error) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

func (r *runner) insertArchive(ctx context.Context, c Class, tg target, batch []archived) error {
	return r.inTx(ctx, r.ops, func(tx *sql.Tx) error {
		for _, a := range batch {
			if _, err := tx.ExecContext(ctx, `INSERT INTO retention_archive
				(run_id, class, source_db, source_table, source_key, row_data, redactions)
				VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)`,
				r.runID, c.Name, tg.db, c.Table, a.key, string(a.row), a.n); err != nil {
				return err
			}
		}
		return nil
	})
}

// recordTimeout bounds the one row a class leaves in retention_runs.
const recordTimeout = 10 * time.Second

func (r *runner) record(ctx context.Context, res result) error {
	detail := map[string]any{}
	if res.Verdict != nil {
		detail["partition"] = res.Verdict
	}
	if res.Lapsed > 0 {
		detail["lapsed"] = res.Lapsed
	}
	if res.Redactions > 0 {
		detail["redactions"] = res.Redactions
	}
	d, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	var cut any
	if res.Cutoff != nil {
		cut = *res.Cutoff
	}
	// A run that is stopped has still deleted what it deleted.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	_, err = r.ops.ExecContext(ctx, `INSERT INTO retention_runs
		(run_id, class, action, dry_run, host, started_at, finished_at, cutoff, eligible, deleted, archived, held, blanked, detail, error)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::jsonb, $15)`,
		r.runID, res.Class, res.Action, r.dryRun, r.host, res.Started, res.Finished, cut,
		res.Eligible, res.Deleted, res.Archived, res.Held, res.Blanked, string(d), res.Err)
	return err
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8Start(s[n]) {
		n--
	}
	return s[:n]
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

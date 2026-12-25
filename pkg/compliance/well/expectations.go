// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// The record of expected signals that stayed missing (ADR-116 R9):
// unheaded_ops.expectation_findings, migration 077, append-only. One reading
// of a host's status file goes in at a time; see the migration for what a
// row may hold.

// ExpectationFinding is one signal a warden found missing for longer than
// its row allows.
type ExpectationFinding struct {
	Signal    string
	Kind      string
	FirstSeen time.Time
	Window    time.Duration
	Absence   string // the registry's sentence
}

// ExpectationsSeen is one fresh, whole reading of a host's status file.
type ExpectationsSeen struct {
	Host string
	// SeenAt is when the warden's cycle ended.
	SeenAt time.Time
	// Lasting: what has outlived its window.
	Lasting []ExpectationFinding
	// States: every row of the file by signal, in the warden's own words.
	States map[string]string
}

// ExpectationsRecorded counts the rows one reading added.
type ExpectationsRecorded struct {
	Lasting, Cleared, Withdrawn int
}

// Total is every row added.
func (r ExpectationsRecorded) Total() int { return r.Lasting + r.Cleared + r.Withdrawn }

// The events of a finding.
const (
	ExpectationLasting   = "lasting"
	ExpectationCleared   = "cleared"
	ExpectationWithdrawn = "withdrawn"
)

// RecordExpectationsTimeout bounds one reading's transaction.
const RecordExpectationsTimeout = 30 * time.Second

// closing says what a later reading means for an open finding, by the state
// its signal has now: nothing while it is still missing or cannot be read
// (unreadable is neither back nor gone), cleared when the warden calls it
// present or waiting for a hand (which it counts as good), withdrawn when the
// warden no longer looks at it or the file no longer names it.
func closing(state string) string {
	switch state {
	case "missing", "unknown":
		return ""
	case "present", "manual":
		return ExpectationCleared
	}
	return ExpectationWithdrawn
}

func (s ExpectationsSeen) validate() error {
	if s.Host == "" || s.SeenAt.IsZero() {
		return fmt.Errorf("%w: a reading needs its host and the time of its cycle", ErrInvalidChange)
	}
	if len(s.States) == 0 {
		return fmt.Errorf("%w: a reading with no rows says nothing; nothing may be closed on it", ErrInvalidChange)
	}
	for _, f := range s.Lasting {
		switch {
		case f.Signal == "" || f.Kind == "" || f.FirstSeen.IsZero():
			return fmt.Errorf("%w: a finding needs its signal, kind and first-seen time", ErrInvalidChange)
		case f.Window < 0 || f.Window%time.Second != 0:
			return fmt.Errorf("%w: %s: a window of %s", ErrInvalidChange, f.Signal, f.Window)
		case s.SeenAt.Sub(f.FirstSeen) <= f.Window:
			return fmt.Errorf("%w: %s has not outlived its window by this reading", ErrInvalidChange, f.Signal)
		case s.States[f.Signal] != "missing":
			return fmt.Errorf("%w: %s is called lasting and the reading does not have it missing", ErrInvalidChange, f.Signal)
		case f.Absence == "" || len(f.Absence) > 300 || !printable(f.Absence):
			return fmt.Errorf("%w: %s: the absence sentence must be printable, 1-300 bytes", ErrInvalidChange, f.Signal)
		}
	}
	return nil
}

// RecordExpectations appends what one reading shows: a lasting row for each
// finding that has none open, and a closing row for each open finding whose
// signal is no longer missing. One finding is open a signal: while one is,
// a later first-seen time for the same signal (a warden that lost its state)
// adds nothing. Reading the same file twice adds nothing. Concurrent
// readings of one host serialise on an advisory lock (ops_writer has no
// UPDATE right, so no row lock). A row the table refuses fails the whole
// reading.
func (s *OpsStore) RecordExpectations(ctx context.Context, seen ExpectationsSeen) (ExpectationsRecorded, error) {
	var done ExpectationsRecorded
	if err := seen.validate(); err != nil {
		return done, err
	}
	ctx, cancel := context.WithTimeout(ctx, RecordExpectationsTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return done, err
	}
	fail := func(err error) (ExpectationsRecorded, error) {
		return ExpectationsRecorded{}, errors.Join(err, tx.Rollback())
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('expectation_findings:' || $1))`, seen.Host); err != nil {
		return fail(err)
	}
	type open struct {
		signal, kind, absence string
		firstSeen, seenAt     time.Time
		window                int64
	}
	var opens []open
	rows, err := tx.QueryContext(ctx, `SELECT signal, kind, first_seen, seen_at, window_seconds, absence
		FROM expectation_findings_open WHERE host = $1 ORDER BY signal, first_seen`, seen.Host)
	if err != nil {
		return fail(fmt.Errorf("open findings: %w", err))
	}
	isOpen := map[string]bool{}
	for rows.Next() {
		var o open
		if err := rows.Scan(&o.signal, &o.kind, &o.firstSeen, &o.seenAt, &o.window, &o.absence); err != nil {
			return fail(errors.Join(fmt.Errorf("open findings: %w", err), rows.Close()))
		}
		opens = append(opens, o)
		isOpen[o.signal] = true
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fail(fmt.Errorf("open findings: %w", err))
	}
	const insert = `INSERT INTO expectation_findings (host, signal, kind, event, first_seen, seen_at, window_seconds, absence)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT ON CONSTRAINT expectation_findings_once DO NOTHING`
	add := func(signal, kind, event string, firstSeen time.Time, window int64, absence string) (bool, error) {
		res, err := tx.ExecContext(ctx, insert, seen.Host, signal, kind, event, firstSeen.UTC(), seen.SeenAt.UTC(), window, absence)
		if err != nil {
			return false, fmt.Errorf("%s %s: %w", event, signal, err)
		}
		n, err := res.RowsAffected()
		return n == 1, err
	}
	for _, f := range seen.Lasting {
		if isOpen[f.Signal] {
			continue
		}
		added, err := add(f.Signal, f.Kind, ExpectationLasting, f.FirstSeen, int64(f.Window/time.Second), f.Absence)
		if err != nil {
			return fail(err)
		}
		if added {
			done.Lasting++
		}
		isOpen[f.Signal] = true
	}
	for _, o := range opens {
		// A reading no newer than the one that opened the finding cannot
		// close it: it tells of a time before.
		event := closing(seen.States[o.signal])
		if event == "" || !seen.SeenAt.After(o.seenAt) {
			continue
		}
		added, err := add(o.signal, o.kind, event, o.firstSeen, o.window, o.absence)
		if err != nil {
			return fail(err)
		}
		switch {
		case !added:
		case event == ExpectationCleared:
			done.Cleared++
		default:
			done.Withdrawn++
		}
	}
	if err := tx.Commit(); err != nil {
		return ExpectationsRecorded{}, err
	}
	return done, nil
}

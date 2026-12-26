// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"unheaded/pkg/database"
	"unheaded/pkg/expectations"
)

// The record of expected signals that stayed missing (ADR-116 R9):
// unheaded_ops.expectation_findings, migration 077, append-only by trigger.
// One reading of a host's status file goes in at a time, as the login
// expectation_recorder, which may insert a reading's eight columns and read
// the view of open findings and nothing else; see the migration for what a
// row may hold and what the record is not.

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
	// SinceKnown: the warden carried its first-seen times over its last
	// start. A reading without that opens findings and closes none.
	SinceKnown bool
}

// ErrFindingClosed says that a signal is missing with the first-seen time of a
// finding the record already closed.
var ErrFindingClosed = errors.New("a finding of that first-seen time is already closed")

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
// present, withdrawn when it is no longer owed as running: waiting for a
// manual start (nothing came back), no longer looked at by the warden, or no
// longer named by the file.
func closing(state string) string {
	switch state {
	case "missing", "unknown":
		return ""
	case "present":
		return ExpectationCleared
	}
	return ExpectationWithdrawn
}

// RecorderConfigFromEnv is the connection of the record's own login:
// expectation_recorder on unheaded_ops (migration 077), with the Well's
// host, port and TLS settings as every command of the collector reads them.
// There is no default password.
func RecorderConfigFromEnv() database.Config {
	c := ConfigFromEnv()
	c.User = "expectation_recorder"
	if v, ok := os.LookupEnv("EXPECTATION_RECORDER_USER"); ok {
		c.User = v
	}
	c.Password = os.Getenv("EXPECTATION_RECORDER_PASSWORD")
	c.DBName = "unheaded_ops"
	if v, ok := os.LookupEnv("WELL_OPS_DB"); ok {
		c.DBName = v
	}
	return c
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
		case f.Absence == "" || len(f.Absence) > 300 || !expectations.OneLine(f.Absence):
			// The registry's own rule for the sentence (pkg/expectations):
			// what it takes, a reading may carry, and nothing else.
			return fmt.Errorf("%w: %s: the absence sentence must be one line of text, 1-300 bytes", ErrInvalidChange, f.Signal)
		}
	}
	return nil
}

// RecordExpectations appends what one reading shows: a lasting row for each
// finding that has none open, and a closing row for each open finding whose
// signal is no longer missing. One finding is open a signal: while one is,
// a later first-seen time for the same signal (a warden that lost its state)
// adds nothing. Reading the same file twice adds nothing. A reading whose
// first-seen times began anew (SinceKnown false) opens findings and closes
// none: such a warden may call present what it has not looked at for long
// enough. A signal that is missing with the first-seen time of a finding
// already closed is ErrFindingClosed: the record cannot say it, and taking
// it as done would leave nothing open. Concurrent readings of one host
// serialise on an advisory lock (the writer has no UPDATE right, so no row
// lock). A row the table refuses fails the whole reading.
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
	// A bare ON CONFLICT: one that names the constraint needs SELECT on its
	// columns, and the writer may not read the table. So a row that is
	// there already, by either unique rule, adds nothing.
	const insert = `INSERT INTO expectation_findings (host, signal, kind, event, first_seen, seen_at, window_seconds, absence)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT DO NOTHING`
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
		if !added {
			// The row is there and the signal has nothing open: a finding of
			// this first-seen time was closed before.
			return fail(fmt.Errorf("%w: %s on %s, first seen %s", ErrFindingClosed, f.Signal, seen.Host, f.FirstSeen.UTC().Format(time.RFC3339)))
		}
		done.Lasting++
		isOpen[f.Signal] = true
	}
	for _, o := range opens {
		// A reading no newer than the one that opened the finding cannot
		// close it: it tells of a time before.
		event := closing(seen.States[o.signal])
		if event == "" || !seen.SinceKnown || !seen.SeenAt.After(o.seenAt) {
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

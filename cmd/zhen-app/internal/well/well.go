// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package well is the web app's side of the Well (PostgreSQL) as the role
// app_zhen: conversations, memories and the audit rows in unheaded_zhen, the
// board's counts in unheaded_app, one connection to each.
//
// Without a Well the app is read-only: a question is answered, nothing is
// saved, and each route here says that the Well is not connected. A server
// that comes back is found within ten seconds.
//
// Every statement is a constant and every value is bound. What a person typed
// reaches neither a statement's text nor the log.
package well

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/rs/zerolog"

	"unheaded/pkg/database"
	"unheaded/pkg/zhencapture"
)

// pingEvery is how old the last word on a connection may be.
const pingEvery = 10 * time.Second

// Config is where the Well is. No password: no Well.
type Config struct {
	Host            string
	Port            int
	User, Password  string
	Name, BoardName string
	SSLMode         string
	SSLRootCert     string
	// Timeout is the longest a statement, or a dial, may take.
	Timeout time.Duration
}

// Store is the two databases.
type Store struct {
	zhen, board *pool
	log         zerolog.Logger
	// session is this run of the program: every row it saves carries it.
	session string
	// redact cleans a turn before the insert. An error saves nothing.
	redact func(Turn) (Turn, error)
}

// Open checks the settings. It dials nothing: the first question does.
func Open(cfg Config, log zerolog.Logger) (*Store, error) {
	switch cfg.SSLMode {
	case "require", "verify-ca", "verify-full":
	default:
		return nil, fmt.Errorf("ZHEN_DB_SSLMODE must be require, verify-ca or verify-full; got %q", cfg.SSLMode)
	}
	open := func(db, shape string) *pool {
		return &pool{
			shape: shape, timeout: cfg.Timeout, dial: database.Connect, now: time.Now,
			log: log.With().Str("database", db).Logger(),
			cfg: database.Config{Host: cfg.Host, Port: strconv.Itoa(cfg.Port), User: cfg.User, Password: cfg.Password,
				DBName: db, SSLMode: cfg.SSLMode, SSLRootCert: cfg.SSLRootCert},
		}
	}
	return &Store{
		zhen: open(cfg.Name, memoriesShapeSQL), board: open(cfg.BoardName, ""),
		log: log, session: uuid.NewString(), redact: redactTurn,
	}, nil
}

// Connected reports whether Zhen's own database answers, by a check no older
// than ten seconds.
func (s *Store) Connected() bool { return s.zhen.ready() != nil }

// Close ends both connections for good.
func (s *Store) Close() error { return errors.Join(s.zhen.close(), s.board.close()) }

func redactTurn(t Turn) (Turn, error) {
	t.Content, _ = zhencapture.Redact(t.Content)
	t.Model, _ = zhencapture.Redact(t.Model)
	t.Sources = zhencapture.RedactJSON(t.Sources)
	return t, nil
}

// The two ways a statement fails. Both are logged where they happen.
var (
	errAway    = errors.New("the Well is not connected")
	errRefused = errors.New("the Well refused the statement")
)

// pool is one database, one connection.
type pool struct {
	cfg     database.Config
	shape   string // a statement that fails when the schema is not there, or ""
	timeout time.Duration
	dial    func(context.Context, database.Config) (*sql.DB, error)
	now     func() time.Time
	log     zerolog.Logger

	mu      sync.Mutex
	db      *sql.DB
	up      bool
	asked   bool      // checked at least once
	checked time.Time // zero: check before the next use
	closed  bool
}

// ready is the database, or nil when it does not answer.
func (p *pool) ready() *sql.DB {
	if p.cfg.Password == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	// A statement that holds the one connection will tell by itself, and a
	// ping would only wait for it.
	busy := p.up && p.db.Stats().InUse > 0
	if !busy && p.now().Sub(p.checked) >= pingEvery {
		p.check()
	}
	if !p.up {
		return nil
	}
	return p.db
}

// check dials or pings, and logs a change. p.mu is held.
func (p *pool) check() {
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	var err error
	if p.db == nil {
		var db *sql.DB
		if db, err = p.dial(ctx, p.cfg); err == nil {
			db.SetMaxOpenConns(1)
			p.db = db
		}
	} else {
		err = p.db.PingContext(ctx)
	}
	was, first := p.up, !p.asked
	p.up, p.asked, p.checked = err == nil, true, p.now()
	switch {
	case p.up && (first || !was):
		p.log.Info().Msg("connected to the Well")
		if p.shape == "" {
			return
		}
		if _, err := p.db.ExecContext(ctx, p.shape); err != nil {
			p.log.Warn().Str("reason", reason(err)).Msg("zhen_memories is missing or incomplete: run well-migrate (ADR-101)")
		}
	case !p.up && (first || was):
		p.log.Warn().Str("reason", reason(err)).Msg("the Well does not answer; nothing is saved until it does")
	}
}

// doubt makes the next use check first.
func (p *pool) doubt() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checked = time.Time{}
}

func (p *pool) close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed, p.up = true, false
	if p.db == nil {
		return nil
	}
	return p.db.Close()
}

// query runs a statement and gives each row to scan. what names it in the log.
func (p *pool) query(ctx context.Context, what, statement string, scan func(*sql.Rows) error, args ...any) error {
	db := p.ready()
	if db == nil {
		return errAway
	}
	limited, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	rows, err := db.QueryContext(limited, statement, args...)
	if err != nil {
		return p.failed(ctx, what, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			// The error quotes the value.
			p.log.Error().Str("statement", what).Msg("a row does not have the columns this version reads")
			return errRefused
		}
	}
	return p.failed(ctx, what, rows.Err())
}

func (p *pool) exec(ctx context.Context, what, statement string, args ...any) error {
	db := p.ready()
	if db == nil {
		return errAway
	}
	limited, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	_, err := db.ExecContext(limited, statement, args...)
	return p.failed(ctx, what, err)
}

// failed sorts a statement's error: the server's refusal, or no server.
func (p *pool) failed(caller context.Context, what string, err error) error {
	switch {
	case err == nil:
		return nil
	case caller.Err() != nil: // the browser left; that says nothing of the Well
		return caller.Err()
	case refused(err):
		p.log.Warn().Str("statement", what).Str("reason", reason(err)).Msg("the Well refused a statement")
		return errRefused
	}
	p.doubt()
	p.log.Warn().Str("statement", what).Str("reason", reason(err)).Msg("the Well did not answer a statement")
	return errAway
}

// refused reports whether err is the server's own no, and not one that means
// it is going, is full, or would not let the role in.
func refused(err error) bool {
	var e *pq.Error
	if !errors.As(err, &e) || e.Code == "53300" { // too_many_connections
		return false
	}
	switch e.Code.Class() {
	case "08", "28", "3D", "57": // connection, authorization, no such database, operator intervention
		return false
	}
	return true
}

// reason is an error for the log. A server's message can quote a value, so it
// is named by its code.
func reason(err error) string {
	var e *pq.Error
	if !errors.As(err, &e) {
		return err.Error()
	}
	s := "SQLSTATE " + string(e.Code) + " " + e.Code.Name()
	if e.Table != "" {
		s += " on " + e.Table
	}
	return s
}

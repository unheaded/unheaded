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
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/rs/zerolog"

	"unheaded/pkg/database"
	"unheaded/pkg/zhencapture"
)

const (
	// pingEvery is how old the last word on a connection may be.
	pingEvery = 10 * time.Second
	// ioSlack is what the connection's own limit has over a statement's: a slow
	// statement is cancelled, and only a silent server costs the connection.
	ioSlack = time.Second
)

// Config is where the Well is. No password: no Well.
type Config struct {
	Host            string
	Port            int
	User, Password  string
	Name, BoardName string
	SSLMode         string
	SSLRootCert     string
	// Timeout is the longest a statement may take, and a dial. A server that
	// goes silent costs its caller a second more.
	Timeout time.Duration
	// MaxSaved is the most bytes of one text that are saved, and that are read
	// back of a row somebody else wrote.
	MaxSaved int
}

// Store is the two databases.
type Store struct {
	zhen, board *pool
	log         zerolog.Logger
	// session is this run of the program: every row it saves carries it.
	session string
	// redact cleans a turn before the insert. An error saves nothing.
	redact   func(Turn) (Turn, error)
	maxSaved int

	saved, refused, noWell atomic.Uint64 // turns
}

// Open checks the settings. It dials nothing: the first question does.
func Open(cfg Config, log zerolog.Logger) (*Store, error) {
	switch cfg.SSLMode {
	case "require", "verify-ca", "verify-full":
	default:
		return nil, fmt.Errorf("ZHEN_DB_SSLMODE must be require, verify-ca or verify-full; got %q", cfg.SSLMode)
	}
	if cfg.MaxSaved < 1 {
		return nil, errors.New("ZHEN_MAX_SAVED_BYTES must be at least 1")
	}
	open := func(db, shape string, readOnly bool) *pool {
		return &pool{
			shape: shape, timeout: cfg.Timeout, dial: database.Connect, now: time.Now,
			log: log.With().Str("database", db).Logger(),
			cfg: database.Config{Host: cfg.Host, Port: strconv.Itoa(cfg.Port), User: cfg.User, Password: cfg.Password,
				DBName: db, SSLMode: cfg.SSLMode, SSLRootCert: cfg.SSLRootCert,
				IOTimeout: cfg.Timeout + ioSlack, ReadOnly: readOnly},
		}
	}
	return &Store{
		zhen: open(cfg.Name, memoriesShapeSQL, false),
		// app_zhen may move a card (migration 032); this program only reads them.
		board: open(cfg.BoardName, "", true),
		log:   log, session: uuid.NewString(), redact: redactTurn, maxSaved: cfg.MaxSaved,
	}, nil
}

// Connected reports whether Zhen's own database answers, by a check no older
// than ten seconds.
func (s *Store) Connected() bool { return s.zhen.ready() != nil }

// Close ends both connections for good. It does not wait for a server that is
// silent.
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
	errBusy    = errors.New("the connection is in use") // away, to a caller
	// errEnough is a scan's way to say that it wants no more rows.
	errEnough = errors.New("no more rows")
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
	closed  atomic.Bool
}

// ready is the database, or nil when it does not answer.
func (p *pool) ready() *sql.DB {
	if p.cfg.Password == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed.Load() {
		return nil
	}
	// A statement that holds the one connection will tell by itself, and a
	// ping would only wait for it.
	busy := p.up && p.db.Stats().InUse > 0
	if !busy && p.now().Sub(p.checked) >= pingEvery {
		p.check()
	}
	if p.closed.Load() { // while the check ran
		_ = p.end()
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

// gone takes a failed statement's word. A server that said nothing in time is
// away until the next check is due, so it costs one caller one timeout; after
// anything else the next use checks first.
func (p *pool) gone(hung bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if hung {
		p.up, p.checked = false, p.now()
		return
	}
	p.checked = time.Time{}
}

func (p *pool) close() error {
	p.closed.Store(true)
	if !p.mu.TryLock() {
		return nil // a check is under way; ready cleans up after it
	}
	defer p.mu.Unlock()
	return p.end()
}

// end closes the database. p.mu is held.
func (p *pool) end() error {
	p.up = false
	if p.db == nil {
		return nil
	}
	return p.db.Close()
}

// query runs a statement and gives each row to scan. what names it in the log.
func (p *pool) query(ctx context.Context, what, statement string, scan func(*sql.Rows) error, args ...any) error {
	return p.with(ctx, what, p.timeout, func(ctx context.Context, c *sql.Conn) error {
		rows, err := c.QueryContext(ctx, statement, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			if err := scan(rows); errors.Is(err, errEnough) {
				return nil
			} else if err != nil {
				// The error quotes the value.
				p.log.Error().Str("statement", what).Msg("a row does not have the columns this version reads")
				return errRefused
			}
		}
		return rows.Err()
	})
}

// exec runs a statement that has no rows. It waits up to wait for the
// connection.
func (p *pool) exec(ctx context.Context, what string, wait time.Duration, statement string, args ...any) error {
	return p.with(ctx, what, wait, func(ctx context.Context, c *sql.Conn) error {
		_, err := c.ExecContext(ctx, statement, args...)
		return err
	})
}

// with runs f on the pool's connection. The wait for it is counted by itself:
// a statement has its whole time however long another held the connection.
func (p *pool) with(caller context.Context, what string, wait time.Duration, f func(context.Context, *sql.Conn) error) error {
	db := p.ready()
	if db == nil {
		return errAway
	}
	once := func() (hung bool, err error) {
		waiting, stop := context.WithTimeout(caller, wait)
		defer stop()
		c, err := db.Conn(waiting)
		if err != nil {
			if waiting.Err() != nil && db.Stats().InUse > 0 {
				return false, errBusy
			}
			return waiting.Err() != nil, err
		}
		defer func() { _ = c.Close() }()
		limited, cancel := context.WithTimeout(caller, p.timeout)
		defer cancel()
		err = f(limited, c)
		return limited.Err() != nil, err
	}
	hung, err := once()
	if errors.Is(err, driver.ErrBadConn) && !hung {
		// The server closed the connection while it was idle.
		hung, err = once()
	}
	switch {
	case err == nil || errors.Is(err, errRefused):
		return err
	case caller.Err() != nil: // the browser left; that says nothing of the Well
		return caller.Err()
	case errors.Is(err, errBusy): // whoever holds the connection will tell
		p.log.Warn().Str("statement", what).Msg("the Well is busy; a statement gave up waiting")
		return errAway
	case refused(err):
		p.log.Warn().Str("statement", what).Str("reason", reason(err)).Msg("the Well refused a statement")
		return errRefused
	}
	p.log.Warn().Str("statement", what).Str("reason", reason(err)).Msg("the Well did not answer a statement")
	var said *pq.Error
	p.gone(hung && !errors.As(err, &said))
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

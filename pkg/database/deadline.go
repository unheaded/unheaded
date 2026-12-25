// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

// EnvIOTimeout is the limit for every program that sets none of its own: a
// duration of at least a second, or 0 or off for none.
const EnvIOTimeout = "WELL_IO_TIMEOUT"

const (
	// DefaultIOTimeout is over every statement a service runs: their own
	// limits are 2 to 30 seconds.
	DefaultIOTimeout = time.Minute
	// NoIOTimeout is Config.IOTimeout for a program that wants no limit,
	// whatever the setting says.
	NoIOTimeout time.Duration = -1

	minIOTimeout = time.Second // shorter, and a busy server is taken for a silent one
)

// ioLimit is the limit to hold: a program's own, else the setting's, else
// the default. Zero is none. A setting that is no limit is an error, never a
// fallback.
func ioLimit(own time.Duration) (time.Duration, error) {
	if own != 0 {
		return max(own, 0), nil
	}
	switch v := strings.TrimSpace(os.Getenv(EnvIOTimeout)); v {
	case "":
		return DefaultIOTimeout, nil
	case "0", "0s", "off":
		return 0, nil
	default:
		d, err := time.ParseDuration(v)
		if err != nil || d < minIOTimeout {
			return 0, fmt.Errorf("%s=%q: want a duration of at least %s (60s), or off", EnvIOTimeout, v, minIOTimeout)
		}
		return d, nil
	}
}

// openDB is sql.Open, with cfg's limit held on every connection.
func openDB(cfg Config) (*sql.DB, error) { return openDSN(cfg.DSN(), cfg.IOTimeout) }

// OpenDSN is sql.Open("postgres", dsn) for a program that is given a whole
// DSN, with the limit of WELL_IO_TIMEOUT on every connection. Like sql.Open it
// dials nothing. A program with a Config uses Connect.
func OpenDSN(dsn string) (*sql.DB, error) { return openDSN(dsn, 0) }

func openDSN(dsn string, own time.Duration) (*sql.DB, error) {
	limit, err := ioLimit(own)
	if err != nil {
		return nil, err
	}
	if limit == 0 {
		return sql.Open("postgres", dsn)
	}
	c, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	c.Dialer(deadlineDialer{limit})
	return sql.OpenDB(connector{c, limit}), nil
}

// connector gives a connection one limit for everything until it is usable:
// the dial, TLS and each step of the login. Each step begins with a write, so
// without it a server that always wants one more is never given up.
type connector struct {
	*pq.Connector
	limit time.Duration
}

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	l := &login{until: time.Now().Add(c.limit)}
	defer l.over.Store(true)
	return c.Connector.Connect(context.WithValue(ctx, loginKey{}, l))
}

// login is one Connect. The dialer finds it in the context.
type login struct {
	until time.Time
	over  atomic.Bool
}

type loginKey struct{}

// deadlineDialer is lib/pq's Dialer. The driver holds a caller's context to
// the TCP dial alone: in the TLS handshake, at the login and while it waits for
// an answer it reads for as long as the server is silent.
type deadlineDialer struct{ limit time.Duration }

func (d deadlineDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d deadlineDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (d deadlineDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: d.limit}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	l, _ := ctx.Value(loginKey{}).(*login) // nil: the driver dials to cancel a statement
	dc := &deadlineConn{Conn: c, limit: d.limit, login: l}
	if err := dc.extend(); err != nil {
		_ = c.Close()
		return nil, err
	}
	return dc, nil
}

// deadlineConn gives each request, which begins with a write, limit to be
// taken and answered whole. A read does not extend it, so a server that sends a
// byte now and then gains nothing.
type deadlineConn struct {
	net.Conn
	limit time.Duration
	login *login
}

// extend gives the next request its time, and one of the login no more than
// what is left of the login's.
func (c *deadlineConn) extend() error {
	until := time.Now().Add(c.limit)
	if l := c.login; l != nil && !l.over.Load() && l.until.Before(until) {
		until = l.until
	}
	return c.SetDeadline(until)
}

func (c *deadlineConn) Write(b []byte) (int, error) {
	if err := c.extend(); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"context"
	"database/sql"
	"net"
	"time"

	"github.com/lib/pq"
)

// openDB is sql.Open, with cfg.IOTimeout held on every connection.
func openDB(cfg Config) (*sql.DB, error) {
	if cfg.IOTimeout <= 0 {
		return sql.Open("postgres", cfg.DSN())
	}
	c, err := pq.NewConnector(cfg.DSN())
	if err != nil {
		return nil, err
	}
	c.Dialer(deadlineDialer{cfg.IOTimeout})
	return sql.OpenDB(c), nil
}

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
	if err := c.SetDeadline(time.Now().Add(d.limit)); err != nil {
		_ = c.Close()
		return nil, err
	}
	return &deadlineConn{Conn: c, limit: d.limit}, nil
}

// deadlineConn gives each request, which begins with a write, limit to be
// taken and answered whole. A read does not extend it, so a server that sends a
// byte now and then gains nothing.
type deadlineConn struct {
	net.Conn
	limit time.Duration
}

func (c *deadlineConn) Write(b []byte) (int, error) {
	if err := c.SetDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}

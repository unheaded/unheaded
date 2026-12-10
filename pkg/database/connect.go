// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package database is the Go side of the Well (PostgreSQL): Connect with
// TLS required, the migration ledger check (RequireMigrations), and one store
// per table family: health reports from Akira (WotanBridge, HealthStore),
// Kanban tasks, kingdom config, deploy and chaos journals, SLO definitions,
// Zhen conversations and timeguru's timeline. Used by dashboard-backend,
// kanban-app, sword, chaos-controller, well-migrate, well-retention,
// alert-policy, compliance-evidence, zhen-agentd, timeguru and others.
package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	_ "github.com/lib/pq" // PostgreSQL driver
)

// EnvMaxOpenConns sets how many connections one pool opens at most. Each
// pool takes its share of the server's max_connections: the budget is in
// docs/architecture/THE_WELL_OPERATIONS.md.
const EnvMaxOpenConns = "WELL_MAX_OPEN_CONNS"

// DefaultMaxOpenConns is the pool size when EnvMaxOpenConns is not set.
const DefaultMaxOpenConns = 10

const (
	maxPool     = 100 // above any server's share for one client
	maxIdlePool = 5
)

// maxOpenConns reads EnvMaxOpenConns: 1 to maxPool, DefaultMaxOpenConns when
// unset. Anything else is an error, never a fallback.
func maxOpenConns() (int, error) {
	v := strings.TrimSpace(os.Getenv(EnvMaxOpenConns))
	if v == "" {
		return DefaultMaxOpenConns, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxPool {
		return 0, fmt.Errorf("%s=%q: want a number 1..%d", EnvMaxOpenConns, v, maxPool)
	}
	return n, nil
}

// sizePool applies a pool size and returns the idle limit it set.
func sizePool(db *sql.DB, n int) int {
	idle := min(n, maxIdlePool)
	db.SetMaxOpenConns(n)
	db.SetMaxIdleConns(idle)
	return idle
}

// Connect opens a PostgreSQL connection with the given config.
// The context is used for the initial ping; the returned *sql.DB is
// long-lived and safe for concurrent use.
func Connect(ctx context.Context, cfg Config) (*sql.DB, error) {
	if cfg.User == "" || cfg.Password == "" {
		return nil, ErrMissingCredentials
	}
	if err := CheckTLS(cfg); err != nil {
		return nil, err
	}
	size, err := maxOpenConns()
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("postgres", cfg.DSN())
	if err != nil {
		return nil, fmt.Errorf("database open: %w", err)
	}

	// Callers can override after Connect.
	sizePool(db, size)
	db.SetConnMaxLifetime(5 * time.Minute)

	// Verify the connection is usable.
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := db.PingContext(pingCtx); err != nil {
		db.Close() // #nosec G104 -- cleanup on an error path; the function is already returning the failure that matters
		return nil, fmt.Errorf("database ping: %w", err)
	}

	return db, nil
}

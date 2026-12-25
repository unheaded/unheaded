// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/database"
)

// zhen-agentd talks to the Well as app_zhen through two pools, opened once
// and shared (ADR-149; S-ZHEN-SWITCH Step 209, Erda F6: it used to open
// seven pools, 21 connections):
//
//   - the Zhen pool, WELL_ZHEN_DSN: unheaded_zhen, Zhen's own tables
//     (zhen_actions, zhen_memories, zhen_pending_confirmations,
//     zhen_agent_runs); the action store, memory store, confirm queue,
//     scheduler and worker share it;
//   - the board pool, WELL_APP_ZHEN_DSN: unheaded_app, the board only
//     (kanban_tasks, kanban_zhen_optin); only the worker needs it.
//
// app_kanban (WELL_KANBAN_DSN, the scheduler's cards) and ops_writer
// (WELL_OPS_DSN, the audit) keep their own pools: other roles.
//
// The -overnight run is a second process beside the daemon and works one
// card at a time, so its pools are smaller (REV-5): every app_zhen client
// that can run at once fits migration 051's limit (TestPoolCaps).
const (
	zhenPoolMax  = 6
	boardPoolMax = 2

	overnightZhenPoolMax  = 2 // the card's run rows and its lease renewal
	overnightBoardPoolMax = 1 // one card claimed or moved at a time
)

// wellPools opens each pool on first use and keeps it; a failed open is not
// kept, so the next caller tries again.
type wellPools struct {
	mu        sync.Mutex
	getenv    func(string) string
	overnight bool // set by main before any pool opens
	zhenDB    *sql.DB
	board     *sql.DB
	execDB    *sql.DB
}

// ExecRole is the executor's own login (migration 062; review 2026-12-02,
// L1): the only one that claims and ends a signed approval.
const ExecRole = "app_zhen_exec"

// execPool is the executor's one connection, WELL_ZHEN_EXEC_DSN, as
// app_zhen_exec and nobody else: the executor refuses to start on any
// other login, so it never runs with Zhen's wider grants.
func (p *wellPools) execPool(ctx context.Context) (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.execDB != nil {
		return p.execDB, nil
	}
	db, err := p.open(ctx, "WELL_ZHEN_EXEC_DSN", "unheaded_zhen", "-confirm-execute", 1)
	if err != nil {
		return nil, err
	}
	if err := checkLogin(ctx, db, ExecRole); err != nil {
		_ = db.Close()
		return nil, err
	}
	p.execDB = db
	return db, nil
}

// checkLogin refuses a pool whose login is not want.
func checkLogin(ctx context.Context, db *sql.DB, want string) error {
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var who string
	if err := db.QueryRowContext(qctx, "SELECT current_user").Scan(&who); err != nil {
		return fmt.Errorf("-confirm-execute: who is WELL_ZHEN_EXEC_DSN: %w", err)
	}
	if who != want {
		return fmt.Errorf("-confirm-execute: WELL_ZHEN_EXEC_DSN logs in as %q; the executor runs only as %s", who, want)
	}
	return nil
}

// caps is {Zhen pool, board pool}.
func (p *wellPools) caps() [2]int {
	if p.overnight {
		return [2]int{overnightZhenPoolMax, overnightBoardPoolMax}
	}
	return [2]int{zhenPoolMax, boardPoolMax}
}

var pools = &wellPools{getenv: os.Getenv}

// zhen is the Zhen pool; what names the flag that needs it, for the error.
func (p *wellPools) zhen(ctx context.Context, what string) (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.zhenDB != nil {
		return p.zhenDB, nil
	}
	db, err := p.open(ctx, "WELL_ZHEN_DSN", "unheaded_zhen", what, p.caps()[0])
	if err != nil {
		return nil, err
	}
	p.zhenDB = db
	return db, nil
}

// boardPool is the board pool.
func (p *wellPools) boardPool(ctx context.Context, what string) (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.board != nil {
		return p.board, nil
	}
	db, err := p.open(ctx, "WELL_APP_ZHEN_DSN", "unheaded_app", what, p.caps()[1])
	if err != nil {
		return nil, err
	}
	p.board = db
	return db, nil
}

func (p *wellPools) open(ctx context.Context, env, dbname, what string, max int) (*sql.DB, error) {
	dsn := strings.TrimSpace(p.getenv(env))
	if dsn == "" {
		return nil, fmt.Errorf("%s needs %s (%s)", what, env, dbname)
	}
	warnIfInsecureDSN(dsn)
	db, err := database.OpenDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", what, env, err)
	}
	db.SetMaxOpenConns(max)
	db.SetMaxIdleConns(max)
	db.SetConnMaxLifetime(5 * time.Minute)
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%s: the Well is unreachable (%s): %w", what, env, err)
	}
	return db, nil
}

// close closes whatever was opened; main defers it.
func (p *wellPools) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.zhenDB != nil {
		_ = p.zhenDB.Close()
		p.zhenDB = nil
	}
	if p.board != nil {
		_ = p.board.Close()
		p.board = nil
	}
	if p.execDB != nil {
		_ = p.execDB.Close()
		p.execDB = nil
	}
}

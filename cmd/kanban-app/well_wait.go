// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

// kanban-app's one home is the Well (ADR-147 Phase 16). Without it the
// board waits, read-only, and says so: the task routes answer 503 {"error":
// "the Well is unavailable"}, /health says "well":"waiting", and the Well is
// retried every 1 s, doubling to 30 s. The SQLite fallback of 2026-10-28
// is gone: it split the board into a second copy whenever the Well was
// slow at start.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"unheaded/pkg/database"
	"unheaded/pkg/httputil"
)

// errWellUnavailable is every store call while the Well is not connected.
var errWellUnavailable = errors.New("the Well is unavailable")

// wellNotMigrated is a connect error retrying cannot fix: the Well answers
// but lacks kanban's migrations. main refuses to start on it.
type wellNotMigrated struct{ err error }

func (e wellNotMigrated) Error() string {
	return "the Well is not migrated for kanban-app: " + e.err.Error()
}
func (e wellNotMigrated) Unwrap() error { return e.err }

// wellWait is the retry's first wait and its cap.
var wellWait = [2]time.Duration{time.Second, 30 * time.Second}

// connectTaskStore opens the Well as app_kanban. Tests replace it.
var connectTaskStore = func(ctx context.Context) (TaskStore, error) {
	db, err := database.Connect(ctx, database.AppKanbanConfig())
	st, serr := wellStore(db, err)
	switch {
	case serr != nil:
		return nil, wellNotMigrated{serr}
	case st == nil && err == nil:
		return nil, errors.New("no store")
	case st == nil:
		return nil, err
	}
	return st, nil
}

// waitForWell calls connect until it returns a store, waiting minWait after
// the first failure and doubling to maxWait. A not-migrated Well, or the
// end of ctx, returns the error.
func waitForWell(ctx context.Context, connect func(context.Context) (TaskStore, error), minWait, maxWait time.Duration) (TaskStore, error) {
	wait := minWait
	for {
		st, err := connect(ctx)
		if err == nil {
			return st, nil
		}
		var nm wellNotMigrated
		if errors.As(err, &nm) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for the Well: %w", ctx.Err())
		case <-time.After(wait):
		}
		wait = min(wait*2, maxWait)
	}
}

// wellGate is the TaskStore the server and the TaskManager hold from the
// start. Until the Well arrives every call answers errWellUnavailable.
type wellGate struct {
	mu      sync.RWMutex
	st      TaskStore
	onReady []func()
}

func newWellGate() *wellGate { return &wellGate{} }

func (g *wellGate) store() TaskStore {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.st
}

// storeAs is st as a T when the store has that ability, looking behind the
// Well's gate. The server holds the gate, so asserting on its store finds only
// what the gate itself has. False while the Well is not connected.
func storeAs[T any](st TaskStore) (T, bool) {
	if g, ok := st.(*wellGate); ok {
		st = g.store()
	}
	t, ok := st.(T)
	return t, ok
}

// ready reports whether the Well is connected.
func (g *wellGate) ready() bool { return g.store() != nil }

// state is /health's well detail.
func (g *wellGate) state() string {
	if g.ready() {
		return "connected"
	}
	return "waiting"
}

// attach connects the Well and runs the OnReady callbacks.
func (g *wellGate) attach(st TaskStore) {
	g.mu.Lock()
	g.st = st
	fns := g.onReady
	g.onReady = nil
	g.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// OnReady runs fn once the Well is connected (now, if it is).
func (g *wellGate) OnReady(fn func()) {
	g.mu.Lock()
	if g.st == nil {
		g.onReady = append(g.onReady, fn)
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()
	fn()
}

func (g *wellGate) GetAllTasks() ([]Task, error) {
	if st := g.store(); st != nil {
		return st.GetAllTasks()
	}
	return nil, errWellUnavailable
}

func (g *wellGate) GetTask(id string) (*Task, error) {
	if st := g.store(); st != nil {
		return st.GetTask(id)
	}
	return nil, errWellUnavailable
}

func (g *wellGate) CreateTask(task *Task) (*Task, error) {
	if st := g.store(); st != nil {
		return st.CreateTask(task)
	}
	return nil, errWellUnavailable
}

func (g *wellGate) ChangeTask(id string, seen time.Time, c database.CardChange) (*Task, error) {
	if st := g.store(); st != nil {
		return st.ChangeTask(id, seen, c)
	}
	return nil, errWellUnavailable
}

func (g *wellGate) DeleteTask(id string, seen time.Time) error {
	if st := g.store(); st != nil {
		return st.DeleteTask(id, seen)
	}
	return errWellUnavailable
}

// Digest implements digester.
func (g *wellGate) Digest(ctx context.Context) (string, error) {
	st := g.store()
	if st == nil {
		return "", errWellUnavailable
	}
	if d, ok := st.(digester); ok {
		return d.Digest(ctx)
	}
	return "", errNoDigest
}

func (g *wellGate) archive() (archiveStore, error) {
	st := g.store()
	if st == nil {
		return nil, errWellUnavailable
	}
	if a, ok := st.(archiveStore); ok {
		return a, nil
	}
	return nil, errNoArchive
}

// GetDeletedTasks implements archiveStore.
func (g *wellGate) GetDeletedTasks() ([]Task, error) {
	a, err := g.archive()
	if err != nil {
		return nil, err
	}
	return a.GetDeletedTasks()
}

// GetArchivedTasks implements archiveStore.
func (g *wellGate) GetArchivedTasks() ([]Task, error) {
	a, err := g.archive()
	if err != nil {
		return nil, err
	}
	return a.GetArchivedTasks()
}

// RestoreTask implements archiveStore.
func (g *wellGate) RestoreTask(id string, seen time.Time) (*Task, error) {
	a, err := g.archive()
	if err != nil {
		return nil, err
	}
	return a.RestoreTask(id, seen)
}

func (g *wellGate) TaskCount() (int, error) {
	if st := g.store(); st != nil {
		return st.TaskCount()
	}
	return 0, errWellUnavailable
}

// NewestChange asks the Well when the board last changed.
func (g *wellGate) NewestChange(ctx context.Context) (time.Time, bool, error) {
	if st := g.store(); st != nil {
		return newestChange(ctx, st)
	}
	return time.Time{}, false, errWellUnavailable
}

// pinger is a store that can say whether it answers.
type pinger interface {
	Ping(ctx context.Context) error
}

var _ pinger = (*PgStore)(nil) // the board's real store must say it

// Ping asks the Well whether it answers. A store that cannot be asked (a
// test's) is as good as its being there.
func (g *wellGate) Ping(ctx context.Context) error {
	st := g.store()
	if st == nil {
		return errWellUnavailable
	}
	if p, ok := st.(pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (g *wellGate) Close() error {
	if st := g.store(); st != nil {
		return st.Close()
	}
	return nil
}

// openWell gives the server's gate the Well: once now, and while it does
// not answer, in the background until it does. A Well that answers but is
// not migrated stops the process, as before (no fallback would split the
// board).
func openWell(ctx context.Context, g *wellGate) {
	// Read the two package variables once, here: the retry goroutine below
	// outlives this call, and a test that restores them must not race it.
	connect, wait := connectTaskStore, wellWait
	st, err := connect(ctx)
	if err == nil {
		g.attach(st)
		log.Info().Msg("Postgres connected — kanban tasks persisted to The Well")
		return
	}
	var nm wellNotMigrated
	if errors.As(err, &nm) {
		log.Fatal().Err(err).Msg("The Well answers but is not migrated for kanban-app: refusing to start (run well-migrate; no fallback, it would split the board)")
	}
	log.Warn().Err(err).Msg("the Well is not answering: the board waits, read-only, and retries")
	go func() {
		st, err := waitForWell(ctx, connect, wait[0], wait[1])
		if err != nil {
			if errors.As(err, &nm) {
				log.Fatal().Err(err).Msg("The Well answers but is not migrated for kanban-app: refusing to start")
			}
			return // ctx ended
		}
		g.attach(st)
		log.Info().Msg("the Well answered: kanban tasks persisted to The Well")
	}()
}

// refuseWhileWaiting answers 503 {"error":"the Well is unavailable"} while
// the Well is not connected.
func (s *Server) refuseWhileWaiting(w http.ResponseWriter) bool {
	if s.well == nil || s.well.ready() {
		return false
	}
	httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errWellUnavailable.Error()})
	return true
}

// wellState is /health's well detail: "connected", "waiting", or "" for a
// server built without the Well (tests with their own store).
func (s *Server) wellState() string {
	if s.well == nil {
		return ""
	}
	return s.well.state()
}

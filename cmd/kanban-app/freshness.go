// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// The board's freshness (ADR-116, S-MONITOR-MONITORS case f). In late 2026
// nobody and nothing fed the board for six weeks and no check failed: a
// board that does not change has no failing check. The gauge
//
//	unheaded_kanban_board_last_change_timestamp_seconds
//
// is the newest updated_at in kanban_tasks, deleted and archived cards
// included, asked of the Well on a ticker. Not what the server holds in
// memory: another writer's change counts, and a card the Well never took
// does not. While the Well does not answer, or the board is empty, there is
// no series: the last value would go on saying "changed lately".

// envFreshnessInterval is how often the Well is asked: a duration above
// zero, 5m unless set.
const (
	envFreshnessInterval     = "KANBAN_FRESHNESS_INTERVAL"
	defaultFreshnessInterval = 5 * time.Minute
)

// freshnessInterval reads the setting. One that is no duration above zero is
// an error, never the default.
func freshnessInterval() (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(envFreshnessInterval))
	if v == "" {
		return defaultFreshnessInterval, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s=%q: want a duration above zero, such as 5m", envFreshnessInterval, v)
	}
	return d, nil
}

// changeReader is a store that can say when the board last changed. ok is
// false for a board with no card.
type changeReader interface {
	NewestChange(ctx context.Context) (at time.Time, ok bool, err error)
}

// errNoChangeTime is a store that keeps no times (a test's stub).
var errNoChangeTime = errors.New("the store cannot say when the board last changed")

// boardFreshness holds the last answer of the Well.
type boardFreshness struct {
	interval time.Duration
	store    func() TaskStore
	now      func() time.Time

	mu     sync.Mutex
	known  bool
	change time.Time // the newest updated_at
	readAt time.Time // when the Well said so
}

func newBoardFreshness(store func() TaskStore) *boardFreshness {
	return &boardFreshness{interval: defaultFreshnessInterval, store: store, now: time.Now}
}

// run asks the Well now and at every interval until ctx ends, and then
// takes the answer away.
func (f *boardFreshness) run(ctx context.Context) {
	defer f.set(time.Time{}, false)
	t := time.NewTicker(f.interval)
	defer t.Stop()
	for ctx.Err() == nil {
		f.readOnce(ctx)
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

// readOnce asks the Well once. One read may take as long as one interval;
// the Well's own limit (WELL_IO_TIMEOUT) is usually shorter.
func (f *boardFreshness) readOnce(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, f.interval)
	defer cancel()
	at, ok, err := newestChange(ctx, f.store())
	f.set(at, ok && err == nil)
}

// newestChange asks st, which is the Well's gate or the Well's own store.
func newestChange(ctx context.Context, st TaskStore) (time.Time, bool, error) {
	cr, ok := st.(changeReader)
	if !ok {
		return time.Time{}, false, errNoChangeTime
	}
	return cr.NewestChange(ctx)
}

func (f *boardFreshness) set(change time.Time, known bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.change, f.known, f.readAt = change, known, f.now()
}

// value is the gauge: the newest change as Unix seconds, or nothing. An
// answer nobody has renewed for three intervals is not repeated: a read may
// take one, so two can pass between answers while all is well.
func (f *boardFreshness) value() (float64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.known || f.now().Sub(f.readAt) > 3*f.interval {
		return 0, false
	}
	return float64(f.change.Unix()), true
}

// watchBoardFreshness starts the loop with the interval of the environment.
// main calls it; a server a test builds asks nothing by itself.
func (s *Server) watchBoardFreshness() error {
	d, err := freshnessInterval()
	if err != nil {
		return err
	}
	s.freshness.interval = d
	go s.freshness.run(s.ctx)
	return nil
}

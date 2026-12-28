// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const freshnessSeries = "unheaded_kanban_board_last_change_timestamp_seconds"

// boardChange is the gauge on the server's /metrics page, or ok false when
// the series is not there.
func boardChange(t *testing.T, s *Server) (unix float64, ok bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.SplitSeq(rec.Body.String(), "\n") {
		if strings.HasPrefix(line, freshnessSeries+" ") {
			v, err := strconv.ParseFloat(strings.TrimPrefix(line, freshnessSeries+" "), 64)
			if err != nil {
				t.Fatalf("not a number: %s", line)
			}
			return v, true
		}
	}
	return 0, false
}

// freshServer is a server whose store is the Well's own (PgStore) on the
// package's fake of the Well. Nothing here dials a port.
func freshServer(t *testing.T, w *fakeWell) (*Server, *wellGate) {
	t.Helper()
	w.ledger = []string{"003_app_schema.sql", "007_grants.sql"}
	g := newWellGate()
	s := newServerOnGate(Config{}, g)
	t.Cleanup(s.cancel)
	st, err := wellStore(openFakeWell(t, w), nil)
	if err != nil {
		t.Fatal(err)
	}
	g.attach(st)
	return s, g
}

// Case (f) of S-MONITOR-MONITORS: the board was fed by nobody for six weeks
// and no check failed, because a board that does not change has none. The
// gauge is the newest updated_at on the board, asked of the Well.
func TestBoardFreshnessIsAskedOfTheWell(t *testing.T) {
	t0 := time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)
	w := &fakeWell{}
	w.setNewest(t0, nil)
	s, _ := freshServer(t, w)

	if _, ok := boardChange(t, s); ok {
		t.Fatal("the series is there before the Well was asked")
	}
	s.freshness.readOnce(context.Background())
	if v, ok := boardChange(t, s); !ok || v != float64(t0.Unix()) {
		t.Fatalf("gauge = %v %v, want %d", v, ok, t0.Unix())
	}

	// Not what the board holds in memory: a card moved in the Well by
	// another writer (the scheduler, a migration, psql) is seen at the next
	// read, and a card in memory that the Well never took is not.
	s.tasksMu.Lock()
	s.tasks = append(s.tasks, Task{ID: "only-in-memory", UpdatedAt: t0.Add(48 * time.Hour)})
	s.tasksMu.Unlock()
	s.freshness.readOnce(context.Background())
	if v, _ := boardChange(t, s); v != float64(t0.Unix()) {
		t.Errorf("gauge = %v after a change in memory only, want the Well's %d", v, t0.Unix())
	}
	t1 := t0.Add(72 * time.Hour)
	w.setNewest(t1, nil)
	s.freshness.readOnce(context.Background())
	if v, _ := boardChange(t, s); v != float64(t1.Unix()) {
		t.Errorf("gauge = %v after the Well changed, want %d", v, t1.Unix())
	}
	if n := w.newestAsked(); n != 3 {
		t.Errorf("the Well was asked %d times for three reads", n)
	}
}

// While the Well does not answer there is no series: the last value would
// say "changed lately" for as long as the Well is down. When it answers
// again the gauge is the Well's, not the one from before.
func TestBoardFreshnessGoesWithTheWell(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	w := &fakeWell{}
	w.setNewest(t0, nil)
	s, _ := freshServer(t, w)
	s.freshness.readOnce(context.Background())
	if _, ok := boardChange(t, s); !ok {
		t.Fatal("no series with the Well answering")
	}

	w.setNewest(time.Time{}, errors.New("connection refused"))
	s.freshness.readOnce(context.Background())
	if v, ok := boardChange(t, s); ok {
		t.Fatalf("gauge = %v while the Well does not answer, want no series", v)
	}

	t1 := t0.Add(time.Hour)
	w.setNewest(t1, nil)
	s.freshness.readOnce(context.Background())
	if v, ok := boardChange(t, s); !ok || v != float64(t1.Unix()) {
		t.Errorf("gauge = %v %v after the Well came back, want %d", v, ok, t1.Unix())
	}
}

// No Well yet (the gate waits), an empty board, a store that keeps no
// times: nothing is known, so nothing is exported.
func TestBoardFreshnessUnknown(t *testing.T) {
	t.Run("the gate waits for the Well", func(t *testing.T) {
		s := newServerOnGate(Config{}, newWellGate())
		t.Cleanup(s.cancel)
		s.freshness.readOnce(context.Background())
		if v, ok := boardChange(t, s); ok {
			t.Errorf("gauge = %v with no Well", v)
		}
	})
	t.Run("an empty board", func(t *testing.T) {
		w := &fakeWell{}
		w.setNewest(time.Time{}, nil) // MAX() of no rows is NULL
		s, _ := freshServer(t, w)
		s.freshness.readOnce(context.Background())
		if v, ok := boardChange(t, s); ok {
			t.Errorf("gauge = %v for a board with no card", v)
		}
	})
	t.Run("a store that keeps no times", func(t *testing.T) {
		g := newWellGate()
		s := newServerOnGate(Config{}, g)
		t.Cleanup(s.cancel)
		g.attach(&stubStore{})
		s.freshness.readOnce(context.Background())
		if v, ok := boardChange(t, s); ok {
			t.Errorf("gauge = %v from a store that cannot say", v)
		}
	})
}

// A read nobody has renewed for three intervals is not repeated: if the
// loop ever stops, the series goes, and the absent rule speaks.
func TestBoardFreshnessOldReadIsDropped(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	w := &fakeWell{}
	w.setNewest(t0, nil)
	s, _ := freshServer(t, w)
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	s.freshness.now = func() time.Time { return now }
	s.freshness.interval = 5 * time.Minute
	s.freshness.readOnce(context.Background())
	now = now.Add(15 * time.Minute)
	if _, ok := boardChange(t, s); !ok {
		t.Error("a read 15m old is dropped at a 5m interval; three intervals are allowed")
	}
	now = now.Add(time.Second)
	if v, ok := boardChange(t, s); ok {
		t.Errorf("gauge = %v from a read older than three intervals", v)
	}
}

// The loop asks at once and then every interval, and stops with its context.
func TestBoardFreshnessLoop(t *testing.T) {
	w := &fakeWell{}
	w.setNewest(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), nil)
	s, _ := freshServer(t, w)
	s.freshness.interval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.freshness.run(ctx); close(done) }()
	deadline := time.Now().Add(20 * time.Second)
	for w.newestAsked() < 3 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if n := w.newestAsked(); n < 3 {
		t.Fatalf("asked %d times in 20s at a 10ms interval", n)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the loop did not stop with its context")
	}
	// At once, not when the read has grown old: at 5m that is a quarter of an hour.
	s.freshness.interval = time.Hour
	if v, ok := boardChange(t, s); ok {
		t.Errorf("gauge = %v from a loop that has stopped", v)
	}
	n := w.newestAsked()
	time.Sleep(50 * time.Millisecond)
	if w.newestAsked() != n {
		t.Error("the Well was asked after the loop's context ended")
	}
}

// KANBAN_FRESHNESS_INTERVAL: 5m unless set; a value that is no duration
// above zero is refused, never replaced by the default.
func TestFreshnessIntervalSetting(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 5 * time.Minute, "30s": 30 * time.Second, " 1h ": time.Hour} {
		t.Setenv(envFreshnessInterval, v)
		if got, err := freshnessInterval(); err != nil || got != want {
			t.Errorf("%q: %v %v, want %v", v, got, err, want)
		}
	}
	for _, v := range []string{"0", "0s", "-5m", "5", "often"} {
		t.Setenv(envFreshnessInterval, v)
		if got, err := freshnessInterval(); err == nil || !strings.Contains(err.Error(), envFreshnessInterval) {
			t.Errorf("%q: %v %v, want an error naming the setting", v, got, err)
		}
	}
}

// deafStore answers when its context ends, as a Well does that takes the
// question and never answers it.
type deafStore struct {
	stubStore
	asked chan struct{}
}

func (d *deafStore) NewestChange(ctx context.Context) (time.Time, bool, error) {
	close(d.asked)
	<-ctx.Done()
	return time.Time{}, false, ctx.Err()
}

// One read has a limit of its own, one interval: the connection's limit
// (WELL_IO_TIMEOUT) can be switched off, and then a silent Well would hold
// the loop for ever (review S15). The read ends, and there is no series.
func TestBoardFreshnessReadHasItsOwnLimit(t *testing.T) {
	g := newWellGate()
	s := newServerOnGate(Config{}, g)
	t.Cleanup(s.cancel)
	deaf := &deafStore{asked: make(chan struct{})}
	g.attach(deaf)
	s.freshness.interval = 50 * time.Millisecond
	done := make(chan struct{})
	go func() { s.freshness.readOnce(context.Background()); close(done) }()
	<-deaf.asked
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a read of a Well that never answers was still waiting after 5s, at an interval of 50ms")
	}
	if v, ok := boardChange(t, s); ok {
		t.Errorf("gauge = %v from a Well that never answered", v)
	}
}

// --- the fake Well's part (pgstore_ledger_test.go holds the driver) ---

var newestMu sync.Mutex

func (w *fakeWell) setNewest(at time.Time, err error) {
	newestMu.Lock()
	defer newestMu.Unlock()
	w.newest, w.newestErr = at, err
}

func (w *fakeWell) newestAsked() int {
	newestMu.Lock()
	defer newestMu.Unlock()
	return w.asked
}

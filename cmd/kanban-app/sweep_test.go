// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/database"
	wotanClient "unheaded/pkg/wotan-client"
)

// A null among the phases or milestones used to end the process: the message
// is read on the stream's goroutine, which nothing recovers.
func TestHandleTimelineUpdate_ANullEntryIsLeftOut(t *testing.T) {
	tm := NewTimelineManager(nil)
	payload := `{"phases":[null,{"id":"p","name":"P","milestones":["m"]}],"milestones":[null,{"id":"m","name":"M"}]}`
	if err := tm.HandleTimelineUpdate([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	if n := len(tm.GetTimelineTasks()); n != 2 {
		t.Errorf("%d cards, want the phase and the milestone", n)
	}
	if tl := tm.GetTimeline(); len(tl.Phases) != 1 || len(tl.Milestones) != 1 {
		t.Errorf("the page is sent %d phases and %d milestones, want 1 and 1", len(tl.Phases), len(tl.Milestones))
	}
}

// /api/v1/tasks/deleted is a list, so a card of that name could be made but
// never read, changed or deleted under its own address.
func TestValidateTaskInput_AListsNameIsNoCardID(t *testing.T) {
	for _, id := range []string{"deleted", "archived", "completed"} {
		if err := validateTaskInput(&Task{ID: id, Title: "t", Status: "todo"}); err == nil {
			t.Errorf("a card named %q is taken", id)
		}
	}
	if err := validateTaskInput(&Task{ID: "deleted-1", Title: "t", Status: "todo"}); err != nil {
		t.Error(err)
	}
}

// The caller's X-Request-ID goes into the answer and every log line.
func TestRequestID_AnOversizedOneIsReplaced(t *testing.T) {
	h := requestIDMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for id, kept := range map[string]bool{"abc-123": true, strings.Repeat("a", 128): true, strings.Repeat("a", 129): false} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Request-ID", id)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("X-Request-ID"); got == "" || (got == id) != kept {
			t.Errorf("an id of %d bytes: answered %d bytes, kept %v, want %v", len(id), len(got), got == id, kept)
		}
	}
}

// earlyBus delivers a timeline as soon as the stream opens, which is before
// serverWithWotan has its server.
type earlyBus struct{ taken chan struct{} }

func (b *earlyBus) Subscribe(_ context.Context, topic, _ string) (*wotanClient.Subscriber, error) {
	return &wotanClient.Subscriber{Topic: topic, Status: "approved"}, nil
}
func (b *earlyBus) Publish(context.Context, string, []byte) error { return nil }
func (b *earlyBus) GetMessages(context.Context, string, int64, int) ([]*wotanClient.Message, error) {
	return nil, nil
}
func (b *earlyBus) StreamMessages(ctx context.Context, topic string) (<-chan *wotanClient.Message, error) {
	ch := make(chan *wotanClient.Message)
	if topic == TopicTimelineUpdates {
		go func() {
			for {
				select {
				case ch <- &wotanClient.Message{Topic: topic, Payload: `{"milestones":[{"id":"m","name":"M"}]}`}:
				case <-ctx.Done():
					return
				}
				select {
				case b.taken <- struct{}{}:
				default:
				}
			}
		}()
	}
	return ch, nil
}
func (b *earlyBus) Close() error { return nil }

// Run with -race: the stream's goroutine asks for the server while main sets it.
func TestServerWithWotan_AMessageBeforeTheServer(t *testing.T) {
	bus := &earlyBus{taken: make(chan struct{})}
	srv, err := serverWithWotan(Config{}, bus, newWellGate(), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.cancel()
	for range 3 {
		<-bus.taken
	}
	if err := srv.taskManager.Close(); err != nil {
		t.Fatal(err)
	}
}

// An event from a runner whose clock was ahead does not stop the board's
// progress until that time has come.
func TestSweepProgressFromAClockThatWasAhead(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	tr := newRunbookProgressTracker()
	tr.now = func() time.Time { return now }
	at := func(step int, ts time.Time) RunbookProgress {
		return RunbookProgress{Runbook: "a/b", Step: step, Total: 5, State: "running", TS: ts.UnixMilli()}
	}
	tr.Record(at(1, now.Add(24*time.Hour)))
	if !tr.Record(at(2, now)) {
		t.Error("an event of now was refused for one of tomorrow")
	}
	if tr.Record(at(1, now.Add(-time.Second))) {
		t.Error("an older event replaced a newer one")
	}
	// A little ahead is not wrong.
	tr.Record(at(3, now.Add(30*time.Second)))
	if tr.Record(at(2, now.Add(time.Second))) {
		t.Error("an older event replaced one from a clock 30 s ahead")
	}
}

// Opening Zhen's database is under the same limit as reading it: a card's
// detail waited as long as the database took.
func TestSweepOpeningTheRunsIsLimited(t *testing.T) {
	dirWithZhen(t)
	was := agentRunWarned.Swap(false)
	t.Cleanup(func() { agentRunWarned.Store(was) })
	asked := false
	s := &Server{store: &PgStore{}, openRuns: func(ctx context.Context, _ database.Config) (*sql.DB, error) {
		asked = true
		if by, ok := ctx.Deadline(); !ok || time.Until(by) > agentRunLookupLimit {
			t.Errorf("no limit on the open (%v)", by)
		}
		return nil, errors.New("down")
	}}
	if s.agentRunFor(context.Background(), "c") != nil || !asked {
		t.Error("the open was not asked, or a run came of it")
	}
}

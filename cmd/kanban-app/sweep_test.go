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
	"testing/synctest"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/database"
	wotanClient "unheaded/pkg/wotan-client"
	"unheaded/pkg/wotan-client/mock"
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

// PUT /api/v1/tasks/{id}, the way the page saves, has the limits of a create.
// A card another writer made longer can still be saved while it does not grow.
func TestSweepAnEditHasTheLimitsOfACreate(t *testing.T) {
	long := card("long")
	long.Title, long.Description = strings.Repeat("t", 300), strings.Repeat("d", 1200)
	boards(t, []Task{card("a"), long}, func(t *testing.T, s *Server, w *memWell, _ *told) {
		for _, c := range []struct {
			id, field string
			length    int
			want      int
		}{
			{"a", "title", 200, 200}, {"a", "title", 201, 400},
			{"a", "description", 1000, 200}, {"a", "description", 1001, 400},
			{"long", "title", 300, 200}, {"long", "title", 301, 400},
			{"long", "description", 1200, 200}, {"long", "description", 1201, 400},
			{"long", "description", 1100, 200}, {"long", "description", 1101, 400},
		} {
			body := `{"` + c.field + `":"` + strings.Repeat("ü", c.length) + `","updated_at":"` + at(w.row(c.id)) + `"}`
			if code, m := call(s, http.MethodPut, "/api/v1/tasks/"+c.id, body); code != c.want {
				t.Errorf("%s: a %s of %d characters: %d %v, want %d", c.id, c.field, c.length, code, m, c.want)
			}
		}
	})
}

// A card made over the bus has no list's name either.
func TestSweepABusCardHasNoListsName(t *testing.T) {
	boards(t, nil, func(t *testing.T, s *Server, w *memWell, _ *told) {
		if s.taskManager == nil {
			t.Skip("no bus on the standalone board")
		}
		for id, taken := range map[string]bool{"deleted": false, "archived": false, "completed": false, "fine": true} {
			err := s.taskManager.handleMessage(taskMsg(t, TopicTasksCreated, id))
			if _, there := w.GetTask(id); (err == nil) != taken || (there == nil) != taken {
				t.Errorf("%q: %v, in the Well: %v; want taken %v", id, err, there == nil, taken)
			}
		}
	})
}

// as_of is the last time the Well answered. It must stand still while the
// Well is away, or old cards are said to be new.
func TestSweepAsOfStandsStillWhileTheWellIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		y := &wellSync{every: time.Second, tell: func(string, any) {}}
		y.set(nil)
		answered := time.Now()
		for range 3 {
			time.Sleep(time.Minute)
			y.set(errors.New("connection refused"))
		}
		if st := y.state(); !st.ReadOnly || st.AsOf == nil || !st.AsOf.Equal(answered) {
			t.Errorf("%+v, want read-only as of %v", st, answered)
		}
	})
}

// hungWell takes a question and never answers it.
type hungWell struct{ TaskStore }

func (hungWell) Digest(ctx context.Context) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestSweepAWellThatHangsIsAWellThatIsAway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		y := &wellSync{every: time.Second, store: hungWell{}, board: &boardCopy{}, tell: func(string, any) {}}
		began := time.Now()
		y.step(ctx)
		if took := time.Since(began); took != wellPollFloor || !y.state().ReadOnly {
			t.Errorf("after %v: %+v; want read-only after %v", took, y.state(), wellPollFloor)
		}
	})
}

// The bucket fills again with time, to the burst and no further; a client
// still asking keeps its bucket, one long gone does not, and the cleaning
// ends with its context (synctest fails while a goroutine is left).
func TestSweepRateLimiterOverTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		rl := NewRateLimiter(ctx, 60, 3)
		taken := func(ip string) (n int) {
			for rl.Allow(ip) {
				n++
			}
			return n
		}
		if n := taken("a"); n != 3 {
			t.Errorf("a burst of %d, want 3", n)
		}
		time.Sleep(2 * time.Second)
		if n := taken("a"); n != 2 {
			t.Errorf("%d after two seconds at one a second, want 2", n)
		}
		time.Sleep(time.Minute)
		if n := taken("a"); n != 3 {
			t.Errorf("%d after a minute, want the burst of 3", n)
		}
		held := func() (ips string) {
			rl.mu.RLock()
			defer rl.mu.RUnlock()
			for _, ip := range []string{"a", "b"} {
				if rl.clients[ip] != nil {
					ips += ip
				}
			}
			return ips
		}
		for minute := range 16 {
			time.Sleep(time.Minute)
			rl.Allow("b")
			if got := held(); minute == 6 && got != "ab" {
				t.Errorf("after 7 minutes, past a cleaning, buckets of %q are held, want both", got)
			}
		}
		if got := held(); got != "b" {
			t.Errorf("after 16 minutes without a word from a, buckets of %q are held, want b's", got)
		}
		cancel()
	})
}

// What stands in front of every route, through the handler main serves.
func TestSweepTheServedHandlersMiddleware(t *testing.T) {
	boards(t, nil, func(t *testing.T, s *Server, _ *memWell, _ *told) {
		h, err := s.buildHandler(auth.ServiceAuthConfig{ServiceName: "kanban-app"})
		if err != nil {
			t.Fatal(err)
		}
		ask := func(method, path, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Origin", allowedOrigins[0])
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		w := ask(http.MethodGet, "/api/v1/tasks", "")
		if w.Header().Get("X-Request-ID") == "" || w.Header().Get("Access-Control-Allow-Origin") != allowedOrigins[0] {
			t.Errorf("headers %v, want a request ID and the allowed origin", w.Header())
		}
		// Refused for its size: the start of it alone is a card.
		one := `{"id":"big","title":"t","status":"todo"}`
		if w := ask(http.MethodPost, "/api/v1/tasks", strings.Repeat(" ", 1<<20)+one); w.Code != http.StatusBadRequest {
			t.Errorf("a body over 1 MiB: %d, want 400", w.Code)
		}
		if w := ask(http.MethodPost, "/api/v1/tasks", strings.Repeat(" ", 1<<19)+one); w.Code != http.StatusCreated {
			t.Errorf("a body under 1 MiB: %d %s, want 201", w.Code, w.Body)
		}
	})
}

// Close waits for a publish under way, and not for ever.
func TestSweepCloseDoesNotWaitForEver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := &slowBus{MockClient: mock.NewMockClient(mock.WithAutoApprove()), release: make(chan struct{}), ended: make(chan error, 1)}
		tm, err := NewTaskManager(bus, func(string, any) {}, nil)
		if err != nil {
			t.Fatal(err)
		}
		before := time.Now()
		task := &Task{ID: "late", Title: "Late", Status: "todo"}
		if err := tm.CreateTask(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		if !task.CreatedAt.Equal(before) {
			t.Errorf("created at %v, want %v", task.CreatedAt, before)
		}
		_ = tm.Close()
		if took := time.Since(before); took != 5*time.Second {
			t.Errorf("Close took %v with a publish that hangs, want 5 s", took)
		}
		close(bus.release)
		<-bus.ended
		tm.inflight.Wait()
	})
}

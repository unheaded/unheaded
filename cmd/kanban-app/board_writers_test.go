// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/database"
	utls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
	wotanClient "unheaded/pkg/wotan-client"
	"unheaded/pkg/wotan-client/mock"
)

// The board is one writer of several. These tests write the store behind its
// back, as zhen-agentd's worker, the Champion or an SQL seed do, and ask that
// nothing of theirs is undone. board_writers_wellint_test.go asks the same of
// PostgreSQL.

// memWell is the Well's rule in memory: every write renews updated_at, and a
// deleted card stays as a row.
type memWell struct {
	mu      sync.Mutex
	rows    map[string]Task
	clock   time.Time
	version int
	down    error
	reads   int // whole reads
	digests int
	onRead  func() // runs after a whole read has its answer
}

func newMemWell(cards ...Task) *memWell {
	m := &memWell{rows: map[string]Task{}, clock: time.Date(2026, 12, 26, 1, 2, 3, 123456000, time.UTC)}
	for _, c := range cards {
		m.write(c)
	}
	return m
}

// write is another writer: SQL, past every check of the board.
func (m *memWell) write(t Task) Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writeLocked(t)
}

func (m *memWell) writeLocked(t Task) Task {
	m.clock = m.clock.Add(time.Microsecond)
	m.version++
	t.UpdatedAt = m.clock
	m.rows[t.ID] = t
	return t
}

func (m *memWell) row(id string) Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rows[id]
}

func (m *memWell) setDown(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down = err
}

func (m *memWell) GetAllTasks() ([]Task, error) {
	m.mu.Lock()
	defer func() {
		hook := m.onRead
		m.mu.Unlock()
		if hook != nil {
			hook()
		}
	}()
	m.reads++
	var out []Task
	for _, t := range m.rows {
		if t.DeletedAt == nil && t.ArchivedAt == nil {
			out = append(out, t)
		}
	}
	return out, m.down
}

func (m *memWell) GetTask(id string) (*Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.rows[id]
	if m.down != nil {
		return nil, m.down
	}
	if !ok {
		return nil, ErrStoreNotFound
	}
	return &t, nil
}

func (m *memWell) CreateTask(t *Task) (*Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down != nil {
		return nil, m.down
	}
	if _, ok := m.rows[t.ID]; ok {
		return nil, ErrStoreExists
	}
	own := *t
	own.GUID = "made-by-the-well"
	saved := m.writeLocked(own)
	return &saved, nil
}

func (m *memWell) asSeenLocked(id string, seen time.Time) (Task, error) {
	t, ok := m.rows[id]
	switch {
	case m.down != nil:
		return t, m.down
	case !ok:
		return t, ErrStoreNotFound
	case t.DeletedAt != nil || t.ArchivedAt != nil || !t.UpdatedAt.Equal(seen):
		return t, &cardConflict{Now: t}
	}
	return t, nil
}

func (m *memWell) ChangeTask(id string, seen time.Time, c database.CardChange) (*Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.asSeenLocked(id, seen)
	if err != nil {
		return nil, err
	}
	applyChange(&t, c)
	t = m.writeLocked(t)
	return &t, nil
}

func (m *memWell) DeleteTask(id string, seen time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.asSeenLocked(id, seen)
	if err != nil {
		return err
	}
	now := m.clock
	t.DeletedAt = &now
	m.writeLocked(t)
	return nil
}

func (m *memWell) RestoreTask(id string, seen time.Time) (*Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.rows[id]
	if !ok {
		return nil, ErrStoreNotFound
	}
	if t.DeletedAt == nil || !t.UpdatedAt.Equal(seen) {
		return nil, &cardConflict{Now: t}
	}
	t.DeletedAt = nil
	t = m.writeLocked(t)
	return &t, nil
}

func (m *memWell) GetDeletedTasks() ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Task
	for _, t := range m.rows {
		if t.DeletedAt != nil {
			out = append(out, t)
		}
	}
	return out, m.down
}

func (m *memWell) GetArchivedTasks() ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Task
	for _, t := range m.rows {
		if t.DeletedAt == nil && t.ArchivedAt != nil {
			out = append(out, t)
		}
	}
	return out, m.down
}

func (m *memWell) Digest(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.digests++
	return fmt.Sprint(m.version), m.down
}

func (m *memWell) Ping(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.down
}
func (m *memWell) TaskCount() (int, error) { return len(m.rows), nil }
func (m *memWell) Close() error            { return nil }

// told is an open page: the kinds of the events it was sent since the last take.
type told struct{ ch chan []byte }

func openPage(s *Server) *told {
	l := &told{ch: make(chan []byte, 100)}
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	s.sseClients[l.ch] = true
	return l
}

func (l *told) take() string {
	var kinds []string
	for {
		select {
		case msg := <-l.ch:
			var e struct{ Type string }
			_ = json.Unmarshal(msg, &e)
			kinds = append(kinds, e.Type)
		default:
			return strings.Join(kinds, " ")
		}
	}
}

func card(id string) Task {
	return Task{ID: id, Title: "title " + id, Description: "text " + id, Status: "todo", Type: "task", Owner: "stevie", Progress: 5}
}

// boards runs f on the board with Wotan and on the standalone one, both on w
// behind the production gate, loaded once. No loop runs: f calls sync.step.
func boards(t *testing.T, cards []Task, f func(t *testing.T, s *Server, w *memWell, l *told)) {
	for _, mode := range []string{"wotan", "standalone"} {
		t.Run(mode, func(t *testing.T) {
			w := newMemWell(cards...)
			g := newWellGate()
			g.attach(w)
			var s *Server
			if mode == "wotan" {
				tm, err := NewTaskManager(mock.NewMockClient(mock.WithAutoApprove()), func(kind string, data interface{}) { s.broadcastUpdate(kind, data) }, g)
				if err != nil {
					t.Fatal(err)
				}
				if err := tm.loadFromStore(); err != nil {
					t.Fatal(err)
				}
				s = NewServerWithTaskManager(Config{}, tm, g)
				s.well = g
				t.Cleanup(func() { tm.inflight.Wait() })
			} else {
				s = newServerOnGate(Config{}, g)
			}
			t.Cleanup(s.cancel)
			s.sync = s.newWellSync(time.Hour)
			s.sync.step(s.ctx)
			l := openPage(s)
			f(t, s, w, l)
		})
	}
}

func call(s *Server, method, path, body string) (int, map[string]any) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if strings.HasPrefix(path, "/api/v1/tasks/") {
		s.handleTaskByID(w, r)
	} else {
		s.handleTasks(w, r)
	}
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

func at(t Task) string { return t.UpdatedAt.Format(time.RFC3339Nano) }

// The fault of 2026-12-26: the worker moves a card, the page then saves a
// description, and the whole card went back as the board remembered it.
func TestBoardEdit_WritesOnlyItsFieldsOnTheCardItSaw(t *testing.T) {
	boards(t, []Task{card("a")}, func(t *testing.T, s *Server, w *memWell, _ *told) {
		shown := w.row("a")

		// Nobody else wrote: only the named field changes.
		code, m := call(s, "PUT", "/api/v1/tasks/a", `{"description":"mine","updated_at":"`+at(shown)+`"}`)
		if now := w.row("a"); code != 200 || now.Description != "mine" || now.Title != "title a" || now.Owner != "stevie" || now.Progress != 5 {
			t.Fatalf("edit: %d, card %+v", code, now)
		}
		if got := m["task"].(map[string]any)["updated_at"]; got != at(w.row("a")) {
			t.Errorf("the answer's updated_at is %v, the Well's %s: the next save would be refused", got, at(w.row("a")))
		}

		// The worker takes the card; the page still shows the old one.
		shown = w.row("a")
		theirs := shown
		theirs.Status, theirs.Commits = "in-progress", `[{"hash":"x"}]`
		theirs = w.write(theirs)
		code, m = call(s, "PUT", "/api/v1/tasks/a", `{"description":"later","updated_at":"`+at(shown)+`"}`)
		if code != http.StatusConflict || m["reason"] != "changed" {
			t.Fatalf("an edit of a card somebody changed: %d %v, want 409 changed", code, m)
		}
		if now := w.row("a"); now != theirs {
			t.Errorf("the refused edit wrote: %+v, want %+v", now, theirs)
		}
		if now := m["task"].(map[string]any); now["status"] != "in-progress" || now["updated_at"] != at(theirs) {
			t.Errorf("the answer does not show the card as it is: %v", now)
		}

		// On the card as it is, the same edit goes through and keeps the move.
		code, _ = call(s, "PUT", "/api/v1/tasks/a", `{"description":"later","updated_at":"`+at(theirs)+`"}`)
		if now := w.row("a"); code != 200 || now.Description != "later" || now.Status != "in-progress" || now.Commits != theirs.Commits {
			t.Errorf("second try: %d, card %+v", code, now)
		}

		// PUT /api/v1/tasks: the fields not named stay, too.
		code, _ = call(s, "PUT", "/api/v1/tasks", `{"id":"a","title":"new","status":"review","updated_at":"`+at(w.row("a"))+`"}`)
		if now := w.row("a"); code != 200 || now.Title != "new" || now.Status != "review" || now.Description != "later" || now.Owner != "stevie" {
			t.Errorf("PUT of the collection: %d, card %+v", code, now)
		}
	})
}

func TestBoardWrite_MustSayWhatItSaw(t *testing.T) {
	boards(t, []Task{card("a")}, func(t *testing.T, s *Server, w *memWell, _ *told) {
		before := w.row("a")
		for _, tc := range []struct {
			method, path, body string
			want               int
		}{
			{"PUT", "/api/v1/tasks/a", `{"title":"x"}`, 428},
			{"PUT", "/api/v1/tasks", `{"id":"a","title":"x","status":"done"}`, 428},
			{"DELETE", "/api/v1/tasks/a", "", 428},
			{"DELETE", "/api/v1/tasks?id=a", "", 428},
			{"POST", "/api/v1/tasks/a/restore", "", 428},
			{"PUT", "/api/v1/tasks/none", `{"title":"x"}`, 404},
			{"PUT", "/api/v1/tasks/none", `{"title":"x","updated_at":"` + at(before) + `"}`, 404},
			{"DELETE", "/api/v1/tasks/a?updated_at=yesterday", "", 400},
			{"PUT", "/api/v1/tasks/a", `{"updated_at":"` + at(before) + `"}`, 400},
			{"PUT", "/api/v1/tasks/a", `{"status":"someday","updated_at":"` + at(before) + `"}`, 400},
			{"PUT", "/api/v1/tasks/a", `{"progress":101,"updated_at":"` + at(before) + `"}`, 400},
		} {
			if code, m := call(s, tc.method, tc.path, tc.body); code != tc.want {
				t.Errorf("%s %s %s: %d %v, want %d", tc.method, tc.path, tc.body, code, m, tc.want)
			}
		}
		if now := w.row("a"); now != before {
			t.Errorf("a refused write wrote: %+v", now)
		}
	})
}

// A deleted card comes back by restore alone.
func TestDeletedCard_IsNotRevived(t *testing.T) {
	boards(t, []Task{card("a"), card("b")}, func(t *testing.T, s *Server, w *memWell, l *told) {
		shown := w.row("a")
		gone := shown
		when := time.Now()
		gone.DeletedAt = &when
		gone = w.write(gone)

		code, m := call(s, "PUT", "/api/v1/tasks/a", `{"title":"back?","updated_at":"`+at(shown)+`"}`)
		if code != 409 || m["reason"] != "deleted" || w.row("a").DeletedAt == nil {
			t.Fatalf("edit of a deleted card: %d %v, deleted_at %v", code, m, w.row("a").DeletedAt)
		}
		if s.boardCopy().get("a") != nil || l.take() != "task.deleted" {
			t.Error("the board still shows the card the refusal found deleted")
		}
		// Not even an edit of the deleted card as it is.
		if code, _ := call(s, "PUT", "/api/v1/tasks/a", `{"title":"back?","updated_at":"`+at(gone)+`"}`); code != 409 {
			t.Errorf("edit of the deleted row: %d, want 409", code)
		}
		// Nor a create with its id.
		if code, _ := call(s, "POST", "/api/v1/tasks", `{"id":"a","title":"again","status":"todo"}`); code != 409 {
			t.Errorf("create over a deleted card: %d, want 409", code)
		}
		if w.row("a").Title != "title a" || w.row("a").DeletedAt == nil {
			t.Fatalf("the deleted card was written: %+v", w.row("a"))
		}

		// The Archive's list has it through the gate, and restore names it.
		_, m = call(s, "GET", "/api/v1/tasks/deleted", "")
		if m["count"] != float64(1) {
			t.Fatalf("deleted cards: %v", m)
		}
		l.take()
		code, _ = call(s, "POST", "/api/v1/tasks/a/restore?"+seenQuery(gone.UpdatedAt), "")
		if code != 200 || w.row("a").DeletedAt != nil || s.boardCopy().get("a") == nil || l.take() != "task.created" {
			t.Errorf("restore: %d, row %+v", code, w.row("a"))
		}

		// A delete made on an old copy deletes nothing.
		shown = w.row("b")
		theirs := shown
		theirs.Title = "still needed"
		w.write(theirs)
		code, m = call(s, "DELETE", "/api/v1/tasks/b?"+seenQuery(shown.UpdatedAt), "")
		if code != 409 || m["reason"] != "changed" || w.row("b").DeletedAt != nil {
			t.Errorf("delete of a changed card: %d %v", code, m)
		}
		if code, _ := call(s, "DELETE", "/api/v1/tasks/b?"+seenQuery(w.row("b").UpdatedAt), ""); code != 200 || w.row("b").DeletedAt == nil || s.boardCopy().get("b") != nil {
			t.Errorf("delete of the card as it is: %d", code)
		}
	})
}

// What others write reaches the pages, and an unchanged Well costs one
// question a step, however many pages are open.
func TestWellSync_ShowsOthersChanges(t *testing.T) {
	boards(t, []Task{card("a"), card("b")}, func(t *testing.T, s *Server, w *memWell, l *told) {
		for range 10 {
			s.sseMu.Lock()
			s.sseClients[make(chan []byte, 10)] = true
			s.sseMu.Unlock()
		}
		w.reads, w.digests = 0, 0
		for range 30 {
			s.sync.step(s.ctx)
		}
		if w.reads != 0 || w.digests != 30 || l.take() != "" {
			t.Fatalf("30 steps over an unchanged Well with ten pages: %d digests, %d whole reads; want 30 and 0", w.digests, w.reads)
		}

		a := w.row("a")
		a.Status = "in-progress"
		w.write(a)
		s.sync.step(s.ctx)
		if got := l.take(); got != "task.updated" || s.boardCopy().get("a").Status != "in-progress" {
			t.Errorf("a change: told %q, copy %+v", got, s.boardCopy().get("a"))
		}
		w.write(card("c"))
		s.sync.step(s.ctx)
		if got := l.take(); got != "task.created" {
			t.Errorf("a new card: told %q", got)
		}
		w.mu.Lock()
		delete(w.rows, "b") // a hard delete: no updated_at says so
		w.version++
		w.mu.Unlock()
		s.sync.step(s.ctx)
		if got := l.take(); got != "task.deleted" || s.boardCopy().get("b") != nil {
			t.Errorf("a removed card: told %q", got)
		}
		for i := range maxCardEvents + 1 {
			w.write(card(fmt.Sprintf("seed-%d", i)))
		}
		s.sync.step(s.ctx)
		if got := l.take(); got != eventBoardReload {
			t.Errorf("a seed: told %q, want one %s", got, eventBoardReload)
		}

		// GET answers from the copy.
		w.reads = 0
		if code, m := call(s, "GET", "/api/v1/tasks", ""); code != 200 || m["count"] != float64(2+maxCardEvents+1) {
			t.Errorf("GET: %d %v", code, m["count"])
		}
		if code, m := call(s, "GET", "/api/v1/tasks/completed", ""); code != 200 || m["count"] != float64(0) {
			t.Errorf("GET completed: %d %v", code, m)
		}
		if w.reads != 0 {
			t.Errorf("%d reads of the Well for two GETs", w.reads)
		}
	})
}

// A read of the Well that began before a save of this process must not put
// the old card back on the board.
func TestWellSync_AnOldReadDoesNotUndoASave(t *testing.T) {
	boards(t, []Task{card("a")}, func(t *testing.T, s *Server, w *memWell, l *told) {
		b := card("b") // makes the next step read
		w.write(b)
		var once sync.Once
		w.onRead = func() {
			once.Do(func() {
				if code, _ := call(s, "PUT", "/api/v1/tasks/a", `{"title":"saved","updated_at":"`+at(w.row("a"))+`"}`); code != 200 {
					t.Errorf("save: %d", code)
				}
			})
		}
		s.sync.step(s.ctx)
		if got := s.boardCopy().get("a").Title; got != "saved" {
			t.Fatalf("the board shows %q after the save", got)
		}
		s.sync.step(s.ctx)
		if s.boardCopy().get("a").Title != "saved" || s.boardCopy().get("b") == nil {
			t.Error("the next step did not bring the rest")
		}
		if got := l.take(); got != "task.updated task.created" {
			t.Errorf("told %q", got)
		}
	})
}

// Nor may it put back a card this process deleted meanwhile.
func TestWellSync_AnOldReadDoesNotUndoADelete(t *testing.T) {
	boards(t, []Task{card("a")}, func(t *testing.T, s *Server, w *memWell, _ *told) {
		w.write(card("b")) // makes the next step read
		var once sync.Once
		w.onRead = func() {
			once.Do(func() {
				if code, _ := call(s, "DELETE", "/api/v1/tasks/a?"+seenQuery(w.row("a").UpdatedAt), ""); code != 200 {
					t.Errorf("delete: %d", code)
				}
			})
		}
		s.sync.step(s.ctx)
		if s.boardCopy().get("a") != nil {
			t.Error("the deleted card is back on the board")
		}
	})
}

// A save's own answer may arrive after another writer's change was read: the
// copy goes back for a moment, and the next step must read again though the
// Well did not change since the last.
func TestWellSync_ReadsAgainAfterASave(t *testing.T) {
	boards(t, []Task{card("a")}, func(t *testing.T, s *Server, w *memWell, _ *told) {
		old := w.row("a")
		theirs := old
		theirs.Status = "done"
		w.write(theirs)
		s.sync.step(s.ctx)
		s.boardCopy().put(&old)
		s.sync.step(s.ctx)
		if got := s.boardCopy().get("a").Status; got != "done" {
			t.Errorf("the board stays at %q, the Well says done", got)
		}
	})
}

// The Well goes away: the cards stay readable, the board says it is
// read-only and refuses writes, and takes them again when the Well is back.
func TestWellDown_ReadableAndReadOnly(t *testing.T) {
	boards(t, []Task{card("a")}, func(t *testing.T, s *Server, w *memWell, l *told) {
		shown := w.row("a")
		edit := `{"title":"x","updated_at":"` + at(shown) + `"}`
		w.setDown(errors.New("connection refused"))

		// Before the loop has noticed, a write says so itself.
		if code, m := call(s, "PUT", "/api/v1/tasks/a", edit); code != 503 || m["read_only"] != true {
			t.Errorf("write to a Well that is gone: %d %v, want 503 read-only", code, m)
		}
		if code, m := call(s, "POST", "/api/v1/tasks", `{"id":"n","title":"n","status":"todo"}`); code != 503 || m["read_only"] != true {
			t.Errorf("create: %d %v, want 503 read-only", code, m)
		}
		s.sync.step(s.ctx)
		s.sync.step(s.ctx)
		if got := l.take(); got != eventBoardState {
			t.Errorf("told %q, want one %s", got, eventBoardState)
		}
		code, m := call(s, "GET", "/api/v1/tasks", "")
		board, _ := m["board"].(map[string]any)
		if code != 200 || m["count"] != float64(1) || board["read_only"] != true || board["as_of"] == nil || !strings.HasPrefix(fmt.Sprint(board["reason"]), "read-only") {
			t.Errorf("GET: %d %v", code, m)
		}
		if code, _ := call(s, "GET", "/api/v1/tasks/a", ""); code != 200 {
			t.Errorf("GET of a card: %d, want 200", code)
		}
		for _, c := range [][3]string{{"PUT", "/api/v1/tasks/a", edit}, {"DELETE", "/api/v1/tasks/a?" + seenQuery(shown.UpdatedAt), ""}, {"POST", "/api/v1/tasks", `{"id":"n","title":"n","status":"todo"}`}} {
			if code, m := call(s, c[0], c[1], c[2]); code != 503 || m["read_only"] != true {
				t.Errorf("%s %s: %d %v, want 503 read-only", c[0], c[1], code, m)
			}
		}

		// Read-only is until a step has seen the Well again, not until the
		// Well happens to take a write: the banner says so.
		w.setDown(nil)
		if code, _ := call(s, "PUT", "/api/v1/tasks/a", edit); code != 503 || w.row("a").Title != shown.Title {
			t.Errorf("a write while the board says read-only: %d, card %+v", code, w.row("a"))
		}
		s.sync.step(s.ctx)
		if got := l.take(); got != eventBoardState {
			t.Errorf("told %q when the Well is back", got)
		}
		if code, _ := call(s, "PUT", "/api/v1/tasks/a", edit); code != 200 {
			t.Errorf("write to a Well that is back: %d", code)
		}
	})
}

// An empty board with the Well away is an empty read-only board.
func TestWellDown_AnEmptyBoardIsNoError(t *testing.T) {
	boards(t, nil, func(t *testing.T, s *Server, w *memWell, _ *told) {
		w.setDown(errors.New("connection refused"))
		s.sync.step(s.ctx)
		code, m := call(s, "GET", "/api/v1/tasks", "")
		board, _ := m["board"].(map[string]any)
		if tasks, ok := m["tasks"].([]any); code != 200 || !ok || len(tasks) != 0 || board["read_only"] != true {
			t.Errorf("GET: %d %v, want 200, no cards and read-only", code, m)
		}
	})
}

// A first load that fails is not for good: the board can be written once a
// step has read the cards.
func TestFailedFirstLoad_RecoversWithoutARestart(t *testing.T) {
	w := newMemWell(card("a"))
	w.setDown(errors.New("connection reset"))
	tm, err := NewTaskManager(mock.NewMockClient(mock.WithAutoApprove()), func(string, interface{}) {}, w)
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tm.Close() }()
	s := NewServerWithTaskManager(Config{}, tm, w)
	defer s.cancel()
	if s.writable() {
		t.Error("writable before a card was read")
	}
	w.setDown(nil)
	s.sync = s.newWellSync(time.Hour)
	s.sync.step(s.ctx)
	if !s.writable() || tm.get("a") == nil {
		t.Error("still read-only after a good read")
	}
}

// This process hears its own saves back from Wotan, late. An old copy must
// change nothing: not the card another wrote since, not a deleted one.
func TestInboundOldCopy_ChangesNothing(t *testing.T) {
	msg := func(topic string, c Task) *wotanClient.Message {
		b, _ := json.Marshal(c)
		return &wotanClient.Message{Topic: topic, Payload: string(b)}
	}
	c := card("c")
	c.GUID = "made-by-the-well"
	w := newMemWell(card("a"), card("b"), c)
	var told []string
	tm, err := NewTaskManager(mock.NewMockClient(mock.WithAutoApprove()), func(kind string, _ interface{}) { told = append(told, kind) }, w)
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.loadFromStore(); err != nil {
		t.Fatal(err)
	}
	echo := map[string]Task{"a": w.row("a"), "b": w.row("b"), "c": w.row("c")}

	// The echo of the card as it is writes nothing.
	version := w.version
	if err := tm.handleMessage(msg(TopicTasksUpdated, echo["a"])); err != nil || w.version != version || len(told) != 0 {
		t.Errorf("echo of the card as it is: %v, wrote %d times", err, w.version-version)
	}

	theirs := echo["a"]
	theirs.Status = "done"
	theirs = w.write(theirs)
	gone := echo["b"]
	when := time.Now()
	gone.DeletedAt = &when
	gone = w.write(gone)
	w.mu.Lock()
	delete(w.rows, "c")
	w.mu.Unlock()
	for _, topic := range []string{TopicTasksCreated, TopicTasksUpdated, TopicTasksDeleted} {
		for id, old := range echo {
			if err := tm.handleMessage(msg(topic, old)); err != nil {
				t.Errorf("%s of an old %s: %v", topic, id, err)
			}
		}
	}
	if w.row("a") != theirs || w.row("b") != gone || w.row("c").ID != "" {
		t.Errorf("an old copy wrote: a %+v, b %+v, c %+v", w.row("a"), w.row("b"), w.row("c"))
	}

	// A card the Well never had has no GUID: it is new.
	if err := tm.handleMessage(msg(TopicTasksCreated, card("new"))); err != nil || w.row("new").GUID == "" || tm.get("new") == nil {
		t.Errorf("a new card by bus: %v, row %+v", err, w.row("new"))
	}

	// A change made on the card as it is is applied, by its fields.
	if err := tm.handleMessage(&wotanClient.Message{Topic: TopicTasksUpdated,
		Payload: `{"id":"a","title":"by bus","status":"done","updated_at":"` + at(theirs) + `"}`}); err != nil {
		t.Fatal(err)
	}
	if now := w.row("a"); now.Title != "by bus" || now.Description != "text a" || now.Owner != "stevie" {
		t.Errorf("after a bus change: %+v", now)
	}
}

func TestWellPollInterval(t *testing.T) {
	for v, want := range map[string]time.Duration{"": defaultWellPoll, "500ms": 500 * time.Millisecond, "0s": 0, "-1s": 0, "soon": 0} {
		t.Setenv(envWellPoll, v)
		got, err := wellPollInterval()
		if got != want || (err != nil) != (want == 0) {
			t.Errorf("%q: %v %v, want %v", v, got, err, want)
		}
	}
}

// A change in the store reaches an open stream on the server main serves, over
// both protocols it speaks, and a stream that was quiet for longer than the
// server's WriteTimeout is still there. That timeout cut every page's stream
// at 30 s; over HTTP/2, which a browser gets, an expired write deadline ends
// the stream without anybody writing.
func TestStream_ShowsOthersChangesPastWriteTimeout(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	certFile, keyFile := pqtest.WritePEM(t, t.TempDir(), cert)
	for _, proto := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(proto, func(t *testing.T) {
			t.Setenv(envWellPoll, "5ms")
			t.Setenv("AUTH_ENABLED", "")
			t.Setenv("UNHEADED_TLS_ENABLED", "true")
			t.Setenv("UNHEADED_TLS_CERT", certFile)
			t.Setenv("UNHEADED_TLS_KEY_FILE", keyFile)
			t.Setenv("UNHEADED_TLS_MTLS_ENABLED", "false") // a browser has no certificate
			w := newMemWell(card("a"))
			g := newWellGate()
			g.attach(w)
			s := newServerOnGate(Config{WriteTimeout: 300 * time.Millisecond}, g)
			defer s.cancel()
			if err := s.watchWell(); err != nil {
				t.Fatal(err)
			}
			if tlsOn, err := s.buildHTTPServer(); err != nil || !tlsOn {
				t.Fatalf("server: tls %v, %v", tlsOn, err)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go func() { _ = utls.Serve(s.httpServer, ln) }()
			defer func() { _ = s.httpServer.Close() }()

			tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pqtest.Pool(cert), MinVersion: tls.VersionTLS13},
				ForceAttemptHTTP2: proto == "HTTP/2.0"}
			defer tr.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+ln.Addr().String()+"/api/v1/stream", nil)
			resp, err := (&http.Client{Transport: tr}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.Proto != proto {
				t.Fatalf("the server answered %s", resp.Proto)
			}
			sc := bufio.NewScanner(resp.Body)
			until := func(want string) {
				t.Helper()
				for sc.Scan() {
					if strings.Contains(sc.Text(), want) {
						return
					}
				}
				t.Fatalf("the stream ended before %q: %v", want, sc.Err())
			}
			until(eventBoardState) // the state follows the first cards
			for i, quiet := range []time.Duration{0, 3 * s.config.WriteTimeout, 3 * s.config.WriteTimeout} {
				time.Sleep(quiet)
				c := w.row("a")
				c.Title = fmt.Sprintf("change %d", i)
				w.write(c)
				until(c.Title)
			}
		})
	}
}

// A page whose queue was full lost an event: it is told to read again.
func TestStream_APageThatMissedAnEventReloads(t *testing.T) {
	s := &Server{sseClients: map[chan []byte]bool{}}
	ch := make(chan []byte, 1)
	s.sseClients[ch] = true
	s.broadcastUpdate("task.updated", "1")
	if s.missedEvent(ch) {
		t.Error("nothing was missed yet")
	}
	s.broadcastUpdate("task.updated", "2")
	if s.missedEvent(ch) {
		t.Error("said while the queue is full: the page would read before the rest arrives")
	}
	<-ch
	if !s.missedEvent(ch) || s.missedEvent(ch) {
		t.Error("a missed event is said once, when the queue is empty")
	}
}

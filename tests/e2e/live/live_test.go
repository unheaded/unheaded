//go:build live_e2e

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package live

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/auth"
	wotanclient "unheaded/pkg/wotan-client"
)

const (
	tasks       = "/api/v1/tasks"
	cardCreated = "tasks.created"
	// busLimit bounds a card's way over a bus that works. The client sends a
	// message it could not deliver again within 15 s, so this has to be less
	// for a lost first attempt to be seen.
	busLimit = 10 * time.Second
)

func TestLive(t *testing.T) {
	s := newStack(t)
	bus := s.subscribe(t)
	var session *http.Cookie

	steps := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"every program is ready", func(t *testing.T) {
			for _, p := range s.all {
				s.waitReady(t, p, time.Second)
			}
			s.wait(t, "timeguru's streams are open", readyLimit, func() error { return s.timeguruBus(true) })
		}},
		{"a wrong password is refused and a right one is not", func(t *testing.T) {
			a := s.mustLogin(t, operator, "not-the-password-of-this-user")
			if a.status != http.StatusUnauthorized || !strings.Contains(a.body, "invalid_credentials") || len(a.cookies) != 0 {
				t.Fatalf("wrong password: status %d, %d cookies, %.200s", a.status, len(a.cookies), a.body)
			}
			session = s.login(t, operator, s.operatorPW)
			me := s.do(t, http.MethodGet, s.board, "/auth/me", nil, as(session))
			if me.status != http.StatusOK || !strings.Contains(me.body, `"`+operator+`"`) {
				t.Fatalf("/auth/me: %d %.200s", me.status, me.body)
			}
			s.wait(t, "the board has timeguru's timeline", readyLimit, func() error { return s.boardShows(session, "first light") })
		}},
		{"a call without a login is refused", func(t *testing.T) { s.refusals(t, session) }},
		{"a card reaches the database and the bus", func(t *testing.T) {
			s.createCard(t, session, "live-card-1")
			bus.wait(t, s, "live-card-1", busLimit)
		}},
		{"Wotan stops and returns", func(t *testing.T) {
			s.stop(t, s.wotan)
			s.wait(t, "timeguru says its streams are down", readyLimit, func() error { return s.timeguruBus(false) })
			s.waitReady(t, s.board, time.Second) // the board's work does not need the bus
			s.createCard(t, session, "live-card-2")
			if bus.has("live-card-2") {
				t.Fatal("a card came over a bus that is down")
			}
			s.start(t, s.wotan)
			s.waitReady(t, s.wotan, readyLimit)
			s.wait(t, "timeguru's streams are open again", recoverLimit, func() error { return s.timeguruBus(true) })
			s.createCard(t, session, "live-card-3")
			bus.wait(t, s, "live-card-3", recoverLimit)
			bus.wait(t, s, "live-card-2", recoverLimit) // held by the board while the bus was down
		}},
		{"the issuer stops and returns", func(t *testing.T) {
			s.stop(t, s.issuer)
			if a := s.mustLogin(t, operator, s.operatorPW); a.status < 500 || !strings.Contains(a.body, "issuer_unavailable") {
				t.Fatalf("login without an issuer: %d %.200s, want issuer_unavailable", a.status, a.body)
			}
			s.createCard(t, session, "live-card-4") // who is logged in works on
			s.start(t, s.issuer)
			s.waitReady(t, s.issuer, readyLimit)
			session = s.login(t, operator, s.operatorPW)
		}},
		{"timeguru stops and returns", func(t *testing.T) {
			s.stop(t, s.timeguru)
			s.waitReady(t, s.board, time.Second)
			if err := s.boardShows(session, "first light"); err != nil {
				t.Fatalf("the board lost the last timeline: %v", err)
			}
			s.writeTimeline(t, "second light")
			s.start(t, s.timeguru)
			s.waitReady(t, s.timeguru, readyLimit)
			s.wait(t, "the board has the new timeline", recoverLimit, func() error { return s.boardShows(session, "second light") })
		}},
		{"the database stops and returns", func(t *testing.T) { s.wellOutage(t, session, bus) }},
		{"the board stops and returns", func(t *testing.T) {
			s.stop(t, s.board)
			s.start(t, s.board)
			s.waitReady(t, s.board, readyLimit)
			// Sessions are in the board's memory unless a store is configured.
			if a := s.do(t, http.MethodGet, s.board, "/auth/me", nil, as(session)); a.status != http.StatusUnauthorized {
				t.Fatalf("a session of the board before: %d, want 401", a.status)
			}
			session = s.login(t, operator, s.operatorPW)
			if err := s.boardLists(session, "live-card-1", "live-card-5"); err != nil {
				t.Fatal(err)
			}
			s.createCard(t, session, "live-card-6")
			bus.wait(t, s, "live-card-6", busLimit)
		}},
		{"every program ends on SIGTERM", func(t *testing.T) {
			// Wotan first, while the others and the subscriber still hold
			// their streams: that is the hard case.
			for _, p := range []*program{s.wotan, s.issuer, s.timeguru, s.board} {
				s.stop(t, p)
			}
			if err := s.leaks(); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, step := range steps {
		if !t.Run(step.name, step.run) {
			t.FailNow() // the later steps stand on this one
		}
	}
	s.noStray(t)
}

func as(c *http.Cookie) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Set("X-Requested-With", "unheaded")
		if c != nil {
			r.AddCookie(c)
		}
	}
}

func (s *stack) do(t *testing.T, method string, p *program, path string, body any, change func(*http.Request)) answer {
	t.Helper()
	a, err := s.send(method, p, path, body, change)
	if err != nil {
		t.Fatalf("%s %s%s: %v", method, p.spec.name, path, err)
	}
	return a
}

func (s *stack) send(method string, p *program, path string, body any, change func(*http.Request)) (answer, error) {
	if body == nil {
		return s.call(method, p, path, nil, change)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return answer{}, err
	}
	return s.call(method, p, path, strings.NewReader(string(b)), change)
}

func (s *stack) mustLogin(t *testing.T, user, password string) answer {
	t.Helper()
	return s.do(t, http.MethodPost, s.board, "/auth/login", map[string]string{"username": user, "password": password}, as(nil))
}

func (s *stack) login(t *testing.T, user, password string) *http.Cookie {
	t.Helper()
	a := s.mustLogin(t, user, password)
	for _, c := range a.cookies {
		s.hide(c.Value)
	}
	if a.status != http.StatusOK || len(a.cookies) != 1 {
		t.Fatalf("login of %s: status %d, %d cookies: %.200s", user, a.status, len(a.cookies), s.scrub(a.body))
	}
	c := a.cookies[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("the session cookie is not HttpOnly, Secure and SameSite=Strict")
	}
	return c
}

func card(id string) map[string]string {
	return map[string]string{"id": id, "title": "Live test " + id, "status": "todo"}
}

// createCard creates a card by the API and finds it in the database.
func (s *stack) createCard(t *testing.T, session *http.Cookie, id string) {
	t.Helper()
	if err := s.do(t, http.MethodPost, s.board, tasks, card(id), as(session)).want(http.StatusCreated); err != nil {
		t.Fatal(err)
	}
	if n := s.rows(t, id); n != 1 {
		t.Fatalf("card %s was answered 201 and has %d rows in the database", id, n)
	}
}

func (s *stack) rows(t *testing.T, id string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM kanban_tasks WHERE id = $1 AND title = $2", id, card(id)["title"]).Scan(&n); err != nil {
		t.Fatalf("read the database: %v", err)
	}
	return n
}

func (s *stack) refusals(t *testing.T, session *http.Cookie) {
	forged := *session
	forged.Value = strings.Repeat("A", len(session.Value))
	watcher := s.login(t, viewer, s.viewerPW)
	noHeader := func(r *http.Request) { r.AddCookie(session) }
	// A proxy nobody declared to the board (ADR-168 D4).
	tunnel := func(r *http.Request) { as(nil)(r); r.Header.Set("X-Forwarded-For", "192.0.2.1") }
	message := map[string]string{"payload": "x"}
	for _, c := range []struct {
		what, method string
		p            *program
		path         string
		body         any
		change       func(*http.Request)
		status       int
	}{
		{"the board, a write with no login", http.MethodPost, s.board, tasks, card("live-refused"), as(nil), 401},
		{"the board, a write with a made-up session", http.MethodPost, s.board, tasks, card("live-refused"), as(&forged), 401},
		{"the board, a write from another site's page", http.MethodPost, s.board, tasks, card("live-refused"), noHeader, 403},
		{"the board, a write by a viewer", http.MethodPost, s.board, tasks, card("live-refused"), as(watcher), 403},
		{"the board, a read with no login", http.MethodGet, s.board, tasks, nil, as(nil), 401},
		{"the board, a read through a proxy it does not know, for a client in its networks", http.MethodGet, s.board, tasks, nil, tunnel, 401},
		{"the board, a login through a proxy it does not know", http.MethodPost, s.board, "/auth/login", map[string]string{"username": viewer, "password": s.viewerPW}, tunnel, 403},
		{"timeguru, a read with no token", http.MethodGet, s.timeguru, "/timeline", nil, nil, 401},
		{"timeguru, a write with no token", http.MethodPost, s.timeguru, "/api/v1/timeline/import", map[string]string{}, nil, 401},
		{"Wotan, a subscription with no token", http.MethodPost, s.wotan, "/topics/" + cardCreated + "/subscribe", map[string]string{"display_name": "x"}, nil, 401},
		{"Wotan, a message with no token", http.MethodPost, s.wotan, "/topics/" + cardCreated + "/publish", message, nil, 401},
	} {
		if err := s.do(t, c.method, c.p, c.path, c.body, c.change).want(c.status); err != nil {
			t.Errorf("%s: %v", c.what, err)
		}
	}
	// Without a client certificate (ADR-168 D5, D8): a front answers and refuses,
	// a service takes no connection.
	for _, path := range []string{tasks, "/metrics"} {
		a, err := s.callAs(s.bare, http.MethodGet, s.board, path, nil, nil)
		if err == nil {
			err = a.want(401)
		}
		if err != nil {
			t.Errorf("the board, %s with no certificate: %v", path, err)
		}
	}
	if a, err := s.callAs(s.bare, http.MethodGet, s.timeguru, "/health", nil, nil); err == nil {
		t.Errorf("timeguru answered a caller with no certificate: %d", a.status)
	}
	if n := s.rows(t, "live-refused"); n != 0 {
		t.Errorf("a refused card is in the database")
	}
}

func (s *stack) wellOutage(t *testing.T, session *http.Cookie, bus *subscriber) {
	if out, err := s.docker(nil, "stop", "-t", "30", s.container); err != nil {
		t.Fatalf("stop PostgreSQL: %v %s", err, s.scrub(out))
	}
	s.wait(t, "the board is not ready without its database", readyLimit, func() error {
		a, err := s.call(http.MethodGet, s.board, "/ready", nil, nil)
		if err != nil {
			return err
		}
		return a.want(http.StatusServiceUnavailable)
	})
	a := s.do(t, http.MethodPost, s.board, tasks, card("live-unsaved"), as(session))
	if a.status != http.StatusServiceUnavailable || !strings.Contains(a.body, `"read_only":true`) {
		t.Fatalf("a write without a database: %d %.200s, want 503 and read_only", a.status, a.body)
	}
	s.wait(t, "the board says it is read-only", readyLimit, func() error {
		b, err := s.readBoard(session)
		if err == nil && !b.Board.ReadOnly {
			err = fmt.Errorf("board.read_only is false")
		}
		return err
	})
	if err := s.boardLists(session, "live-card-1"); err != nil {
		t.Fatalf("the cards cannot be read without the database: %v", err)
	}
	for _, p := range []*program{s.wotan, s.issuer, s.timeguru} { // none of them needs it to serve
		s.waitReady(t, p, time.Second)
	}
	if out, err := s.docker(nil, "start", s.container); err != nil {
		t.Fatalf("start PostgreSQL: %v %s", err, s.scrub(out))
	}
	s.waitWell(t)
	s.waitReady(t, s.board, recoverLimit)
	s.wait(t, "the board takes writes again", recoverLimit, func() error {
		b, err := s.readBoard(session)
		if err == nil && b.Board.ReadOnly {
			err = fmt.Errorf("board.read_only is true")
		}
		return err
	})
	s.createCard(t, session, "live-card-5")
	bus.wait(t, s, "live-card-5", busLimit)
	if n := s.rows(t, "live-unsaved"); n != 0 {
		t.Fatal("a card the board said it did not save is in the database")
	}
}

type boardAnswer struct {
	Tasks []struct {
		ID string `json:"id"`
	} `json:"tasks"`
	Board struct {
		ReadOnly bool `json:"read_only"`
	} `json:"board"`
}

func (s *stack) readBoard(session *http.Cookie) (b boardAnswer, err error) {
	a, err := s.call(http.MethodGet, s.board, tasks, nil, as(session))
	if err == nil {
		err = a.want(http.StatusOK)
	}
	if err == nil {
		err = json.Unmarshal([]byte(a.body), &b)
	}
	return b, err
}

func (s *stack) boardLists(session *http.Cookie, ids ...string) error {
	b, err := s.readBoard(session)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !slices.ContainsFunc(b.Tasks, func(x struct {
			ID string `json:"id"`
		}) bool {
			return x.ID == id
		}) {
			return fmt.Errorf("the board does not list %s (%d cards)", id, len(b.Tasks))
		}
	}
	return nil
}

// boardShows asks the board for the timeline it had from timeguru.
func (s *stack) boardShows(session *http.Cookie, milestone string) error {
	a, err := s.call(http.MethodGet, s.board, "/api/v1/timeline", nil, as(session))
	if err != nil {
		return err
	}
	if err := a.want(http.StatusOK); err != nil {
		return err
	}
	if !strings.Contains(a.body, milestone) {
		return fmt.Errorf("the board's timeline has no %q: %.300s", milestone, a.body)
	}
	return nil
}

// timeguruBus asks timeguru whether its streams from Wotan are open.
func (s *stack) timeguruBus(open bool) error {
	a, err := s.call(http.MethodGet, s.timeguru, "/health", nil, nil)
	if err != nil {
		return err
	}
	var h struct {
		Wotan struct {
			Streams map[string]bool `json:"streams"`
		} `json:"wotan"`
	}
	if err := json.Unmarshal([]byte(a.body), &h); err != nil {
		return err
	}
	if len(h.Wotan.Streams) == 0 {
		return fmt.Errorf("timeguru names no stream: %.300s", a.body)
	}
	for topic, up := range h.Wotan.Streams {
		if up != open {
			return fmt.Errorf("timeguru says of stream %s: %t", topic, up)
		}
	}
	return nil
}

// subscriber is a second reader of the bus, with a service's own identity:
// configs/wotan.yaml lets dashboard-backend read tasks.*.
type subscriber struct {
	mu   sync.Mutex
	seen map[string]string // card -> who Wotan says sent it
}

func (s *stack) subscribe(t *testing.T) *subscriber {
	t.Helper()
	const name = "dashboard-backend"
	for k, v := range map[string]string{"UNHEADED_TLS_ENABLED": "true",
		"UNHEADED_TLS_CA_CERT":  filepath.Join(s.dir, "tls", name, "ca.pem"),
		"UNHEADED_TLS_CERT":     filepath.Join(s.dir, "tls", name, name+".pem"),
		"UNHEADED_TLS_KEY_FILE": filepath.Join(s.dir, "tls", name, name+"-key.pem")} {
		t.Setenv(k, v)
	}
	minter, err := auth.LoadServiceTokenMinter(name, filepath.Join(s.dir, "keys", name+".key"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := wotanclient.NewClientWithGRPC(s.wotan.spec.env["WOTAN_ADDR"], s.wotan.spec.env["WOTAN_GRPC_ADDR"], wotanclient.WithServiceToken(minter))
	if err != nil {
		t.Fatal(err)
	}
	sub := &subscriber{seen: map[string]string{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.SubscribeWithRetry(ctx, "tasks.*", name, sub.take) // ends with ctx
	}()
	t.Cleanup(func() {
		cancel()
		_ = c.Close()
		<-done
	})
	return sub
}

func (b *subscriber) take(m *wotanclient.Message) {
	var c struct {
		ID   string `json:"id"`
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if m.Topic != cardCreated || json.Unmarshal([]byte(m.Payload), &c) != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen[c.ID+c.Task.ID] = m.VerifiedSender
}

func (b *subscriber) has(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.seen[id]
	return ok
}

// wait wants the card's message, from the board and from nobody else.
func (b *subscriber) wait(t *testing.T, s *stack, id string, limit time.Duration) {
	t.Helper()
	s.wait(t, "the subscriber sees "+id, limit, func() error {
		b.mu.Lock()
		defer b.mu.Unlock()
		sender, ok := b.seen[id]
		if !ok {
			return fmt.Errorf("%d other cards were seen", len(b.seen))
		}
		if sender != "kanban-app" {
			return fmt.Errorf("Wotan says %q sent it", sender)
		}
		return nil
	})
}

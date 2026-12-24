// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package agentd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
)

// raft/tests/test_zhen_agentd_proxy.py.

func answers(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestAQuestionIsThePersonsCall(t *testing.T) {
	var got *http.Request
	var body map[string]any
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"answer":" gated answer\n","turns_used":1,"tokens_input":22,"tokens_output":8}`)
	}, time.Minute)
	a, err := c.Ask(t.Context(), gatetest.Operator(), NewQuestion("before\n\nwhat is wotan", "what is wotan"))
	if err != nil || a != (Answer{Text: "gated answer", Tokens: 8}) {
		t.Fatalf("%+v, %v", a, err)
	}
	if got.Method != http.MethodPost || got.URL.Path != "/api/v1/agent/ask" || got.Header.Get("Authorization") != "Bearer test-olga" || got.Header.Get("X-Api-Key") != "" {
		t.Errorf("%s %s %v", got.Method, got.URL, got.Header)
	}
	want := map[string]any{"goal": "before\n\nwhat is wotan", "question": "what is wotan", "k": 5.0, "max_tokens": 600.0,
		"max_turns": 4.0, "temperature": 0.0, "seed": 42.0, "tainted": true}
	if len(body) != len(want) {
		t.Errorf("sent %v", body)
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s: sent %v, want %v", k, body[k], v)
		}
	}
}

func TestTheSeedIsCutAndTheGoalIsNot(t *testing.T) {
	long := strings.Repeat("é", 2001)
	q := NewQuestion(long, long)
	if q.Goal != long || q.Seed != strings.Repeat("é", 2000) {
		t.Errorf("goal %d, seed %d characters", len([]rune(q.Goal)), len([]rune(q.Seed)))
	}
	if q := NewQuestion("g", long[2:]); q.Seed != long[2:] {
		t.Error("2000 characters were cut")
	}
}

// TestEveryQuestionIsTainted, one that is nothing but the person's words too:
// the daemon puts sheets before it, and what is held must not hang on whether
// llama-server said its model's name in time.
func TestEveryQuestionIsTainted(t *testing.T) {
	for _, goal := range []string{"what is wotan", "LIVE SYSTEM STATE\n\nQUESTION: what is wotan"} {
		if q := NewQuestion(goal, "what is wotan"); !q.Tainted {
			t.Errorf("%q is not tainted", goal)
		}
	}
}

// TestTheSizeIsWhatIsSent: the caller keeps the request under the daemon's
// cap by it.
func TestTheSizeIsWhatIsSent(t *testing.T) {
	sent := 0
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = len(b)
		_, _ = io.WriteString(w, `{}`)
	}, time.Minute)
	q := NewQuestion("a <b> & \"c\"\n\x01é", "x")
	if _, err := c.Ask(t.Context(), gatetest.Operator(), q); err != nil {
		t.Fatal(err)
	}
	if q.Size() != sent {
		t.Errorf("size %d, sent %d", q.Size(), sent)
	}
	if plain := NewQuestion("a <b>", "x").Size() - NewQuestion("a (b)", "x").Size(); plain != 0 {
		t.Errorf("a tag costs %d bytes more than it is", plain)
	}
}

func TestWhatTheDaemonCallsAnAnswer(t *testing.T) {
	for body, want := range map[string]Answer{
		`{"answer":"a","tokens_input":22,"tokens_output":8}`: {"a", 8},
		`{"answer":"a"}`:                                {"a", 0},
		`{"answer":"a","tokens_output":null}`:           {"a", 0},
		`{"answer":"a","tokens_output":"many"}`:         {"a", 0},
		`{"answer":"a","tokens_output":-3}`:             {"a", 0},
		`{"answer":"a","tokens_output":true}`:           {"a", 0},
		`{"answer":"a","tokens_output":1.5}`:            {"a", 0},
		`{"answer":"a","tokens_output":99999999999999}`: {"a", 0}, // past the column that keeps it
		`{"answer":"","tokens_output":3}`:               {"(empty answer from zhen-agentd)", 3},
		`{"answer":" \n"}`:                              {"(empty answer from zhen-agentd)", 0},
		`{"answer":null}`:                               {"(empty answer from zhen-agentd)", 0},
		`{"answer":7}`:                                  {"(empty answer from zhen-agentd)", 0},
		`{}`:                                            {"(empty answer from zhen-agentd)", 0},
	} {
		got, err := client(t, answers(http.StatusOK, body), time.Minute).Ask(t.Context(), gatetest.Operator(), NewQuestion("q", "q"))
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v", body, got, err)
		}
	}
}

// TestNoGateNoAnswer: every way the daemon does not gate a question is one
// error, and what the page says of it names no address.
func TestNoGateNoAnswer(t *testing.T) {
	const down = "zhen-agentd not reachable; the gate is required"
	const refused = "): check the login's role and the daemon's ZHEN_UI_FRONTS"
	ask := func(c *Client) error {
		_, err := c.Ask(t.Context(), gatetest.Operator(), NewQuestion("q", "q"))
		return err
	}
	for status, want := range map[int]string{
		401: "zhen-agentd refused the web UI (HTTP 401" + refused, 403: "zhen-agentd refused the web UI (HTTP 403" + refused,
		429: down + " (HTTP 429)", 500: down + " (HTTP 500)", 502: down + " (HTTP 502)", 503: down + " (HTTP 503)",
	} {
		// The body is not looked at: a proxy's page and the daemon's own words
		// are the same outage.
		for _, body := range []string{`{"error":"canary","answer":"not one"}`, "<html>canary"} {
			if err := ask(client(t, answers(status, body), time.Minute)); !errors.Is(err, ErrGate) || err.Error() != want {
				t.Errorf("HTTP %d: %v", status, err)
			}
		}
	}
	hold := make(chan struct{})
	slow := client(t, func(http.ResponseWriter, *http.Request) { <-hold }, 100*time.Millisecond)
	t.Cleanup(func() { close(hold) })
	for name, c := range map[string]*Client{"nobody listens": clientAt(t, "http://127.0.0.1:1", time.Minute, io.Discard), "too slow": slow} {
		if err := ask(c); !errors.Is(err, ErrGate) || err.Error() != down {
			t.Errorf("%s: %v", name, err)
		}
	}
	// It answered, but no question of ours: that is its own fault to find.
	for _, c := range []*Client{client(t, answers(400, `{"error":"x"}`), time.Minute), client(t, answers(200, `[]`), time.Minute), client(t, answers(302, `{}`), time.Minute)} {
		if err := ask(c); errors.Is(err, ErrGate) || !errors.Is(err, ErrBadReply) {
			t.Errorf("no answer: %v", err)
		}
	}
}

func TestOneLineAnOutage(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answers(status, `{"answer":"a"}`)(w, r) }))
	defer srv.Close()
	var log bytes.Buffer
	c := clientAt(t, srv.URL, time.Minute, &log)
	for _, step := range []struct{ status, lines int }{
		{200, 0}, {502, 1}, {502, 1}, {403, 2}, {200, 3}, {200, 3}, {503, 4}, {200, 5},
	} {
		status = step.status
		_, _ = c.Ask(t.Context(), gatetest.Operator(), NewQuestion("canary-goal", "canary-question"))
		if got := strings.Count(log.String(), "\n"); got != step.lines {
			t.Fatalf("after %d: %d lines, want %d\n%s", step.status, got, step.lines, &log)
		}
	}
	if got := c.Unavailable(); got != 4 { // one a question, not one an outage
		t.Errorf("%d questions had no gate, want 4", got)
	}
	if strings.Contains(log.String(), "canary") || !strings.Contains(log.String(), "the gate is required (HTTP 502)") {
		t.Errorf("log %s", &log)
	}
}

// TestOnePersonRefusedIsNoOutage: the log names them, and not that the gate is
// down and up again.
func TestOnePersonRefusedIsNoOutage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer test-eve" {
			w.WriteHeader(http.StatusForbidden)
		}
		_, _ = io.WriteString(w, `{"answer":"a"}`)
	}))
	defer srv.Close()
	var log bytes.Buffer
	c := clientAt(t, srv.URL, time.Minute, &log)
	for range 3 {
		if _, err := c.Ask(t.Context(), named("eve"), NewQuestion("q", "q")); !errors.Is(err, ErrGate) {
			t.Errorf("%v", err)
		}
		if _, err := c.Ask(t.Context(), named("olga"), NewQuestion("q", "q")); err != nil {
			t.Errorf("%v", err)
		}
	}
	if got := log.String(); strings.Count(got, "\n") != 3 || strings.Count(got, `"subject":"eve"`) != 3 || strings.Contains(got, "gates questions again") {
		t.Errorf("log %s", got)
	}
}

// TestAClosedTabEndsItsQuestion, and is no outage. What it does not end is a
// confirmed call (TestAConfirmedCallIsNotEndedByAClosedTab).
func TestAClosedTabEndsItsQuestion(t *testing.T) {
	entered, ended := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
			close(ended)
		case <-time.After(20 * time.Second):
		}
	}))
	defer srv.Close()
	var log bytes.Buffer
	c := clientAt(t, srv.URL, time.Minute, &log)
	ctx, leave := context.WithCancel(t.Context())
	go func() { <-entered; leave() }()
	if _, err := c.Ask(ctx, gatetest.Operator(), NewQuestion("q", "q")); !errors.Is(err, context.Canceled) || errors.Is(err, ErrGate) {
		t.Errorf("a closed tab: %v", err)
	}
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Error("the model still works for a closed tab")
	}
	if log.Len() != 0 {
		t.Errorf("logged as an outage: %s", &log)
	}
}

// TestAQuestionDoesNotCrossANetworkInTheClear: the person of internal/front,
// with a daemon that is not on this host.
func TestAQuestionDoesNotCrossANetworkInTheClear(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set(front.HeaderUser, "stevie")
	r.Header.Set(front.HeaderAct, "act.stevie")
	who, ok := front.Person(r.WithContext(listen.NewContext(r.Context(), listen.Request{Front: true})))
	if !ok {
		t.Fatal("nobody")
	}
	sent := false
	c, err := New(Config{BaseURL: "http://agentd.test:20111", MaxCalls: 1, MaxCallsPerPerson: 1, Limits: Limits{Ask: time.Second},
		Transport: transportFunc(func(*http.Request) (*http.Response, error) { sent = true; return nil, errors.New("no network") })})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Ask(t.Context(), who, NewQuestion("q", "q")); !errors.Is(err, ErrGate) || sent {
		t.Errorf("sent %v, %v", sent, err)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

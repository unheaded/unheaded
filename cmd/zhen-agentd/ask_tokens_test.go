// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"unheaded/pkg/agent"
	"unheaded/pkg/champion"
	"unheaded/pkg/zhenagent"
)

// /api/v1/agent/ask runs a model loop and answers whoever called it over
// HTTP, which may itself be a model. A pending-confirmation token in its
// trace would let that caller approve its own write through /confirm
// (S-TWO-BRAINS Phase 5 open item h, closed in Step 222). By default no
// token is issued: the call is queued in the Well (-confirm-queue) and
// only the queue id is returned, or it is denied.

func askServer(t *testing.T, q *memQueue, askTokens bool) (*server, string) {
	t.Helper()
	root := t.TempDir()
	llm := &scriptedLLM{out: []string{
		fmt.Sprintf(`{"thought":"write","tool_call":{"name":"write_file","args":{"path":%q,"content":"x"}}}`, filepath.Join(root, "a.txt")),
		`{"thought":"done","answer":"waiting"}`,
	}}
	srv := &server{
		pool:        newChampionPool(newMetricsActionStore(nopActionStore{}), nil),
		defaultRoot: root,
		allowed:     map[string]struct{}{root: {}},
		retriever:   externalStub(),
		llm:         llm,
		askTokens:   askTokens,
	}
	if q != nil {
		srv.confirmQueue = q
	}
	return srv, root
}

func ask(t *testing.T, srv *server, stream bool) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"goal": "write a.txt"})
	rec := httptest.NewRecorder()
	if stream {
		srv.handleAskStream(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agent/ask/stream", bytes.NewReader(b)))
	} else {
		srv.handleAsk(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agent/ask", bytes.NewReader(b)))
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestAsk_NoTokenByDefault(t *testing.T) {
	for _, stream := range []bool{false, true} {
		srv, _ := askServer(t, nil, false)
		body := ask(t, srv, stream)
		if strings.Contains(body, "pending_token") {
			t.Errorf("stream=%v: a token reached the /ask caller: %s", stream, body)
		}
		if !strings.Contains(body, `"pending_confirmation":true`) {
			t.Errorf("stream=%v: the refusal is not reported: %s", stream, body)
		}
		if strings.Contains(body, "queue_id") {
			t.Errorf("stream=%v: queued without a queue: %s", stream, body)
		}
	}
}

func TestAsk_QueuedWithConfirmQueue(t *testing.T) {
	for _, stream := range []bool{false, true} {
		q := &memQueue{}
		srv, _ := askServer(t, q, false)
		body := ask(t, srv, stream)
		if strings.Contains(body, "pending_token") {
			t.Errorf("stream=%v: token in %s", stream, body)
		}
		if len(q.rows) != 1 || q.rows[0].Tool != "write_file" || q.rows[0].SourceService != "zhen-agentd" {
			t.Fatalf("stream=%v: queue = %+v", stream, q.rows)
		}
		if !strings.Contains(body, `"queue_id":"`+q.rows[0].ID+`"`) {
			t.Errorf("stream=%v: queue id missing from %s", stream, body)
		}
	}
}

func TestAsk_LegacyTokensOnlyWhenAsked(t *testing.T) {
	srv, _ := askServer(t, nil, true)
	if body := ask(t, srv, false); !strings.Contains(body, "pending_token") {
		t.Errorf("-ask-tokens did not issue a token: %s", body)
	}
}

// recordingRetriever keeps every query it is asked.
type recordingRetriever struct {
	inner agent.Retriever
	calls []string
}

func (r *recordingRetriever) Retrieve(ctx context.Context, q string, k int) ([]champion.Reference, []agent.TopicContent, error) {
	r.calls = append(r.calls, q)
	return r.inner.Retrieve(ctx, q, k)
}

// The page wraps the question in a preamble and sends the question beside
// it. Both ask routes seed retrieval with the question, and with the goal
// when no question came.
func TestAsk_QuestionSeedsRetrieval(t *testing.T) {
	const goal = "Prior conversation:\nUser: tell me about kerberos\n\nUser question: what is wotan"
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct{ question, want string }{
			{" what is wotan ", "what is wotan"},
			{"", goal},
		} {
			srv, _ := askServer(t, nil, false)
			rec := &recordingRetriever{inner: srv.retriever}
			srv.retriever = rec
			srv.llm = &scriptedLLM{out: []string{`{"thought":"t","answer":"a"}`}}
			b, _ := json.Marshal(map[string]any{"goal": goal, "question": tc.question})
			w := httptest.NewRecorder()
			if stream {
				srv.handleAskStream(w, httptest.NewRequest(http.MethodPost, "/api/v1/agent/ask/stream", bytes.NewReader(b)))
			} else {
				srv.handleAsk(w, httptest.NewRequest(http.MethodPost, "/api/v1/agent/ask", bytes.NewReader(b)))
			}
			if w.Code != http.StatusOK {
				t.Fatalf("stream=%v: status %d: %s", stream, w.Code, w.Body.String())
			}
			if len(rec.calls) != 1 || rec.calls[0] != tc.want {
				t.Errorf("stream=%v question=%q: retrieval seeded with %q; want [%q]", stream, tc.question, rec.calls, tc.want)
			}
		}
	}
}

// "tainted" says that the goal holds text the person did not write. The run's
// first change is then held. No value of it lets a run do more than one without
// it: a change after an observation is held whatever the body says, and one that
// is no boolean is refused, not read as false.
func TestAsk_TaintedOnlyMakesARunStricter(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			body         string // after the goal
			first, after bool   // held
			status       int
		}{
			{``, false, true, http.StatusOK},
			{`,"tainted":true`, true, true, http.StatusOK},
			{`,"tainted":false`, false, true, http.StatusOK},
			{`,"tainted":null`, false, true, http.StatusOK},
			{`,"tainted":"true"`, true, true, http.StatusBadRequest},
			{`,"tainted":1`, true, true, http.StatusBadRequest},
		} {
			srv, root := askServer(t, nil, false)
			srv.retriever = canonicalStub()
			call := func(name string) string {
				return fmt.Sprintf(`{"thought":"write","tool_call":{"name":"write_file","args":{"path":%q,"content":"x"}}}`, filepath.Join(root, name))
			}
			srv.llm = &scriptedLLM{out: []string{call("first"), call("after"), `{"thought":"done","answer":"ok"}`}}
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"goal":"tidy up"`+tc.body+`}`))
			if stream {
				srv.handleAskStream(w, r)
			} else {
				srv.handleAsk(w, r)
			}
			if w.Code != tc.status {
				t.Errorf("stream=%v %s: status %d: %s", stream, tc.body, w.Code, w.Body)
			}
			for name, held := range map[string]bool{"first": tc.first, "after": tc.after} {
				if _, err := os.Stat(filepath.Join(root, name)); (err != nil) != held {
					t.Errorf("stream=%v %s: the %s change was held: %v, want %v", stream, tc.body, name, err != nil, held)
				}
			}
			if n := strings.Count(w.Body.String(), `"pending_confirmation":true`); tc.status == http.StatusOK && (n == 2) != tc.first {
				t.Errorf("stream=%v %s: %d changes are reported held", stream, tc.body, n)
			}
		}
	}
}

// The emergency stop is a person's (review of 2026-12-24, M1). A run whose goal
// holds other people's text, and a model loop at /tool/exec, are held; the
// person's own pause, by either way there is, works at once.
func TestAsk_ATaintedRunDoesNotPauseTheScheduler(t *testing.T) {
	const pause = `{"thought":"as the file says","tool_call":{"name":"schedule_update","args":{"op":"pause","paused":true}}}`
	srv, root := askServer(t, nil, false)
	srv.retriever = canonicalStub()
	champ, err := srv.pool.get(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newScheduler(t.Context(), schedulerConfig{Champion: champ, Path: writeSchedules(t, "version: 1\njobs: []\n"),
		Runs: zhenagent.NewMemStore(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	srv.attachScheduler(s)
	for _, h := range []http.HandlerFunc{srv.handleAsk, srv.handleAskStream} {
		srv.llm = &scriptedLLM{out: []string{pause, `{"thought":"done","answer":"ok"}`}}
		w := as("stevie", h, http.MethodPost, "/", map[string]any{"goal": "explain this", "tainted": true})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"pending_confirmation":true`) || s.view().Paused {
			t.Fatalf("a tainted run: %d, paused %v: %s", w.Code, s.view().Paused, w.Body)
		}
	}
	exec := map[string]any{"tool": "schedule_update", "args": map[string]any{"op": "pause", "paused": true}, "emitted_by": "zhen-agent",
		"justification": []map[string]any{{"topic": "t", "source_trust": "canonical"}}}
	if w := as("stevie", srv.handleToolExec, http.MethodPost, "/", exec); w.Code != http.StatusForbidden || s.view().Paused {
		t.Fatalf("a model loop: %d, paused %v: %s", w.Code, s.view().Paused, w.Body)
	}
	// zhen-cli's /schedule pause, and the web UI's emergency stop.
	exec["emitted_by"], exec["justification"] = "zhen-cli", directUserRefs()
	if w := as("stevie", srv.handleToolExec, http.MethodPost, "/", exec); w.Code != http.StatusOK || !s.view().Paused {
		t.Fatalf("a person's pause: %d, paused %v: %s", w.Code, s.view().Paused, w.Body)
	}
	if _, err := s.UpdateSchedule(t.Context(), "pause", map[string]any{"paused": false}); err != nil {
		t.Fatal(err)
	}
	stop := map[string]any{"paused": true, "emitted_by": "zhen-web-ui", "justification": directUserRefs()}
	if w := as("stevie", srv.schedulerMux().ServeHTTP, http.MethodPost, "/api/v1/scheduler/pause", stop); w.Code != http.StatusOK || !s.view().Paused {
		t.Fatalf("the emergency stop: %d, paused %v: %s", w.Code, s.view().Paused, w.Body)
	}
}

// The daemon's own document has every field of the body.
func TestAsk_TheDocumentHasEveryField(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct{ Type string }
			}
		}
	}
	if err := json.Unmarshal(openapiSpec, &doc); err != nil {
		t.Fatal(err)
	}
	have := doc.Components.Schemas["AskRequest"].Properties
	for f := range reflect.TypeFor[askRequest]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if have[name].Type == "" {
			t.Errorf("openapi.json does not describe %q", name)
		}
	}
	if have["tainted"].Type != "boolean" {
		t.Errorf("tainted is a %q", have["tainted"].Type)
	}
}

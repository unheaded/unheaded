// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/cmd/zhen-app/internal/well"
)

// fakeDaemon is zhen-agentd: it answers a question with what it is told to,
// and keeps every call.
type fakeDaemon struct {
	mu     sync.Mutex
	calls  []daemonCall
	status int
	reply  string            // to a question
	other  map[string]string // to a path
}

type daemonCall struct {
	path, bearer string
	size         int
	body         map[string]any
	raw          string
}

func (d *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/health" {
		return
	}
	b, _ := io.ReadAll(r.Body)
	call := daemonCall{path: r.Method + " " + r.URL.Path, bearer: r.Header.Get("Authorization"), size: len(b), raw: string(b)}
	_ = json.Unmarshal(b, &call.body)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, call)
	w.WriteHeader(d.status)
	if reply, ok := d.other[r.URL.Path]; ok {
		_, _ = io.WriteString(w, reply)
		return
	}
	_, _ = io.WriteString(w, d.reply)
}

func (d *fakeDaemon) paths() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, c := range d.calls {
		out = append(out, c.path)
	}
	return out
}

func (d *fakeDaemon) last(t *testing.T) daemonCall {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) == 0 {
		t.Fatal("the daemon was not called")
	}
	return d.calls[len(d.calls)-1]
}

func (c daemonCall) goal() string { s, _ := c.body["goal"].(string); return s }

// fakeLlama is llama-server. Only a GET may reach it.
type fakeLlama struct {
	mu    sync.Mutex
	model string
	asked []string
}

func (l *fakeLlama) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked = append(l.asked, r.Method+" "+r.URL.Path)
	if l.model == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": l.model}}})
}

// fakeWell is internal/well with nothing behind it.
type fakeWell struct {
	mu                   sync.Mutex // questions come at once
	connected            bool
	note                 *well.Memory
	noted                []string
	saved                []well.Turn
	board, actions, runs string
	commands             map[string]string
}

func (f *fakeWell) Connected() bool { return f.connected }
func (f *fakeWell) Command(_ context.Context, q string) (string, bool) {
	a, ok := f.commands[q]
	return a, ok
}
func (f *fakeWell) SideNote(_ context.Context, q string) *well.Memory {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noted = append(f.noted, q)
	return f.note
}
func (f *fakeWell) Save(_ context.Context, turns ...well.Turn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, turns...)
}
func (f *fakeWell) BoardContext(context.Context) string   { return f.board }
func (f *fakeWell) ActionsContext(context.Context) string { return f.actions }
func (f *fakeWell) RunsContext(context.Context) string    { return f.runs }

func clientAt(t *testing.T, base string, log zerolog.Logger) *agentd.Client {
	t.Helper()
	c, err := agentd.New(agentd.Config{BaseURL: base, Transport: &http.Transport{}, MaxCalls: 4, MaxCallsPerPerson: 2, Log: log,
		Limits: agentd.Limits{Ask: time.Minute, Scheduler: time.Minute, Runbook: time.Minute, ModelSwitch: time.Minute, Kanban: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func clientOf(t *testing.T, base string) *agentd.Client { return clientAt(t, base, zerolog.Nop()) }

// bench is the chat on four fakes, behind the gate.
type bench struct {
	t      *testing.T
	vor    *fakeVor
	daemon *fakeDaemon
	llama  *fakeLlama
	well   *fakeWell
	log    *bytes.Buffer
	cfg    Config
	h      http.Handler
	who    gate.Person
}

func newBench(t *testing.T, change ...func(*Config)) *bench {
	t.Helper()
	b := &bench{t: t, vor: &fakeVor{}, llama: &fakeLlama{model: "Qwen2.5-Coder-7B.gguf"}, well: &fakeWell{connected: true}, log: &bytes.Buffer{}, who: gatetest.Operator(),
		daemon: &fakeDaemon{status: http.StatusOK, reply: `{"answer":"gated answer","tokens_output":8}`, other: map[string]string{}}}
	daemon, llama := httptest.NewServer(b.daemon), httptest.NewServer(b.llama)
	t.Cleanup(daemon.Close)
	t.Cleanup(llama.Close)
	log := zerolog.New(b.log)
	runs := filepath.Join(t.TempDir(), "runbooks")
	for _, f := range []string{"observe/health-sweep.yaml", "observe/disk.yaml", "wotan/reload.yaml"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(runs, f)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runs, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.cfg = Config{
		Retriever: b.vor.retriever(t, time.Minute, b.log), Daemon: clientAt(t, daemon.URL, log), Well: b.well,
		Probes:       outbound.Probes{Client: &http.Client{Transport: &http.Transport{}, CheckRedirect: outbound.NoRedirect}, Timeout: 2 * time.Second},
		InferenceURL: llama.URL, Health: []Target{{"zhen-agentd (gate)", daemon.URL + "/health"}, {"kanban", "http://127.0.0.1:1/health"}},
		RunbooksDir: runs, Model: "qwen2.5", ServedBy: "a big box", TrustLevel: 2,
		MaxBodyBytes: 1 << 20, MaxQuestionBytes: 8 << 10, MaxFileBytes: 24 << 10, MaxTurnBytes: 4 << 10, MaxAskBytes: 60 << 10, Log: log,
	}
	for _, f := range change {
		f(&b.cfg)
	}
	c := New(b.cfg)
	var err error
	b.h, err = gate.New(gate.Config{Identify: func(*http.Request) (gate.Person, bool) { return b.who, b.who != nil }, Handlers: map[string]http.Handler{
		"POST /api/v1/query": http.HandlerFunc(c.Query), "POST /api/v1/search": http.HandlerFunc(c.Search), "POST /api/v1/context": http.HandlerFunc(c.Context),
	}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// post sends a body as the page does.
func (b *bench) post(path, body string) (int, map[string]any) {
	b.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader(body))
	for k, v := range map[string]string{"Origin": "https://localhost", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t", "Content-Type": "application/json"} {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true})))
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		b.t.Fatalf("%s: %d %q: %v", path, w.Code, w.Body, err)
	}
	return w.Code, got
}

// ask puts a question; more are the body's other keys and their values.
func (b *bench) ask(question string, more ...string) (int, map[string]any) {
	b.t.Helper()
	body := map[string]string{"question": question}
	for pair := range slices.Chunk(more, 2) {
		body[pair[0]] = pair[1]
	}
	j, err := json.Marshal(body)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.post("/api/v1/query", string(j))
}

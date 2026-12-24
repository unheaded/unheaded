// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ops

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
)

const (
	toolPath   = "POST /api/v1/tool/exec"
	modelsPath = "GET /api/v1/models"
)

// call is one request a stub was sent.
type call struct {
	path, bearer string
	size         int
	body         map[string]any
}

func (c call) args() map[string]any { a, _ := c.body["args"].(map[string]any); return a }

type reply struct {
	status int
	body   string
}

// stub answers each path with what it is told to, and keeps every call. It is
// zhen-agentd, vor, llama-server or a health target. A path it was told
// nothing of is a 503.
type stub struct {
	mu      sync.Mutex
	calls   []call
	replies map[string]reply
	hold    map[string]chan struct{}
}

func (s *stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c := call{path: r.Method + " " + r.URL.Path, bearer: r.Header.Get("Authorization"), size: len(b)}
	_ = json.Unmarshal(b, &c.body)
	s.mu.Lock()
	s.calls = append(s.calls, c)
	answer, ok := s.replies[c.path]
	hold := s.hold[c.path]
	s.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if !ok {
		answer = reply{http.StatusServiceUnavailable, "{}"}
	}
	w.WriteHeader(answer.status)
	_, _ = io.WriteString(w, answer.body)
}

func (s *stub) says(path string, status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies[path] = reply{status, body}
}

// to is the calls to one path.
func (s *stub) to(path string) []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []call
	for _, c := range s.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func newStub(t *testing.T) (*stub, string) {
	t.Helper()
	s := &stub{replies: map[string]reply{}, hold: map[string]chan struct{}{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return s, srv.URL
}

// bench is every handler of the package behind the gate, on four stubs.
type bench struct {
	t                          *testing.T
	daemon, vor, llama, target *stub
	runbooks                   string // the tree
	log                        *bytes.Buffer
	cfg                        Config
	who                        gate.Person
	h                          http.Handler
}

const modelsReply = `{"active":"qwen-7b","port":8081,"models":[{"key":"qwen-7b","present":true},{"key":"qwen-14b"}]}`

func newBench(t *testing.T, change ...func(*Config)) *bench {
	t.Helper()
	b := &bench{t: t, log: &bytes.Buffer{}, who: gatetest.Operator(), runbooks: filepath.Join(t.TempDir(), "runbooks")}
	var daemon, vor, llama, target string
	b.daemon, daemon = newStub(t)
	b.vor, vor = newStub(t)
	b.llama, llama = newStub(t)
	b.target, target = newStub(t)
	b.daemon.says(modelsPath, http.StatusOK, modelsReply)
	b.daemon.says(toolPath, http.StatusOK, `{"status":"ok","result":{"output":"done"}}`)
	b.daemon.says("GET /health", http.StatusOK, `{"status":"ok"}`)
	b.vor.says("GET /api/health", http.StatusOK, `{"sheets":2344,"categories":311,"status":"ok"}`)
	b.llama.says("GET /v1/models", http.StatusOK, `{"data":[{"id":"Qwen2.5-14B-Q4_K_M.gguf"}]}`)
	b.target.says("GET /kanban/health", http.StatusOK, `{"status":"healthy","wotan_enabled":true,"secret":"canary"}`)
	b.target.says("GET /wotan/health", http.StatusOK, `{"rooms":3,"total_members":12}`)
	b.file("observe/health-sweep.yaml", "metadata:\n  name: health-sweep\n  description: Is it <up>?\n  risk: low\n  estimated_duration: 1m\n")
	log := zerolog.New(b.log)
	b.cfg = Config{
		Daemon: daemonAt(t, daemon), Connected: func() bool { return true }, RunbooksDir: b.runbooks,
		Probes: outbound.Probes{Client: &http.Client{Transport: &http.Transport{}, CheckRedirect: outbound.NoRedirect}, Timeout: 2 * time.Second},
		VorURL: vor, InferenceURL: llama, AgentdURL: daemon,
		Targets: []Target{{"kanban", target + "/kanban/health?key=canary"}, {"wotan", target + "/wotan/health"}, {"wiki", "http://127.0.0.1:1/health"}},
		Model:   "the-setting", LocalMaxTokens: 2048, TrustLevel: 2, MaxBodyBytes: 1 << 20, Log: log,
	}
	for _, f := range change {
		f(&b.cfg)
	}
	var err error
	b.h, err = gate.New(gate.Config{
		Identify: func(*http.Request) (gate.Person, bool) { return b.who, b.who != nil }, Handlers: New(b.cfg).Handlers(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func daemonAt(t *testing.T, base string) *agentd.Client {
	t.Helper()
	c, err := agentd.New(agentd.Config{BaseURL: base, Transport: &http.Transport{}, MaxCalls: 4, MaxCallsPerPerson: 2, Log: zerolog.Nop(),
		Limits: agentd.Limits{Probe: 5 * time.Second, Runbook: 5 * time.Second, ModelSwitch: 5 * time.Second, Kanban: 5 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// file puts a runbook in the tree.
func (b *bench) file(path, text string) {
	b.t.Helper()
	path = filepath.Join(b.runbooks, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// send sends a request as the page does.
func (b *bench) send(method, path, body string) *httptest.ResponseRecorder {
	b.t.Helper()
	r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
	for k, v := range map[string]string{"Origin": "https://localhost", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t", "Content-Type": "application/json"} {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true})))
	return w
}

func (b *bench) get(path string) (int, map[string]any) {
	b.t.Helper()
	w := b.send(http.MethodGet, path, "")
	return w.Code, answer(b.t, w)
}

func (b *bench) post(path, body string) (int, map[string]any) {
	b.t.Helper()
	w := b.send(http.MethodPost, path, body)
	return w.Code, answer(b.t, w)
}

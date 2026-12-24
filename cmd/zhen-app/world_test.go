// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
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

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/well"
)

// world is everything the app calls but the Well, each a server of its own on
// a loopback port the system picked, with fixed answers.
type world struct {
	vor, daemon, llama, target *httptest.Server
	root                       string // the project root, with three runbooks

	mu sync.Mutex
	// asked is every request, and strange those the app has no reason to make.
	asked, strange []string
	// posts are what the daemon was sent, each with its path.
	posts []string
	// answer is what the model says, and refuse what the daemon answers every
	// POST with instead, when it is set.
	answer string
	refuse func(w http.ResponseWriter, body string)
}

// sheets are vor's. ext is another's text, and bare has no label at all.
var sheets = map[string]map[string]any{
	"wotan": {"name": "wotan", "category": "wiki", "title": "Wotan", "source_path": "wiki/wotan.md", "source_kind": "markdown", "source_trust": "canonical",
		"source_label": "unheaded", "content": "# Wotan\n\nThe *message* bus of the [kingdom](https://example.org/).\n\n- one\n- two\n\n```go\nfunc main() {}\n```\n"},
	"Service-Wotan": {"name": "Service-Wotan", "category": "wiki", "title": "Service", "source_path": "wiki/Service-Wotan.md", "source_kind": "markdown",
		"source_trust": "canonical", "source_label": "unheaded", "content": "The wotan service."},
	"ext": {"name": "ext", "category": "other", "title": "Ext", "source_path": "other/ext.md", "source_kind": "markdown", "source_trust": "external",
		"source_label": "elsewhere", "content": "Text with <script>alert(1)</script> and `code`.\n"},
	"bare": {"name": "bare", "category": "other", "title": "Bare", "source_path": "other/bare.md", "content": "Plain text.\n"},
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{answer: "Wotan is the bus.", root: t.TempDir()}
	serve := func(name string, h func(http.ResponseWriter, *http.Request) bool) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("Content-Type", "application/json")
			known := h(rw, r)
			w.mu.Lock()
			defer w.mu.Unlock()
			line := name + " " + r.Method + " " + r.URL.Path
			if w.asked = append(w.asked, line); !known {
				w.strange = append(w.strange, line)
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	w.vor, w.daemon, w.llama, w.target = serve("vor", w.asVor), serve("daemon", w.asDaemon), serve("llama", asLlama), serve("target", asTarget)
	for path, text := range map[string]string{
		"wotan/reload":       "metadata:\n  name: reload\n  description: Reload Wotan\n  risk: low\n  estimated_duration: 1m\nsteps:\n  - name: one\n    run: \"true\"\n",
		"security/ioc-audit": "metadata:\n  name: ioc-audit\n  description: Look for signs\n  risk: high\n",
		"observe/sweep":      "metadata:\n  name: sweep\n  description: Ask everybody\n",
	} {
		file := filepath.Join(w.root, "runbooks", path+".yaml")
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// env names the world and nothing else. The database is at a path that is not
// there: the default is localhost:5432, the live Well on a host that runs it.
func (w *world) env(more map[string]string) map[string]string {
	env := map[string]string{
		"VOR_URL": w.vor.URL, "ZHEN_AGENTD_URL": w.daemon.URL, "ZHEN_INFERENCE_URL": w.llama.URL, "ZHEN_PROJECT_ROOT": w.root,
		"ZHEN_HEALTH_TARGETS": "kanban=" + w.target.URL + "/down,wiki=" + w.target.URL + "/down,dashboard=" + w.target.URL + "/down,wotan=" + w.target.URL + "/down",
		"ZHEN_DB_HOST":        noWellDir,
	}
	for k, v := range more {
		env[k] = v
	}
	return env
}

func (w *world) seen() (asked, strange []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.asked), slices.Clone(w.strange)
}

func say(w http.ResponseWriter, status int, v any) bool {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
	return true
}

func (w *world) asVor(rw http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	name, topic := strings.CutPrefix(r.URL.Path, "/api/topics/")
	switch {
	case r.URL.Path == "/api/health":
		return say(rw, http.StatusOK, map[string]any{"status": "ok", "topics": len(sheets)})
	case r.URL.Path == "/api/topics":
		var all []map[string]any
		for _, n := range []string{"wotan", "Service-Wotan", "ext", "bare"} {
			all = append(all, map[string]any{"name": n, "category": sheets[n]["category"]})
		}
		return say(rw, http.StatusOK, all)
	case r.URL.Path == "/api/search":
		hits := []map[string]any{}
		for _, n := range []string{"wotan", "Service-Wotan"} {
			if s := sheets[n]; strings.Contains(strings.ToLower(r.URL.Query().Get("q")), "wotan") {
				hits = append(hits, map[string]any{"topic": n, "category": s["category"], "source_path": s["source_path"]})
			}
		}
		return say(rw, http.StatusOK, hits)
	case topic && sheets[name] != nil:
		return say(rw, http.StatusOK, sheets[name])
	case topic:
		return say(rw, http.StatusNotFound, map[string]string{"error": "not found"})
	}
	return false
}

func asLlama(w http.ResponseWriter, r *http.Request) bool {
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/models":
		return say(w, http.StatusOK, map[string]any{"data": []map[string]string{{"id": "M-7B.gguf"}}})
	case "GET /health":
		return say(w, http.StatusOK, map[string]string{"status": "ok"})
	}
	return false // a completion, say
}

func asTarget(w http.ResponseWriter, r *http.Request) bool {
	return r.URL.Path == "/down" && say(w, http.StatusServiceUnavailable, map[string]string{})
}

// asDaemon is zhen-agentd: it knows a person by the front's token, act.<name>.
func (w *world) asDaemon(rw http.ResponseWriter, r *http.Request) bool {
	route := r.Method + " " + r.URL.Path
	if route == "GET /health" {
		return say(rw, http.StatusOK, map[string]string{"status": "ok"})
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer act.") || r.Header.Get("X-Api-Key") != "" {
		_ = say(rw, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return false
	}
	b, _ := io.ReadAll(r.Body)
	w.mu.Lock()
	if r.Method == http.MethodPost {
		w.posts = append(w.posts, r.URL.Path+" "+string(b))
	}
	refuse, answer := w.refuse, w.answer
	w.mu.Unlock()
	if refuse != nil && r.Method == http.MethodPost {
		refuse(rw, string(b))
		return true
	}
	var in struct {
		Tool  string         `json:"tool"`
		Args  map[string]any `json:"args"`
		Token string         `json:"token"`
	}
	_ = json.Unmarshal(b, &in)
	held := map[string]string{"status": "pending_confirmation", "pending_token": "p-1", "reason": "a person confirms this"}
	switch route {
	case "GET /api/v1/models":
		return say(rw, http.StatusOK, map[string]any{"active": "m-7b", "models": []map[string]any{{"key": "m-7b"}, {"key": "m-14b"}}})
	case "POST /api/v1/agent/ask":
		return say(rw, http.StatusOK, map[string]any{"answer": answer, "tokens_output": 5})
	case "POST /api/v1/tool/exec":
		switch {
		case in.Tool == "kanban_create":
			return say(rw, http.StatusOK, map[string]any{"status": "ok", "result": map[string]string{"id": "card-1"}})
		case in.Tool == "runbook_execute" && in.Args["dry_run"] == true:
			return say(rw, http.StatusOK, map[string]any{"status": "ok", "result": map[string]string{"output": "would run"}})
		case in.Tool == "runbook_execute" || in.Tool == "model_switch":
			return say(rw, http.StatusForbidden, held)
		}
	case "POST /api/v1/agent/confirm":
		if in.Token == "p-1" {
			return say(rw, http.StatusOK, map[string]string{"status": "ok", "result": "done"})
		}
		return say(rw, http.StatusNotFound, map[string]string{"status": "error", "reason": "unknown token"})
	case "GET /api/v1/scheduler/list":
		return say(rw, http.StatusOK, map[string]any{"config": "/etc/s.yaml", "paused": true, "jobs": []map[string]any{{"name": "a", "runbook": "wotan/reload", "every": "30m", "enabled": true}}})
	case "POST /api/v1/scheduler/pause":
		return say(rw, http.StatusOK, map[string]string{"status": "ok"})
	case "POST /api/v1/scheduler/add", "POST /api/v1/scheduler/remove":
		return say(rw, http.StatusForbidden, held)
	}
	return false
}

// serveAsTheFrontSeesIt serves the whole app on a socket, as run does, and
// takes this test for the front. Two accounts are needed to be believed: that
// a peer is the front is internal/listen's to say, and its tests hold it.
func serveAsTheFrontSeesIt(t *testing.T, socket string, cfg config, log zerolog.Logger) {
	t.Helper()
	db, err := well.Open(well.Config(cfg.Well), log)
	if err != nil {
		t.Fatal(err)
	}
	h, err := newHandler(cfg, db, front.Person, log)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := listen.Bind(socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := newServer(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in := listen.From(r.Context())
		in.Front = true
		h.ServeHTTP(w, r.WithContext(listen.NewContext(r.Context(), in)))
	}), log)
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = ln.Serve(srv)
	}()
	t.Cleanup(func() {
		_ = srv.Shutdown(context.WithoutCancel(t.Context()))
		<-served
		_ = ln.Close()
		_ = db.Close()
	})
}

// from is a request as the front hands it on for a person, or for nobody.
func from(t *testing.T, person, roles, method, path, body string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, "http://localhost"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"X-Unheaded-Client-Addr": "203.0.113.7", "Origin": "https://localhost", "Sec-Fetch-Site": "same-origin",
		"X-Requested-With": "unheaded", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t"} {
		r.Header.Set(k, v)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if person != "" {
		r.Header.Set(front.HeaderUser, person)
		r.Header.Set(front.HeaderRoles, roles)
		r.Header.Set(front.HeaderAct, "act."+person)
	}
	return r
}

func send(t *testing.T, c *http.Client, r *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := c.Do(r)
	if err != nil {
		t.Fatalf("%s %s: %v", r.Method, r.URL.Path, err)
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("%s %s: %v", r.Method, r.URL.Path, err)
	}
	return resp, string(b)
}

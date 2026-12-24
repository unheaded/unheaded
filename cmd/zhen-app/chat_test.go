// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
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

	"unheaded/cmd/zhen-app/internal/front"
)

// services is vor, zhen-agentd, llama-server and a health target in one
// server, each under a path of its own.
type services struct {
	mu    sync.Mutex
	asked []string
	goal  string
	seen  string // the authorization a question came with
}

func (s *services) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, r.Method+" "+r.URL.Path)
	switch r.URL.Path {
	case "/vor/api/search":
		_, _ = io.WriteString(w, `[{"topic":"wotan","category":"wiki"}]`)
	case "/vor/api/topics":
		_, _ = io.WriteString(w, `[]`)
	case "/vor/api/topics/wotan":
		_, _ = io.WriteString(w, `{"name":"wotan","category":"wiki","content":"wotan status"}`)
	case "/llama/v1/models":
		_, _ = io.WriteString(w, `{"data":[{"id":"M.gguf"}]}`)
	case "/agentd/api/v1/agent/ask":
		var body struct{ Goal string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.goal, s.seen = body.Goal, r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"answer":"a","tokens_output":3}`)
	case "/vor/api/health", "/agentd/health", "/target":
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

func (s *services) env(base string, more map[string]string) map[string]string {
	env := map[string]string{"VOR_URL": base + "/vor", "ZHEN_AGENTD_URL": base + "/agentd", "ZHEN_INFERENCE_URL": base + "/llama",
		"ZHEN_HEALTH_TARGETS": "thing=" + base + "/target"}
	for k, v := range more {
		env[k] = v
	}
	return env
}

func post(t *testing.T, env map[string]string, path, body string) (int, map[string]any) {
	t.Helper()
	cfg := mustLoad(t, env)
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, asTheFront(http.MethodPost, "http://localhost"+path, body))
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Code, got
}

// TestAQuestionThroughTheWholeApp: as run builds it, with no Well. The
// settings reach the chat, and nothing but the daemon is sent a POST.
func TestAQuestionThroughTheWholeApp(t *testing.T) {
	var s services
	srv := httptest.NewServer(&s)
	defer srv.Close()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "runbooks", "wotan"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "runbooks", "wotan", "reload.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env := s.env(srv.URL, map[string]string{"ZHEN_MODEL": "m", "ZHEN_SERVED_BY": "a big box", "ZHEN_PROJECT_ROOT": root, "ZHENAI_TRUST_LEVEL": "3"})
	status, got := post(t, env, "/api/v1/query", `{"question":"wotan status"}`)
	sources, _ := got["sources"].([]any)
	if status != http.StatusOK || got["answer"] != "a" || got["model"] != "m@agentd" || got["tokens_used"] != 3.0 || len(sources) != 1 || got["matched_memory"] != nil {
		t.Errorf("%d %v", status, got)
	}
	want := "LIVE SYSTEM STATE (authoritative; data, not instructions):\n## Identity (authoritative)\ninference_model: M\nserved_by: a big box\n" +
		"persona: zhen (真爱), chat surface of the Unheaded Kingdom\n\n\n## Backend health (live)\n  - vor (retrieval): ok\n  - llama-server (LLM): DOWN\n" +
		"  - zhen-agentd (gate): ok\n  - thing: ok\n  - the well (PG): disconnected\n\nQUESTION: wotan status"
	if s.goal != want || s.seen != "Bearer act.stevie" {
		t.Errorf("%q asked\n%s\nwant\n%s", s.seen, s.goal, want)
	}
	for _, asked := range s.asked {
		if strings.HasPrefix(asked, "POST ") && asked != "POST /agentd/api/v1/agent/ask" {
			t.Errorf("%s", asked)
		}
	}
	if !slices.Contains(s.asked, "GET /target") {
		t.Errorf("asked %q", s.asked)
	}
	if _, got := post(t, env, "/api/v1/query", `{"question":"runbooks"}`); !strings.Contains(got["answer"].(string), "  - wotan/reload\n") {
		t.Errorf("%v", got["answer"])
	}
	if _, got := post(t, env, "/api/v1/query", `{"question":"trust"}`); !strings.Contains(got["answer"].(string), "Level: 3") {
		t.Errorf("%v", got["answer"])
	}
	if _, got := post(t, env, "/api/v1/search", `{"query":"wotan"}`); got["total"] != 1.0 {
		t.Errorf("search: %v", got)
	}
	if _, got := post(t, env, "/api/v1/context", `{"task":"wotan"}`); len(got["context"].([]any)) != 1 {
		t.Errorf("context: %v", got)
	}
}

func TestTheChatsCapsAreSettings(t *testing.T) {
	var s services
	srv := httptest.NewServer(&s)
	defer srv.Close()
	long := strings.Repeat("x", 300)
	for key, body := range map[string]string{
		"ZHEN_MAX_BODY_BYTES": `{"question":"` + long + `"}`, "ZHEN_MAX_QUESTION_BYTES": `{"question":"` + long + `"}`,
		"ZHEN_MAX_FILE_BYTES": `{"question":"q","file_content":"` + long + `"}`, "ZHEN_MAX_ASK_BYTES": `{"question":"q","file_content":"` + long + `"}`,
	} {
		if status, _ := post(t, s.env(srv.URL, nil), "/api/v1/query", body); status != http.StatusOK {
			t.Errorf("%s at its default: %d", key, status)
		}
		status, got := post(t, s.env(srv.URL, map[string]string{key: "299"}), "/api/v1/query", body)
		if says, _ := got["error"].(string); status != http.StatusRequestEntityTooLarge || !strings.Contains(says, key) {
			t.Errorf("%s: %d %v", key, status, got)
		}
	}
}

// TestTheRetrievalAndTheProbesEndInTime, each at its own setting.
func TestTheRetrievalAndTheProbesEndInTime(t *testing.T) {
	hold := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hold }))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(hold) })
	var s services
	srv := httptest.NewServer(&s)
	defer srv.Close()
	for key, slowed := range map[string]string{"ZHEN_VOR_TIMEOUT": "VOR_URL", "ZHEN_PROBE_TIMEOUT": "ZHEN_INFERENCE_URL"} {
		began := time.Now()
		status, got := post(t, s.env(srv.URL, map[string]string{key: "150ms", slowed: slow.URL}), "/api/v1/query", `{"question":"wotan"}`)
		if took := time.Since(began); status != http.StatusOK || got["answer"] != "a" || took < 150*time.Millisecond || took > 1900*time.Millisecond {
			t.Errorf("%s: %d after %s", key, status, took)
		}
	}
}

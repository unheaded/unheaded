// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"unheaded/pkg/auth"
)

// S-KEY-GATE Step 146: the dashboard carries the executor's two revert
// calls for an admin, and refuses anyone else before anything is sent.

type fakeAgentd struct {
	mu    sync.Mutex
	calls []string
	act   map[string]any
	body  string
}

func (f *fakeAgentd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if parts := strings.Split(tok, "."); len(parts) == 3 {
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Act map[string]any `json:"act"`
		}
		_ = json.Unmarshal(raw, &claims)
		f.act = claims.Act
	}
	b, _ := io.ReadAll(r.Body)
	f.body = string(b)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"nonce":"n1","path":"a.txt"}`))
}

func (f *fakeAgentd) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func TestExecutorProxy(t *testing.T) {
	agentd := &fakeAgentd{}
	ts := httptest.NewTLSServer(agentd)
	t.Cleanup(ts.Close)
	t.Setenv(envZhenAgentdURL, ts.URL)
	e := newBFFEnv(t, nil)
	e.srv.executor.client = ts.Client()

	op := e.login(t, "dev", "operator")
	if rec := e.do(http.MethodGet, executorPrefix+"7/revert-challenge", "", nil, op); rec.Code != http.StatusForbidden {
		t.Fatalf("an operator: %d", rec.Code)
	}
	svc := map[string]string{"Authorization": e.f.Bearer("unheaded-cli", "dashboard-backend")}
	if rec := e.do(http.MethodGet, executorPrefix+"7/revert-challenge", "", svc); rec.Code != http.StatusForbidden {
		t.Fatalf("a service token: %d", rec.Code)
	}
	if agentd.count() != 0 {
		t.Fatalf("refused calls reached zhen-agentd: %v", agentd.calls)
	}

	boss := e.login(t, "boss", "admin")
	rec := e.do(http.MethodGet, executorPrefix+"7/revert-challenge", "", nil, boss)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"nonce":"n1"`) {
		t.Fatalf("challenge: %d %s", rec.Code, rec.Body)
	}
	if agentd.calls[0] != "GET /api/v1/executor/actions/7/revert-challenge" {
		t.Fatalf("forwarded as %v", agentd.calls)
	}
	if agentd.act["sub"] != "boss" || agentd.act["roles"].([]any)[0] != "admin" || agentd.act["amr"].([]any)[0] != "pwd" {
		t.Fatalf("act %v", agentd.act)
	}
	// A write needs X-Requested-With (CSRF), then goes on with its body.
	body := `{"nonce":"n1","assertion":{"id":"a2V5"}}`
	if rec := e.do(http.MethodPost, executorPrefix+"7/revert", body, nil, boss); rec.Code != http.StatusForbidden {
		t.Fatalf("a revert without X-Requested-With: %d", rec.Code)
	}
	if rec := e.do(http.MethodPost, executorPrefix+"7/revert", body, xrw, boss); rec.Code != http.StatusOK || agentd.body != body {
		t.Fatalf("revert: %d, zhen-agentd got %q", rec.Code, agentd.body)
	}
	if rec := e.do(http.MethodGet, executorPrefix+"x/revert-challenge", "", nil, boss); rec.Code != http.StatusBadRequest {
		t.Fatalf("a bad id: %d", rec.Code)
	}
}

func TestExecutorProxyOff(t *testing.T) {
	e := newBFFEnv(t, nil)
	boss := e.login(t, "boss", "admin")
	if rec := e.do(http.MethodGet, executorPrefix+"7/revert-challenge", "", nil, boss); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ZHEN_AGENTD_URL unset: %d", rec.Code)
	}
	t.Setenv(envZhenAgentdURL, "http://plain:20111")
	if _, err := executorProxyFromEnv(auth.LoadServiceAuthConfig("dashboard-backend")); err == nil {
		t.Fatal("a plain http zhen-agentd was accepted")
	}
}

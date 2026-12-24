// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
)

// TestNoProgramIsStarted (G16): what a person runs, zhen-agentd runs. No file
// of the app has a way to start a program.
func TestNoProgramIsStarted(t *testing.T) {
	files := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		files++
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, i := range parsed.Imports {
			if name, _ := strconv.Unquote(i.Path.Value); name == "os/exec" || name == "plugin" || name == "C" || name == "unsafe" {
				t.Errorf("%s imports %s", path, name)
			}
		}
		for _, call := range []string{"StartProcess", "ForkExec", "syscall.Exec", "RawSyscall", "syscall.Syscall"} {
			if strings.Contains(string(src), call) {
				t.Errorf("%s has %s", path, call)
			}
		}
		return nil
	})
	if err != nil || files < 20 {
		t.Errorf("%d files read, %v", files, err)
	}
}

// TestEveryRouteIsBuilt: none of the table answers "not built", for want of a
// line in main.
func TestEveryRouteIsBuilt(t *testing.T) {
	cfg := mustLoad(t, (&services{}).env("http://127.0.0.1:1", nil))
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range gate.Table() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, asTheFront(route.Method, "http://localhost"+strings.Replace(route.Path, "{name}", "x", 1), "{}"))
		if w.Code == http.StatusNotImplemented || w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
			t.Errorf("%s: %d %s", route, w.Code, w.Body)
		}
	}
}

// TestTheOperatorsSurfaceHasItsSettings: each reaches what it is for.
func TestTheOperatorsSurfaceHasItsSettings(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "runbooks", "wotan"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "runbooks", "wotan", "reload.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var s services
	srv := httptest.NewServer(&s)
	defer srv.Close()
	cfg := mustLoad(t, s.env(srv.URL, map[string]string{"ZHEN_PROJECT_ROOT": root, "ZHENAI_TRUST_LEVEL": "3", "ZHEN_MODEL": "m", "ZHEN_LOCAL_MAX_TOKENS": "77", "ZHEN_MAX_BODY_BYTES": "50"}))
	h, err := newHandler(cfg, noWellStore(t, cfg), func(*http.Request) (gate.Person, bool) { return gatetest.Operator(), true }, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	ask := func(method, path, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, asTheFront(method, "http://localhost"+path, body))
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Code, got
	}
	if _, got := ask(http.MethodGet, "/api/v1/runbooks", ""); got["total"] != 1.0 {
		t.Errorf("runbooks: %v", got)
	}
	if _, got := ask(http.MethodGet, "/api/v1/trust", ""); got["trust_level"] != 3.0 {
		t.Errorf("trust: %v", got)
	}
	// The daemon of this test has no models: the label is the setting.
	if _, got := ask(http.MethodGet, "/api/v1/models", ""); got["current_label"] != "m" {
		t.Errorf("models: %v", got)
	}
	if _, got := ask(http.MethodGet, "/api/v1/stats", ""); got["inference_model"] != "M" || got["local_max_tokens"] != 77.0 || got["vor_url"] != srv.URL || got["inference_url"] != srv.URL {
		t.Errorf("stats: %v", got)
	}
	_, got := ask(http.MethodGet, "/api/v1/system/state", "")
	delete(got, "timestamp")
	want := map[string]any{
		"webui": map[string]any{"status": "ok", "rag_ready": true, "well_connected": false, "startup_error": nil}, "vor": nil,
		"llama_server": map[string]any{"status": "ok", "model": "M"}, "agentd": map[string]any{"status": "ok", "url": srv.URL},
		"thing": map[string]any{"status": "ok", "url": srv.URL},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("state\ngot  %v\nwant %v", got, want)
	}
	if status, _ := ask(http.MethodPost, "/api/v1/generate-file", `{"content":"`+strings.Repeat("x", 50)+`"}`); status != http.StatusRequestEntityTooLarge {
		t.Errorf("ZHEN_MAX_BODY_BYTES: %d", status)
	}
	if !slices.Contains(s.asked, "GET /agentd/api/v1/models") {
		t.Errorf("asked %q", s.asked)
	}
}

// TestTheStateEndsAtTheProbesSetting, whatever the services do.
func TestTheStateEndsAtTheProbesSetting(t *testing.T) {
	hold := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hold }))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(hold) })
	cfg := mustLoad(t, (&services{}).env(slow.URL, map[string]string{"ZHEN_PROBE_TIMEOUT": "500ms"}))
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, asTheFront(http.MethodGet, "http://localhost/api/v1/system/state", ""))
	if took := time.Since(began); w.Code != http.StatusOK || took < 500*time.Millisecond || took > 950*time.Millisecond { // two in a row would be 1 s
		t.Errorf("%d after %s", w.Code, took)
	}
}

// TestTheProbesGoWhereTheSettingsSay: they follow no redirect, and an https
// target with a CA's file that holds none stops the app before it starts.
func TestTheProbesGoWhereTheSettingsSay(t *testing.T) {
	elsewhere := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			elsewhere = true
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	cfg := mustLoad(t, (&services{}).env(srv.URL, nil))
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, asTheFront(http.MethodGet, "http://localhost/api/v1/system/state", ""))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"thing":null`) || elsewhere {
		t.Errorf("%d %s, a redirect was followed: %v", w.Code, w.Body, elsewhere)
	}
	ca := filepath.Join(t.TempDir(), "none.pem")
	if err := os.WriteFile(ca, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UNHEADED_TLS_ENABLED", "true")
	t.Setenv("UNHEADED_TLS_CA_CERT", ca)
	cfg = mustLoad(t, map[string]string{"UNHEADED_TLS_ENABLED": "true", "UNHEADED_TLS_CA_CERT": ca})
	if _, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop()); err == nil || !strings.Contains(err.Error(), "ZHEN_HEALTH_TARGETS") {
		t.Errorf("a file that holds no CA: %v", err)
	}
}

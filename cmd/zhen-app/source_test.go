// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
)

// TestTheSourceViewerAsksTheConfiguredVor, on the app as main builds it,
// inside ZHEN_SOURCE_TIMEOUT.
func TestTheSourceViewerAsksTheConfiguredVor(t *testing.T) {
	wait := time.Duration(0)
	vor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(wait)
		if r.URL.Path == "/api/topics/tmux" {
			_, _ = w.Write([]byte(`{"name":"tmux","content":"# Keys\n<b>x</b>","source_trust":"external"}`))
		}
	}))
	defer vor.Close()
	cfg := mustLoad(t, map[string]string{"VOR_URL": vor.URL, "ZHEN_SOURCE_TIMEOUT": "200ms"})
	h, err := newHandler(cfg, noWellStore(t, cfg), func(*http.Request) (gate.Person, bool) { return gatetest.Viewer(), true }, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/source?id=tmux", nil))
		return w
	}
	w := get()
	var got struct{ Content, HTML string }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	if got.Content != "# Keys\n<b>x</b>" || !strings.Contains(got.HTML, `<h1 id="md-keys">`) || !strings.Contains(got.HTML, "&lt;b&gt;x&lt;/b&gt;") {
		t.Errorf("%+v", got)
	}
	wait = 400 * time.Millisecond
	if w := get(); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a slow vor: %d %s", w.Code, w.Body)
	}
}

// TestTheViewersCodeIsColoured, for a sheet of the corpus's own; one from
// outside stays plain.
func TestTheViewersCodeIsColoured(t *testing.T) {
	trust := ""
	vor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"name":"go","content":"` + "```go\\nfunc\\n```" + `","source_trust":"` + trust + `"}`))
	}))
	defer vor.Close()
	cfg := mustLoad(t, map[string]string{"VOR_URL": vor.URL})
	h, err := newHandler(cfg, noWellStore(t, cfg), func(*http.Request) (gate.Person, bool) { return gatetest.Viewer(), true }, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	for tr, want := range map[string]bool{"canonical": true, "external": false} {
		trust = tr
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/source?id=go", nil))
		var got struct{ HTML string }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || !strings.Contains(got.HTML, "func") {
			t.Fatalf("%s: %d %v %s", tr, w.Code, err, w.Body)
		}
		if strings.Contains(got.HTML, `<span class="hl-k">func</span>`) != want {
			t.Errorf("%s: coloured is not %v: %s", tr, want, got.HTML)
		}
	}
}

// TestTheViewerAsksVorAsTheChatDoes: over https with the deployment's CA, so
// one that cannot be read stops the program.
func TestTheViewerAsksVorAsTheChatDoes(t *testing.T) {
	cfg := mustLoad(t, map[string]string{"VOR_URL": "https://vor.test"})
	t.Setenv("UNHEADED_TLS_ENABLED", "true")
	t.Setenv("UNHEADED_TLS_CA_CERT", filepath.Join(t.TempDir(), "none.pem"))
	if _, err := newSource(cfg, zerolog.Nop()); err == nil || !strings.Contains(err.Error(), "VOR_URL") {
		t.Errorf("the viewer took https with no CA to trust: %v", err)
	}
}

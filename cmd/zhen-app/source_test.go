// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	h, err := newHandler(mustLoad(t, map[string]string{"VOR_URL": vor.URL, "ZHEN_SOURCE_TIMEOUT": "200ms"}),
		func(*http.Request) gate.Person { return gatetest.Viewer() })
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

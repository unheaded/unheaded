// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/gate"
)

// Gate G9 over the whole app. The caps on a question, a file and the request
// to the daemon are in TestTheChatsCapsAreSettings, what is saved and read
// back in internal/well.

// TestTheBodysCapIsOnEveryRoute, at its setting.
func TestTheBodysCapIsOnEveryRoute(t *testing.T) {
	w := newWorld(t)
	cfg := mustLoad(t, w.env(map[string]string{"ZHEN_MAX_BODY_BYTES": "99"}))
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range gate.Table() {
		if route.Method != http.MethodPost {
			continue
		}
		body := oneOfEach[route.String()]
		for _, stated := range []bool{true, false} {
			r := asTheFront(route.Method, "http://localhost"+body.path, body.body+strings.Repeat(" ", 100-len(body.body)))
			if !stated {
				r.ContentLength = -1
			}
			got := httptest.NewRecorder()
			h.ServeHTTP(got, r)
			want := http.StatusRequestEntityTooLarge
			if !stated && body.status == http.StatusServiceUnavailable {
				want = body.status // no Well: nothing is read
			}
			if !stated && route.Path == "/api/v1/agent/confirm" {
				want = http.StatusBadRequest // httputil.DecodeJSONBody has one word for a body it cannot read
			}
			if got.Code != want {
				t.Errorf("%s, length stated: %v: %d %s", route, stated, got.Code, got.Body)
			}
		}
	}
	if asked, _ := w.seen(); len(asked) != 0 {
		t.Errorf("asked %q", asked)
	}
}

// TestAnEarlierTurnIsCutBeforeItIsSent, at ZHEN_MAX_TURN_BYTES and between two
// characters.
func TestAnEarlierTurnIsCutBeforeItIsSent(t *testing.T) {
	var s services
	srv := httptest.NewServer(&s)
	defer srv.Close()
	cfg := mustLoad(t, s.env(srv.URL, map[string]string{"ZHEN_MAX_TURN_BYTES": "10"}))
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"wotan éééééé", "wotan"} { // é is two bytes, and the tenth is its first
		h.ServeHTTP(httptest.NewRecorder(), asTheFront(http.MethodPost, "http://localhost/api/v1/query", `{"question":"x`+q+`"}`))
	}
	if !strings.Contains(s.goal, "[user] xwotan é\n") {
		t.Errorf("sent %q", s.goal)
	}
}

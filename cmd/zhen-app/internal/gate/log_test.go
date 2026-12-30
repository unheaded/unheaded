// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
)

// logged is a gate whose person is who, and what it logs.
func logged(t *testing.T, who gate.Person, handlers map[string]http.Handler) (http.Handler, func() []map[string]any) {
	t.Helper()
	var out bytes.Buffer
	h, err := gate.New(gate.Config{Handlers: handlers, Log: zerolog.New(&out), AllowedHosts: []string{"zhen.test"},
		Identify: func(*http.Request) (gate.Person, bool) { return who, who != nil }})
	if err != nil {
		t.Fatal(err)
	}
	return h, func() []map[string]any {
		var lines []map[string]any
		for l := range strings.Lines(out.String()) {
			var line map[string]any
			if err := json.Unmarshal([]byte(l), &line); err != nil {
				t.Fatalf("%q: %v", l, err)
			}
			if ms, ok := line["ms"].(float64); !ok || ms < 0 {
				t.Errorf("no duration: %s", l)
			}
			delete(line, "ms")
			lines = append(lines, line)
		}
		out.Reset()
		return lines
	}
}

func same(t *testing.T, what string, got []map[string]any, want string) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Errorf("%s: logged\n%s\nwant\n%s", what, b, want)
	}
}

// TestARequestIsOneLine: who, from where, which route, what came of it, how
// much. The route is the table's: a path, a query, a header and a method that
// is none are whatever the client wrote.
func TestARequestIsOneLine(t *testing.T) {
	hello := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) })
	h, lines := logged(t, gatetest.Operator(), map[string]http.Handler{"GET /api/v1/runbooks/<name>": hello, "GET /health": hello, "GET /static/": http.NotFoundHandler()})
	ask(h, http.MethodGet, "/api/v1/runbooks/canary?q=canary", map[string]string{"User-Agent": "canary", "Cookie": "canary=canary"})
	same(t, "a read", lines(), `[{"bytes_in":0,"bytes_out":5,"client":"203.0.113.7","level":"info","message":"request","method":"GET","route":"GET /api/v1/runbooks/\u003cname\u003e","status":200,"status_class":"2xx","subject":"olga"}]`)
	ask(h, "CANARY", "/api/v1/runbooks/x", page())
	if got := lines(); len(got) != 1 || got[0]["method"] != "other" || got[0]["status"] != 405.0 || got[0]["status_class"] != "4xx" || got[0]["level"] != "warn" || got[0]["route"] != "/api/v1/runbooks/<name>" {
		t.Errorf("another method: %v", got)
	}
	r := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/query", strings.NewReader("1234567"))
	h.ServeHTTP(httptest.NewRecorder(), r)
	if got := lines(); len(got) != 1 || got[0]["bytes_in"] != 7.0 || got[0]["status"] != 501.0 || got[0]["status_class"] != "5xx" || got[0]["level"] != "error" {
		t.Errorf("a body: %v", got)
	}
	// A probe every few seconds is not news. One that is refused is.
	ask(h, http.MethodGet, "/health", nil)
	if got := lines(); len(got) != 0 {
		t.Errorf("an open route: %v", got)
	}
	ask(h, http.MethodGet, "/static/canary", nil)
	if got := lines(); len(got) != 1 || got[0]["status"] != 404.0 || got[0]["route"] != "GET /static/" {
		t.Errorf("a file that is not there: %v", got)
	}
	ask(h, http.MethodGet, "/canary", nil)
	if got := lines(); len(got) != 1 || got[0]["status"] != 404.0 || got[0]["route"] != "" {
		t.Errorf("a path that is no route: %v", got)
	}
	ask(h, http.MethodGet, "/health", map[string]string{"Host": "canary.test"})
	if got := lines(); len(got) != 1 || got[0]["status"] != 403.0 {
		t.Errorf("a host off the list: %v", got)
	}
}

// TestStrangersDoNotFillTheLog: anybody who reaches the front can be refused,
// as often as they like.
func TestStrangersDoNotFillTheLog(t *testing.T) {
	h, lines := logged(t, nil, nil)
	for range 500 {
		ask(h, http.MethodGet, "/api/v1/stats", nil)
	}
	got := lines()
	if len(got) < 10 || len(got) > 120 { // 60 a minute, and the minute may turn
		t.Errorf("%d lines", len(got))
	}
	if _, named := got[0]["subject"]; named || got[0]["status"] != 401.0 {
		t.Errorf("%v", got[0])
	}
	h, lines = logged(t, gatetest.Viewer(), nil)
	for range 200 {
		ask(h, http.MethodGet, "/api/v1/stats", nil)
	}
	if got := lines(); len(got) != 200 {
		t.Errorf("%d of a person's 200 requests are logged", len(got))
	}
}

// TestAnAnswerThatWasCutOffIsSaidToBe: the browser left, or the handler broke.
func TestAnAnswerThatWasCutOffIsSaidToBe(t *testing.T) {
	h, lines := logged(t, gatetest.Operator(), map[string]http.Handler{
		"GET /api/v1/stats": http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
		"GET /health":       http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("canary") }),
	})
	askWith(h, http.MethodGet, "/api/v1/stats", func(*http.Request) {})
	if got := lines(); len(got) != 1 || got[0]["status"] != 200.0 || got[0]["cut_off"] != nil {
		t.Errorf("an empty answer: %v", got)
	}
	askWith(h, http.MethodGet, "/api/v1/stats", func(r *http.Request) {
		ctx, leave := context.WithCancel(r.Context())
		leave()
		*r = *r.WithContext(ctx)
	})
	if got := lines(); len(got) != 1 || got[0]["status"] != 0.0 || got[0]["cut_off"] != true {
		t.Errorf("the browser left: %v", got)
	}
	func() {
		defer func() { _ = recover() }()
		ask(h, http.MethodGet, "/health", nil)
	}()
	if got := lines(); len(got) != 1 || got[0]["status"] != 0.0 || got[0]["cut_off"] != true || strings.Contains(got[0]["message"].(string), "canary") {
		t.Errorf("a handler that broke: %v", got)
	}
}

// TestTheConnectionIsStillReached: internal/slots sets a deadline on it
// through the writer a handler has.
func TestTheConnectionIsStillReached(t *testing.T) {
	var err error
	h, _ := logged(t, gatetest.Operator(), map[string]http.Handler{"GET /health": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		err = http.NewResponseController(w).Flush()
	})})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost/health", nil).WithContext(listen.NewContext(t.Context(), listen.Request{})))
	if err != nil || !w.Flushed {
		t.Errorf("%v", err)
	}
}

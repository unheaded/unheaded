// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gate_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
)

// TestABodyOverTheCapReachesNoHandler (gate G9): on every route that takes a
// POST, and a handler that reads a body of no stated length reads no more than
// the cap of it.
func TestABodyOverTheCapReachesNoHandler(t *testing.T) {
	const most = 100
	read, ran := 0, 0
	var readErr error
	handlers := map[string]http.Handler{}
	for _, r := range gate.Table() {
		handlers[r.String()] = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			ran++
			b, err := io.ReadAll(r.Body)
			read, readErr = len(b), err
		})
	}
	var who gate.Person
	h, err := gate.New(gate.Config{MaxBodyBytes: most, Handlers: handlers, Identify: func(*http.Request) (gate.Person, bool) { return who, who != nil }})
	if err != nil {
		t.Fatal(err)
	}
	send := func(route gate.Route, size int, stated bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(route.Method, "http://localhost"+strings.Replace(route.Path, "{name}", "x", 1), strings.NewReader(strings.Repeat("x", size)))
		if !stated {
			r.ContentLength = -1
		}
		for k, v := range map[string]string{"Origin": "https://localhost", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t"} {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		read, readErr, ran = 0, nil, 0
		h.ServeHTTP(w, r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https"})))
		return w
	}
	posts := 0
	for _, route := range gate.Table() {
		if route.Method != http.MethodPost {
			continue
		}
		posts++
		who = nil
		if w := send(route, most+1, true); w.Code != http.StatusUnauthorized || ran != 0 {
			t.Errorf("%s: a stranger's long body: %d", route, w.Code)
		}
		who = gatetest.Operator()
		if w := send(route, most, true); w.Code != http.StatusOK || read != most || readErr != nil {
			t.Errorf("%s: %d bytes: %d, %d read, %v", route, most, w.Code, read, readErr)
		}
		w := send(route, most+1, true)
		if w.Code != http.StatusRequestEntityTooLarge || ran != 0 {
			t.Errorf("%s: %d bytes: %d, handlers run: %d", route, most+1, w.Code, ran)
		} else if says := errorOf(t, w); says != "the request is over 100 bytes (ZHEN_MAX_BODY_BYTES)" {
			t.Errorf("%s: %q", route, says)
		}
		closedPolicy(t, route.String(), w)
		send(route, 10*most, false)
		if tooBig := new(http.MaxBytesError); ran != 1 || read != most || !errors.As(readErr, &tooBig) {
			t.Errorf("%s: no stated length: %d bytes read, %v", route, read, readErr)
		}
	}
	if posts < 10 {
		t.Errorf("%d routes tried", posts)
	}
}

// TestNoCapIsTheUsualOne: a gate that is given none still has one.
func TestNoCapIsTheUsualOne(t *testing.T) {
	h, _ := app(t, gatetest.Operator())
	r := httptest.NewRequest(http.MethodPost, "http://zhen.test/api/v1/search", strings.NewReader(strings.Repeat("x", 1<<20+1)))
	for k, v := range page() {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https"})))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("%d", w.Code)
	}
}

// TestARequestWithNoBodyKeepsNone: internal/slots starts the clock of an
// upload for one that has a body, and not for this.
func TestARequestWithNoBodyKeepsNone(t *testing.T) {
	none := false
	h, err := gate.New(gate.Config{Handlers: map[string]http.Handler{"GET /health": http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { none = r.Body == http.NoBody })}})
	if err != nil {
		t.Fatal(err)
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost/health", http.NoBody))
	if !none {
		t.Error("a request without a body has one now")
	}
}

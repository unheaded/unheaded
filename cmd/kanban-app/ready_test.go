// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
)

// pingStore is a Well that answers, refuses or hangs.
type pingStore struct {
	stubStore
	ask func(context.Context) error
}

func (p *pingStore) Ping(ctx context.Context) error { return p.ask(ctx) }

func boardOnGate(t *testing.T, g *wellGate) func(path string) (int, string) {
	t.Helper()
	s := newServerOnGate(Config{Port: "0"}, g)
	t.Cleanup(s.cancel)
	h, err := s.buildHandler(auth.ServiceAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	return func(path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
}

// The board is ready while the Well answers, and only then; /health, which
// the container is judged by, does not follow it.
func TestReadyAsksTheWell(t *testing.T) {
	t.Setenv(httputil.EnvReadyAskKeep, "0s")
	g := newWellGate()
	get := boardOnGate(t, g)
	want := func(what string, code int) {
		t.Helper()
		if got, body := get("/ready"); got != code || strings.Contains(body, "10.0.0.1") {
			t.Errorf("%s: /ready = %d %s, want %d without the error's text", what, got, body, code)
		}
		if got, _ := get("/health"); got != http.StatusOK {
			t.Errorf("%s: /health = %d, want 200", what, got)
		}
	}
	want("the Well has not answered yet", 503)
	var err atomic.Value
	err.Store(errors.New(""))
	g.attach(&pingStore{ask: func(context.Context) error {
		if e := err.Load().(error); e.Error() != "" {
			return e
		}
		return nil
	}})
	want("the Well answers", 200)
	err.Store(errors.New("dial tcp 10.0.0.1:5432: connection refused"))
	want("the Well went away", 503)
	err.Store(errors.New(""))
	want("the Well is back", 200)
}

// A Well that takes the question and never answers costs /ready its time
// limit and no more.
func TestReadyIsNotHeldByTheWell(t *testing.T) {
	t.Setenv(httputil.EnvReadyAskTimeout, "100ms")
	g := newWellGate()
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	g.attach(&pingStore{ask: func(context.Context) error { <-block; return nil }})
	get := boardOnGate(t, g)
	start := time.Now()
	if code, _ := get("/ready"); code != 503 {
		t.Errorf("/ready = %d, want 503", code)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("/ready took %s", d)
	}
}

func TestReadySettingIsRefused(t *testing.T) {
	t.Setenv(httputil.EnvReadyAskTimeout, "soon")
	s := newServerOnGate(Config{Port: "0"}, newWellGate())
	defer s.cancel()
	if _, err := s.buildHandler(auth.ServiceAuthConfig{}); err == nil {
		t.Fatal("built with READY_ASK_TIMEOUT=soon")
	}
}

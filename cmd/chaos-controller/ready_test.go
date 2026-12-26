// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"unheaded/pkg/httputil"
)

// /ready says whether an experiment can be started and taken back: it asks
// the journal, and /health does not change with it.
func TestReadySaysWhetherAnExperimentCanBeTakenBack(t *testing.T) {
	t.Setenv(httputil.EnvReadyAskKeep, "0s")
	h := newHarness(t, true)
	want := func(what string, code int, text string) {
		t.Helper()
		rec := h.do(http.MethodGet, "/ready", "")
		if rec.Code != code || !strings.Contains(rec.Body.String(), text) {
			t.Errorf("%s: /ready = %d %s, want %d with %q", what, rec.Code, rec.Body.String(), code, text)
		}
		if rec := h.do(http.MethodGet, "/health", ""); rec.Code != http.StatusOK {
			t.Errorf("%s: /health = %d, want 200", what, rec.Code)
		}
	}
	want("at the start", 200, `"ready":true`)

	var away atomic.Bool
	ask, err := httputil.NewReadyAsk(serviceName, "revert journal", func(ctx context.Context) error {
		if away.Load() {
			return errors.New("dial tcp 10.0.0.1:5432: secret detail")
		}
		return h.s.Ready(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	h.a.journal = ask
	away.Store(true)
	want("the journal is away", 503, `"ready":false`)
	if rec := h.do(http.MethodGet, "/ready", ""); strings.Contains(rec.Body.String(), "secret detail") {
		t.Error("the error's own text is in an open answer")
	}
	away.Store(false)
	want("the journal is back", 200, `"ready":true`)
	h.a.authEnabled = false
	want("auth is off", 503, "AUTH_ENABLED")
	h.a.authEnabled = true
	h.s.Stop()
	want("stopping", 503, `"ready":false`)
}

// A setting nobody can use stops the start.
func TestReadyAskSettingIsRefused(t *testing.T) {
	h := newHarness(t, true)
	t.Setenv(httputil.EnvReadyAskTimeout, "never")
	if _, err := newAPI(h.s, nil, true); err == nil {
		t.Fatal("started with READY_ASK_TIMEOUT=never")
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/metrics"
)

// Kingdom audit 2026-12-02 (KA-05): the webhooks took a page, a ticket or a
// pipeline receipt from anyone who could reach the port, and each one fed
// the signed alerts.critical state. With WEBHOOK_TOKEN_FILE set, every
// /v1/ route needs "Authorization: Bearer <token>"; /health, /ready and
// /metrics stay open.
func TestWebhookToken(t *testing.T) {
	dir := t.TempDir()
	tok := strings.Repeat("k", 64)
	path := filepath.Join(dir, "mailer.token")
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	sum, err := webhookTokenFromEnv(func(k string) string {
		if k == "WEBHOOK_TOKEN_FILE" {
			return path
		}
		return ""
	})
	if err != nil || sum == nil {
		t.Fatalf("%v %v", sum, err)
	}
	c := &clock{t0}
	m, _ := pipelineTest(t, t.TempDir(), 6, c)
	h := handler(m, metrics.NewRegistry(), nil, sum, nil)
	body := `{"version":"4","status":"firing","alerts":[{"status":"firing","labels":{"alertname":"AlertPipelineHeartbeat"}}]}`
	do := func(method, path, authz string) int {
		var r *http.Request
		if method == "POST" {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		if authz != "" {
			r.Header.Set("Authorization", authz)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	for _, p := range []string{"/v1/alerts/page", "/v1/alerts/ticket", "/v1/alerts/pipeline"} {
		for _, a := range []string{"", "Bearer wrong", "Bearer " + tok + "x", "Basic " + tok, tok} {
			if got := do("POST", p, a); got != http.StatusUnauthorized {
				t.Errorf("POST %s with %.12q: %d, want 401", p, a, got)
			}
		}
	}
	if !m.PipelineLast().IsZero() {
		t.Fatal("an unauthenticated receipt was counted")
	}
	if got := do("POST", "/v1/alerts/pipeline", "Bearer "+tok); got/100 != 2 {
		t.Fatalf("with the token: %d", got)
	}
	for _, p := range []string{"/v1/status", "/v1/outbox"} {
		if got := do("GET", p, ""); got != http.StatusUnauthorized {
			t.Errorf("GET %s: %d, want 401", p, got)
		}
		if got := do("GET", p, "Bearer "+tok); got != http.StatusOK {
			t.Errorf("GET %s with the token: %d", p, got)
		}
	}
	for _, p := range []string{"/health", "/ready", "/metrics"} {
		if got := do("GET", p, ""); got != http.StatusOK {
			t.Errorf("GET %s: %d, want open", p, got)
		}
	}

	// A token file others can read, or a short one, refuses to start.
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := webhookTokenFromEnv(func(string) string { return path }); err == nil {
		t.Error("a world-readable token was taken")
	}
	short := filepath.Join(dir, "short")
	if err := os.WriteFile(short, []byte("abc"), 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := webhookTokenFromEnv(func(string) string { return short }); err == nil {
		t.Error("a short token was taken")
	}
	// Unset: open, as before, and said so.
	if s, err := webhookTokenFromEnv(func(string) string { return "" }); err != nil || s != nil {
		t.Errorf("unset: %v %v", s, err)
	}
}

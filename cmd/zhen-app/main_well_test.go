// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package main

// Runs only under scripts/well/test-zhen-app.sh, against its throwaway server.
// Never point it at the real Well.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/well"
)

// liveSettings leaves the TLS mode to its default.
func liveSettings(t *testing.T) map[string]string {
	t.Helper()
	port := os.Getenv("WELL_TEST_ZHEN_APP_PORT")
	if port == "" {
		t.Skip("WELL_TEST_ZHEN_APP_PORT not set (run scripts/well/test-zhen-app.sh)")
	}
	if port == "5432" {
		t.Fatal("5432 is the live Well's port")
	}
	return map[string]string{"ZHEN_DB_HOST": "127.0.0.1", "ZHEN_DB_PORT": port,
		"ZHEN_DB_PASSWORD": os.Getenv("WELL_TEST_ZHEN_APP_PASSWORD"), "ZHEN_DB_SSLROOTCERT": os.Getenv("WELL_TEST_ZHEN_APP_CA")}
}

// TestWell_TheProgramConnects: the settings an environment file holds reach
// the Well, and /health and the start line say so.
func TestWell_TheProgramConnects(t *testing.T) {
	var env []string
	for k, v := range liveSettings(t) {
		env = append(env, k+"="+v)
	}
	cmd, stderr, resp := start(t, filepath.Join(rundir(t), "app.sock"), env...)
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || !strings.Contains(string(body), `"well_connected":true`) {
		t.Errorf("/health: %s %v", body, err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait() // before its log is read
	if s := stderr.String(); !strings.Contains(s, "connected to the Well") || strings.Contains(s, os.Getenv("WELL_TEST_ZHEN_APP_PASSWORD")) {
		t.Errorf("log %s", s)
	}
}

// TestWell_RememberIsHeldToItsSettings: the request's size and the saved
// text's are two settings.
func TestWell_RememberIsHeldToItsSettings(t *testing.T) {
	set := liveSettings(t)
	set["ZHEN_MAX_BODY_BYTES"], set["ZHEN_MAX_SAVED_BYTES"] = "100", "10"
	cfg := mustLoad(t, set)
	db, err := well.Open(well.Config(cfg.Well), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err := newHandler(cfg, db, func(*http.Request) (gate.Person, bool) { return gatetest.Operator(), true }, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]int{
		`{"question":"q","answer":"123456789"}`:                    http.StatusOK,
		`{"question":"q","answer":"1234567890"}`:                   http.StatusRequestEntityTooLarge,
		strings.Repeat(" ", 100) + `{"question":"q","answer":"a"}`: http.StatusRequestEntityTooLarge,
	} {
		r := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/remember", strings.NewReader(body))
		for k, v := range map[string]string{"Origin": "https://localhost", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t", "Content-Type": "application/json"} {
			r.Header.Set(k, v)
		}
		r = r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%q: %d %s, want %d", body, w.Code, w.Body, want)
		}
	}
}

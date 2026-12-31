// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMapRecord(t *testing.T) {
	file := filepath.Join(t.TempDir(), "record.json")
	put := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := newTestServer(t)
	get := func(method string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, httptest.NewRequest(method, mapPath, nil))
		return w
	}
	if w := get(http.MethodGet); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no file configured: %d", w.Code)
	}
	s.config.MapRecord = file
	if w := get(http.MethodGet); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), file) {
		t.Errorf("no file yet: %d %s", w.Code, w.Body)
	}
	put(`{"schema":1}`)
	if w := get(http.MethodGet); w.Code != http.StatusOK || w.Body.String() != `{"schema":1}` || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	put(`{"schema":`)
	if w := get(http.MethodGet); w.Code != http.StatusServiceUnavailable {
		t.Errorf("half a file: %d", w.Code)
	}
	if w := get(http.MethodPost); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
}

// The record lists open findings: it takes an admin's or an operator's login,
// at every spelling of its path. The page itself is open and holds no data.
func TestWhoMayReadTheMap(t *testing.T) {
	file := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(file, []byte(`{"schema":1,"secret":"an open finding"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newBFFEnv(t, func(c *Config) { c.MapRecord = file })
	people := map[string][]*http.Cookie{"nobody": nil}
	for _, role := range []string{"admin", "operator", "observer", "viewer"} {
		people[role] = []*http.Cookie{e.login(t, role, role)}
	}
	for who, want := range map[string]int{"admin": 200, "operator": 200, "observer": 403, "viewer": 403, "nobody": 401} {
		if rec := e.do(http.MethodGet, mapPath, "", nil, people[who]...); rec.Code != want {
			t.Errorf("%s: %d, want %d", who, rec.Code, want)
		}
		if want == 200 {
			continue
		}
		for _, target := range []string{mapPath + "/", mapPath + "?x=1", "/api/v1/../v1/map", "//api/v1/map", "/api/v1/%6dap"} {
			if rec := e.do(http.MethodGet, target, "", nil, people[who]...); rec.Code < 300 || strings.Contains(rec.Body.String(), "finding") {
				t.Errorf("%s at %s: %d %s", who, target, rec.Code, rec.Body)
			}
		}
	}
	svc := map[string]string{"Authorization": e.f.Bearer("unheaded-cli", "dashboard-backend")}
	if rec := e.do(http.MethodGet, mapPath, "", svc); rec.Code != http.StatusForbidden {
		t.Errorf("a service token: %d, want 403", rec.Code)
	}
}

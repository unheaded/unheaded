// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// What the dashboard serves beside its API (ADR-165 H1, H6): the pages' own
// files, no listing of them, and not the older pages of dashboard/.
func TestOnlyThePagesFilesAreServed(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WotanAddr = "localhost:19999"
	cfg.StaticFS = fstest.MapFS{"index.html": {Data: []byte("home")}, "js/app.js": {Data: []byte("script")}, "js/NOTES.md": {Data: []byte("notes")}}
	s, err := NewServer(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{
		"/": 200, "/js/app.js": 200, "/static/js/app.js": 200,
		"/js/": 404, "/static/": 200, "/static/js/": 404, "/viz/": 404, "/viz/index.html": 404, "/dashboard/": 404, "/dashboard/js/": 404,
	} {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want || strings.Contains(rec.Body.String(), "NOTES") {
			t.Errorf("%s: %d %q, want %d", path, rec.Code, rec.Body, want)
		}
	}
}

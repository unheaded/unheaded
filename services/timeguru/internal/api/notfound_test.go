// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/services/timeguru/internal/storage"
)

// With the real store and no timeline.md (east, 2026-10-23), /timeline
// answered 500: api.ErrNotFound was its own errors.New and never matched
// the store's. And readiness has to say there is nothing to serve.
func TestNoTimeline_404AndNotReady(t *testing.T) {
	st := storage.New() // no Well: reads serve, writes answer 503
	h := NewHandler(st)

	w := httptest.NewRecorder()
	h.HandleGetTimeline(w, httptest.NewRequest(http.MethodGet, "/timeline", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("GET /timeline with no timeline: %d, want 404", w.Code)
	}
	w = httptest.NewRecorder()
	h.HandleGetTimelineWithFormat(w, httptest.NewRequest(http.MethodGet, "/timeline", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("GET /timeline (format) with no timeline: %d, want 404", w.Code)
	}
	w = httptest.NewRecorder()
	h.HandleReady(w, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("/ready with no timeline: %d, want 503", w.Code)
	}
}

// Sync and import write; a GET used to run them.
func TestSyncImport_RequirePost(t *testing.T) {
	st := storage.New() // no Well: reads serve, writes answer 503
	h := NewHandler(st)
	for name, fn := range map[string]http.HandlerFunc{"sync": h.HandleSync, "import": h.HandleImport} {
		w := httptest.NewRecorder()
		fn(w, httptest.NewRequest(http.MethodGet, "/api/v1/timeline/"+name, nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d, want 405", name, w.Code)
		}
	}
}

// REV-4: an import the Well cannot hold, or an empty one, is the client's
// mistake (400); a Well that is away is 503, any other failure 500.
func TestImport_WhatTheStoreRefuses(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w: id too long", storage.ErrWellLimit), http.StatusBadRequest},
		{storage.ErrEmptyTimeline, http.StatusBadRequest},
		{storage.ErrWellUnavailable, http.StatusServiceUnavailable},
		{errors.New("disk full"), http.StatusInternalServerError},
	} {
		h := NewHandler(&mockStore{saveErr: c.err})
		w := httptest.NewRecorder()
		h.HandleImport(w, httptest.NewRequest(http.MethodPost, "/api/v1/timeline/import?format=json",
			strings.NewReader(`{"version":"1.0.0","milestones":[]}`)))
		if w.Code != c.want {
			t.Errorf("import refused with %q: %d, want %d: %s", c.err, w.Code, c.want, w.Body)
		}
	}
}

// An import is stored whole in either format; one that names a milestone
// twice is refused, for the Well would keep one of the two.
func TestImport_StoresWhatItIsGiven(t *testing.T) {
	const js = `{"version":"7","phases":[{"id":"p","name":"P","status":"planned"}],"milestones":[{"id":"a","name":"A","status":"pending"},{"id":"b","name":"B","status":"blocked","progress":5}]}`
	const ym = "version: \"7\"\nphases:\n- {id: p, name: P, status: planned}\nmilestones:\n- {id: a, name: A, status: pending}\n- {id: b, name: B, status: blocked, progress: 5}\n"
	for ct, body := range map[string]string{"application/json": js, "application/yaml": ym} {
		st := &mockStore{}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/timeline/import", strings.NewReader(body))
		r.Header.Set("Content-Type", ct)
		w := httptest.NewRecorder()
		NewHandler(st).HandleImport(w, r)
		if w.Code != http.StatusOK || st.timeline == nil {
			t.Errorf("%s: %d %s", ct, w.Code, w.Body)
			continue
		}
		tl := st.timeline
		if tl.Version != "7" || len(tl.Phases) != 1 || len(tl.Milestones) != 2 || tl.Milestones[1].Progress != 5 || tl.LastUpdated.IsZero() {
			t.Errorf("%s: stored %+v", ct, tl)
		}
	}
	st := &mockStore{}
	w := httptest.NewRecorder()
	NewHandler(st).HandleImport(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.ReplaceAll(js, `"id":"b"`, `"id":"a"`))))
	if w.Code != http.StatusBadRequest || st.saveCalls.Load() != 0 {
		t.Errorf("one id twice: %d, %d saves", w.Code, st.saveCalls.Load())
	}
}

// TOML was dropped 2026-12-07 (one config format; BurntSushi/toml's verdict
// is cut): an import that names it is refused, and nothing is saved.
func TestImportTOMLRefused(t *testing.T) {
	st := &mockStore{}
	h := NewHandler(st)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/timeline/import?format=toml", strings.NewReader("version = \"1.0.0\"\n"))
	w := httptest.NewRecorder()
	h.HandleImport(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "use json or yaml") {
		t.Fatalf("import ?format=toml: %d %s", w.Code, w.Body.String())
	}
	if n := st.saveCalls.Load(); n != 0 {
		t.Fatalf("saved %d times", n)
	}
}

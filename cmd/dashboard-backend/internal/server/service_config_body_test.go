// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServiceConfigBodiesAreBounded(t *testing.T) {
	s := newTestServer(t)
	for _, r := range []struct{ method, path string }{{http.MethodPost, "/api/v1/services"}, {http.MethodPut, "/api/v1/services/wotan"}} {
		for body, want := range map[string]int{
			`{"x":"` + strings.Repeat("a", maxServiceConfigBody) + `"}`: http.StatusRequestEntityTooLarge,
			`{"x":`: http.StatusBadRequest,
			`{}`:    http.StatusUnprocessableEntity,
		} {
			rec := httptest.NewRecorder()
			s.mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, strings.NewReader(body)))
			if rec.Code != want {
				t.Errorf("%s %s with %d bytes: %d, want %d", r.method, r.path, len(body), rec.Code, want)
			}
		}
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInstrument_APanicIsCountedAndAnEarlyHintIsNoAnswer(t *testing.T) {
	const route = "/sweep11"
	h := instrument(route, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/panic" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusNotFound)
	}))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not go on to net/http")
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/hint", nil))
	for status, want := range map[string]float64{"500": 1, "404": 1, "103": 0, "200": 0} {
		if got := httpRequests.WithLabelValues(route, status).Value(); got != want {
			t.Errorf("status %s counted %v times, want %v", status, got, want)
		}
	}
}

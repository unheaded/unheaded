// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Probes carry no service identity, so they share the bucket of their
// address: a caller that empties it must not make Wotan look down.
func TestProbesPassTheLimit(t *testing.T) {
	rl := callerLimiter(t)
	h := rl.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	get := func(path string) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "172.28.1.1:5000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 3; i++ {
		for _, p := range []string{"/health", "/ready", "/metrics"} {
			if c := get(p); c != http.StatusOK {
				t.Fatalf("%s, round %d: %d, want 200", p, i, c)
			}
		}
	}
	// The probes took nothing from the bucket, which holds one request.
	if c := get("/api/v1/topics"); c != http.StatusOK {
		t.Fatalf("first request: %d, want 200", c)
	}
	if c := get("/api/v1/topics"); c != http.StatusTooManyRequests {
		t.Fatalf("second request: %d, want 429", c)
	}
	if c := get("/ready"); c != http.StatusOK {
		t.Fatalf("/ready with the bucket empty: %d, want 200", c)
	}
}

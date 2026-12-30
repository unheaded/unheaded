// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// An open stream that asks again does not make a forgotten API key look used.
func TestStillAllowed_IsNoUseOfAnAPIKey(t *testing.T) {
	now := time.Now()
	st := NewMemAPIKeyStore(WithAPIKeyClock(func() time.Time { return now }))
	key, _, err := st.Create(t.Context(), "prober", RoleObserver, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	used := func() *time.Time {
		recs, err := st.List(t.Context())
		if err != nil || len(recs) != 1 {
			t.Fatal(recs, err)
		}
		return recs[0].LastUsedAt
	}
	allowed := true
	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := st.Authenticate(r.Context(), key); err != nil {
			allowed = false
			return
		}
		StopRecheck(http.NotFoundHandler()).ServeHTTP(w, r)
	})
	r := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)
	if !StillAllowed(guard, r) || !allowed {
		t.Fatal("refused")
	}
	if at := used(); at != nil {
		t.Errorf("a recheck moved the last use to %v", at)
	}
	guard.ServeHTTP(httptest.NewRecorder(), r)
	if used() == nil {
		t.Error("a request of its own is a use")
	}
}

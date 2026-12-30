// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"unheaded/pkg/auth"
)

// A list that cannot be read opens no more than the right one.
func TestWrapAuth_AMistypedNetworkOpensNothing(t *testing.T) {
	t.Setenv("UNHEADED_TLS_ENABLED", "")
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("AUTH_API_KEYS", "k-test")
	for _, list := range []string{"127.0.0.0/8", "127.0.0.0/8,,"} {
		t.Setenv("AUTH_ANONYMOUS_FROM", list)
		d := newTestDaemon(t)
		mux := http.NewServeMux()
		d.registerHandlers(mux)
		h := d.wrapAuth(mux, auth.LoadServiceAuthConfig("unheaded-daemon"))
		for _, p := range []string{"/metrics", "/api/v1/info", "/api/v1/state"} {
			r := httptest.NewRequest("GET", p, nil)
			r.RemoteAddr = "203.0.113.9:1"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 401 {
				t.Errorf("list %q opens %s to a stranger: %d", list, p, w.Code)
			}
		}
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/bff"
	"unheaded/pkg/bff/sessions"
)

// An open stream asks again whether its session lives; that is no use of it, so
// a page left open does not keep a login alive.
func TestServerSession_ARecheckIsNoUse(t *testing.T) {
	a := serverApp(t, sessions.NewMem(), nil)
	c := a.login("dev", "operator")
	guard := auth.Middleware(a.b.Authenticator())(auth.StopRecheck(nil))
	r := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)
	r.AddCookie(c)
	for at := time.Duration(0); at < bff.DefaultSessionIdle-5*time.Minute; at += 5 * time.Minute {
		a.clk.Advance(5 * time.Minute)
		if !auth.StillAllowed(guard, r) {
			t.Fatalf("refused %v after the login", at+5*time.Minute)
		}
	}
	a.clk.Advance(5 * time.Minute)
	if auth.StillAllowed(guard, r) {
		t.Error("the rechecks kept the session alive past its idle time")
	}
}

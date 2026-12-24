// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
)

// tyrinLogin is Tyrin's login front as serve builds it, from the
// environment, on a mux of its own.
type tyrinLogin struct {
	t   *testing.T
	b   *bff.BFF
	mux *http.ServeMux
}

func startLogin(t *testing.T) *tyrinLogin {
	t.Helper()
	mux := http.NewServeMux()
	b, err := loginFront(mux)
	if err != nil {
		t.Fatalf("loginFront: %v", err)
	}
	if b == nil {
		t.Fatal("loginFront: no login with an issuer in the environment")
	}
	t.Cleanup(b.Close)
	return &tyrinLogin{t: t, b: b, mux: mux}
}

func (l *tyrinLogin) do(method, target, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	l.t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.Header.Set(bff.HeaderRequestedWith, bff.RequestedWithValue)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	l.mux.ServeHTTP(rec, req)
	return rec
}

// logIn returns the session cookie of a login as user, and the Max-Age it
// was set with: the issuer token's life when the session ends with the
// token, none when the server keeps the session.
func (l *tyrinLogin) logIn(user, password string) (*http.Cookie, int) {
	l.t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": password})
	rec := l.do(http.MethodPost, "/auth/login", string(body), nil)
	if rec.Code != http.StatusOK {
		l.t.Fatalf("login as %s: %d %s", user, rec.Code, rec.Body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-unheaded_session_tyrin" {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
				l.t.Fatalf("session cookie %+v", c)
			}
			return &http.Cookie{Name: c.Name, Value: c.Value}, c.MaxAge
		}
	}
	l.t.Fatalf("no session cookie in %v", rec.Result().Cookies())
	return nil, 0
}

// loggedIn reports whether cookie is a session Tyrin accepts: at /auth/me,
// and as the credential the API's auth chain is given.
func (l *tyrinLogin) loggedIn(cookie *http.Cookie) bool {
	l.t.Helper()
	me := l.do(http.MethodGet, "/auth/me", "", cookie).Code
	req := httptest.NewRequest(http.MethodGet, "/api/v1/items", nil)
	req.AddCookie(cookie)
	id, err := l.b.Authenticator().Authenticate(req.Context(), req)
	api := err == nil && id != nil
	if (me == http.StatusOK) != api {
		l.t.Fatalf("/auth/me says %d and the API's authenticator says %v (%v)", me, api, err)
	}
	return api
}

// noWell keeps every test here off a real Well whatever it gets wrong:
// nothing listens on port 9.
func noWell(t *testing.T) {
	t.Helper()
	t.Setenv("WELL_HOST", "127.0.0.1")
	t.Setenv("WELL_PORT", "9")
	for _, k := range []string{"AUTH_BFF_DEV_PLAINTEXT", bff.EnvSessionStore, "AUTH_SESSION_WELL_PASSWORD", "AUTH_SESSION_WELL_SSLMODE",
		bff.EnvSessionIdle, bff.EnvSessionMaxAge, bff.EnvClientUserLoginFailures, bff.EnvClientLoginFailures, bff.EnvFlow} {
		t.Setenv(k, "")
	}
}

// Tyrin's login takes the session keys every login front takes. Unset, a
// session is this process's memory: a restart forgets it, which is why the
// keys are there.
func TestLoginFront_SessionKeys(t *testing.T) {
	noWell(t)
	t.Setenv("AUTH_ISSUER_URL", "")
	if b, err := loginFront(http.NewServeMux()); b != nil || err != nil {
		t.Fatalf("no issuer: %v %v, want no login and no error", b, err)
	}

	is := bfftest.NewIssuer(t, serviceName)
	pw := is.AddUser(t, "dev", "operator")
	t.Setenv("AUTH_ISSUER_URL", is.URL)

	// Unset: in memory, and ending with the issuer's token (the cookie is
	// given that token's life). The same cookie means nothing to the next
	// process.
	first := startLogin(t)
	cookie, maxAge := first.logIn("dev", pw)
	if maxAge <= 0 || maxAge > 3600 {
		t.Fatalf("a token-bound session's cookie has Max-Age %d, want the token's life", maxAge)
	}
	if !first.loggedIn(cookie) {
		t.Fatal("a fresh login is not accepted")
	}
	if startLogin(t).loggedIn(cookie) {
		t.Fatal("a session kept in memory survived a restart: this test no longer shows why the Well is needed")
	}

	// The Well, without the role's password: Tyrin does not start, and
	// does not settle for memory.
	t.Setenv(bff.EnvSessionStore, bff.SessionStoreWell)
	if _, err := loginFront(http.NewServeMux()); err == nil || !strings.Contains(err.Error(), "AUTH_SESSION_WELL_PASSWORD") || !strings.Contains(err.Error(), "bff_tyrin") {
		t.Fatalf("%s=well without the role's password: %v, want a refusal naming AUTH_SESSION_WELL_PASSWORD and bff_tyrin", bff.EnvSessionStore, err)
	}
	t.Setenv(bff.EnvSessionStore, "sqlite")
	if _, err := loginFront(http.NewServeMux()); err == nil {
		t.Fatal("an unknown session store was accepted")
	}
	// A limit that would silently not apply stops the start.
	t.Setenv(bff.EnvSessionStore, "")
	t.Setenv(bff.EnvSessionIdle, "45m")
	if _, err := loginFront(http.NewServeMux()); err == nil {
		t.Fatal("a session limit without a session store was accepted")
	}

	// dev-memory: the Well's lifetimes without a Well. The answer says so.
	t.Setenv(bff.EnvSessionStore, bff.SessionStoreDevMemory)
	dev := startLogin(t)
	body, _ := json.Marshal(map[string]string{"username": "dev", "password": pw})
	if rec := dev.do(http.MethodPost, "/auth/login", string(body), nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "absolute_expires_at") {
		t.Fatalf("dev-memory login: %d %s", rec.Code, rec.Body)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
)

func pendingCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if strings.HasSuffix(c.Name, "-mfa") && c.Value != "" {
			return c
		}
	}
	t.Fatalf("no pending cookie in %v", rec.Header().Values("Set-Cookie"))
	return nil
}

func assertionsBody(cd string) string {
	b, _ := json.Marshal(map[string]any{"assertions": []map[string]string{{"id": "a2V5", "client_data_json": cd, "authenticator_data": "YWQ", "signature": "c2ln"}}})
	return string(b)
}

func TestMFA_LoginThroughAFront(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddKeyUser(t, "boss", "admin")
	rec := a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mfa_required":true`) {
		t.Fatalf("first step: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "ticket") {
		t.Fatal("the issuer's ticket reached the browser")
	}
	pc := pendingCookie(t, rec)
	if !pc.HttpOnly || !pc.Secure || pc.SameSite != http.SameSiteStrictMode || pc.MaxAge != 120 || pc.Path != "/" {
		t.Fatalf("pending cookie %+v", pc)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == bff.CookieNameFor(svc, false) {
			t.Fatal("a session before the key step")
		}
	}
	// Without the pending cookie: refused.
	if rec := a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW()); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no pending cookie: %d", rec.Code)
	}
	// From another browser address: refused (and the pending step is spent).
	if rec := a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc), fromAddr("192.0.2.99:1")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("another client: %d", rec.Code)
	}
	// A fresh first step, then the key step: the session, with amr.
	rec = a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW())
	pc = pendingCookie(t, rec)
	rec = a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"amr":["pwd","hwk"]`) {
		t.Fatalf("key step: %d %s", rec.Code, rec.Body)
	}
	sc := sessionCookie(t, rec)
	me := a.do(http.MethodGet, "/auth/me", "", withCookie(sc))
	if me.Code != http.StatusOK || !strings.Contains(me.Body.String(), `"amr":["pwd","hwk"]`) {
		t.Fatalf("me: %d %s", me.Code, me.Body)
	}
	// The pending step is spent: twice is refused.
	if rec := a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("twice: %d", rec.Code)
	}
	// Without X-Requested-With: refused before anything.
	if rec := a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withCookie(pc)); rec.Code != http.StatusForbidden {
		t.Fatalf("no X-Requested-With: %d", rec.Code)
	}
}

// A failed key step costs what a wrong password costs.
func TestMFA_FailureSpendsTheBudget(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddKeyUser(t, "boss", "admin")
	perUser, _ := a.b.LoginFailureBudgets()
	for i := 0; i < perUser; i++ {
		rec := a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW())
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d first step: %d %s", i, rec.Code, rec.Body)
		}
		if rec := a.do(http.MethodPost, "/auth/mfa", assertionsBody("YmFk"), withXRW(), withCookie(pendingCookie(t, rec))); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	if rec := a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW()); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failed key steps: %d", perUser, rec.Code)
	}
}

// A user who needs no key: amr pwd, as before.
func TestMFA_PasswordOnlyShowsPwd(t *testing.T) {
	a := newApp(t, nil)
	c := a.login("dev", "operator")
	me := a.do(http.MethodGet, "/auth/me", "", withCookie(c))
	if !strings.Contains(me.Body.String(), `"amr":["pwd"]`) {
		t.Fatalf("me %s", me.Body)
	}
}

func TestKeys_EnrolThroughAFront(t *testing.T) {
	a := newApp(t, nil)
	// An account without a key: begin, then finish.
	pw := a.is.AddUser(t, "nokey", "operator")
	sc := sessionCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("nokey", pw), withXRW()))
	body, _ := json.Marshal(map[string]string{"password": pw, "code": "AAAA-BBBB"})
	rec := a.do(http.MethodPost, "/auth/keys/begin", string(body), withXRW(), withCookie(sc))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "public_key") {
		t.Fatalf("begin: %d %s", rec.Code, rec.Body)
	}
	pc := pendingCookie(t, rec)
	fin, _ := json.Marshal(map[string]string{"name": "k1", "client_data_json": "Y2Q", "attestation_object": "YXR0"})
	rec = a.do(http.MethodPost, "/auth/keys/finish", string(fin), withXRW(), withCookie(sc), withCookie(pc))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enrolled":"k1"`) {
		t.Fatalf("finish: %d %s", rec.Code, rec.Body)
	}
	// Finish again with the spent pending step: refused.
	if rec := a.do(http.MethodPost, "/auth/keys/finish", string(fin), withXRW(), withCookie(sc), withCookie(pc)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("finish twice: %d", rec.Code)
	}
	// Without a session, or without X-Requested-With: refused.
	if rec := a.do(http.MethodPost, "/auth/keys/begin", string(body), withXRW()); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", rec.Code)
	}
	if rec := a.do(http.MethodPost, "/auth/keys/begin", string(body), withCookie(sc)); rec.Code != http.StatusForbidden {
		t.Fatalf("no X-Requested-With: %d", rec.Code)
	}
}

// An account with a key: the begin asks for a touch first.
func TestKeys_LaterKeyNeedsATouch(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddKeyUser(t, "boss", "admin")
	rec := a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW())
	sc := sessionCookie(t, a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pendingCookie(t, rec))))
	body, _ := json.Marshal(map[string]string{"password": pw})
	rec = a.do(http.MethodPost, "/auth/keys/begin", string(body), withXRW(), withCookie(sc))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"touch_required":true`) {
		t.Fatalf("begin: %d %s", rec.Code, rec.Body)
	}
	pc := pendingCookie(t, rec)
	// A bad touch: refused.
	bad, _ := json.Marshal(map[string]any{"password": pw, "assertions": []map[string]string{{"id": "a2V5", "client_data_json": "YmFk", "authenticator_data": "YWQ", "signature": "c2ln"}}})
	if rec := a.do(http.MethodPost, "/auth/keys/touch", string(bad), withXRW(), withCookie(sc), withCookie(pc)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad touch: %d", rec.Code)
	}
	rec = a.do(http.MethodPost, "/auth/keys/begin", string(body), withXRW(), withCookie(sc))
	pc = pendingCookie(t, rec)
	good, _ := json.Marshal(map[string]any{"password": pw, "assertions": []map[string]string{{"id": "a2V5", "client_data_json": bfftest.GoodAssertion, "authenticator_data": "YWQ", "signature": "c2ln"}}})
	rec = a.do(http.MethodPost, "/auth/keys/touch", string(good), withXRW(), withCookie(sc), withCookie(pc))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "public_key") {
		t.Fatalf("touch: %d %s", rec.Code, rec.Body)
	}
}

// The "Add a security key" window names the enrolled keys (Stevie,
// 2026-12-17). A front passes the issuer's names on only from
// /auth/keys/begin, which needs a session and the password again: never
// from the login, and never on a refusal.
func TestKeys_EnrolledNamesOnlyAfterSessionAndPassword(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddKeyUser(t, "boss", "admin")
	a.is.SetKeyNames("boss", "yk5", "<b>x</b>", "has space", strings.Repeat("n", 33), "")

	// The login's own key step: the options, no names.
	rec := a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mfa_required":true`) {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "yk5") || strings.Contains(rec.Body.String(), `"keys"`) {
		t.Fatalf("the login answer names the enrolled keys: %s", rec.Body)
	}
	sc := sessionCookie(t, a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pendingCookie(t, rec))))

	// With the session and the password: the names a key can have, as JSON
	// strings; the others are dropped.
	body, _ := json.Marshal(map[string]string{"password": pw})
	rec = a.do(http.MethodPost, "/auth/keys/begin", string(body), withXRW(), withCookie(sc))
	var out struct {
		TouchRequired bool     `json:"touch_required"`
		Keys          []string `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || !out.TouchRequired {
		t.Fatalf("begin: %d %s", rec.Code, rec.Body)
	}
	if len(out.Keys) != 2 || out.Keys[0] != "yk5" || out.Keys[1] != "<b>x</b>" {
		t.Fatalf("keys %q, want yk5 and <b>x</b>", out.Keys)
	}

	// A wrong password, or no session: no names.
	wrong, _ := json.Marshal(map[string]string{"password": "not the password"})
	if rec := a.do(http.MethodPost, "/auth/keys/begin", string(wrong), withXRW(), withCookie(sc)); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "yk5") {
		t.Fatalf("wrong password: %d %s", rec.Code, rec.Body)
	}
	if rec := a.do(http.MethodPost, "/auth/keys/begin", string(body), withXRW()); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "yk5") {
		t.Fatalf("no session: %d %s", rec.Code, rec.Body)
	}
}

// An account under the floor (no key yet): the names come with the
// enrolment's options, an empty list when there is none; an issuer that
// names nothing leaves the field out, so the window claims nothing.
func TestKeys_EnrolledNamesForAFirstKey(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddUser(t, "nokey", "admin")
	sc := sessionCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("nokey", pw), withXRW()))
	body, _ := json.Marshal(map[string]string{"password": pw, "code": "AAAA-BBBB"})
	rec := a.do(http.MethodPost, "/auth/keys/begin", string(body), withXRW(), withCookie(sc))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"keys"`) {
		t.Fatalf("an issuer that names no keys: %d %s", rec.Code, rec.Body)
	}
	a.is.SetKeyNames("nokey")
	rec = a.do(http.MethodPost, "/auth/keys/begin", string(body), withXRW(), withCookie(sc))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"keys":[]`) {
		t.Fatalf("no key yet: %d %s", rec.Code, rec.Body)
	}
}

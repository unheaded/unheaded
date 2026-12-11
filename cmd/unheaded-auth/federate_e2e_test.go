// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"unheaded/pkg/bff"
	"unheaded/pkg/webauthn"
)

// S-FEDERATE Steps 46 and 48: the real issuer and a real front in code
// mode. A browser stand-in (a cookie jar for the issuer, cookies carried by
// hand for the front, redirects followed by hand) logs in with a password
// and, for an admin, a software key at the issuer's page; the front's
// session carries amr. (The issuer is package main, so this end-to-end
// test lives beside it, as keygate_e2e_test.go does.)

type fedFront struct {
	h       http.Handler
	cookies map[string]*http.Cookie
}

func newFedFront(t *testing.T, r *codeRig) *fedFront {
	t.Helper()
	b, err := bff.New(bff.Config{ServiceName: "dashboard-backend", IssuerURL: r.ts.URL, Flow: bff.FlowCode, RedirectURI: dashCB,
		Minter: r.fx.Minter("dashboard-backend")})
	if err != nil {
		t.Fatalf("front: %v", err)
	}
	t.Cleanup(b.Close)
	mux := http.NewServeMux()
	mux.Handle("/auth/", b.Handler())
	return &fedFront{h: mux, cookies: map[string]*http.Cookie{}}
}

func (f *fedFront) get(target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for _, c := range f.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(f.cookies, c.Name)
		} else {
			f.cookies[c.Name] = c
		}
	}
	return rec
}

// federatedLogin runs the whole browser journey for user and returns the
// front's /auth/me body.
func federatedLogin(t *testing.T, r *codeRig, user string) map[string]any {
	t.Helper()
	front := newFedFront(t, r)
	rec := front.get("/auth/start?return=/board")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("/auth/start = %d", rec.Code)
	}
	authz := rec.Header().Get("Location")
	if !strings.HasPrefix(authz, r.ts.URL+"/authorize?") {
		t.Fatalf("sent to %q", authz)
	}
	browser := codeBrowser(t)
	pg := get(t, browser, authz)
	if pg.status != 200 {
		t.Fatalf("issuer page = %d: %s", pg.status, pg.body)
	}
	req, csrf := hidden(t, pg.body)
	pg = r.password(t, browser, req, csrf, user, mfaPassword)
	callback := pg.location
	if pg.status == 200 && strings.Contains(pg.body, `id="keystep"`) {
		ticket, chal := keyStepData(t, pg.body)
		body, _ := json.Marshal(map[string]any{"req": req, "csrf": csrf, "ticket": ticket, "assertions": []assertionJSON{assertionOf(r.k1, chal)}})
		hr, _ := http.NewRequest(http.MethodPost, r.ts.URL+"/authorize/mfa", bytes.NewReader(body))
		hr.Header.Set("Content-Type", "application/json")
		resp, err := browser.Do(hr)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("/authorize/mfa = %d %v", resp.StatusCode, out)
		}
		callback = out["redirect"]
	} else if pg.status != http.StatusSeeOther {
		t.Fatalf("issuer login = %d: %s", pg.status, pg.body)
	}
	cu, err := url.Parse(callback)
	if err != nil || cu.Scheme+"://"+cu.Host+cu.Path != dashCB {
		t.Fatalf("issuer sent the browser to %q", callback)
	}
	rec = front.get("/auth/callback?" + cu.RawQuery)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/board" {
		t.Fatalf("front callback = %d to %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	rec = front.get("/auth/me")
	if rec.Code != 200 {
		t.Fatalf("/auth/me = %d %s", rec.Code, rec.Body.String())
	}
	var me map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	return me
}

func TestFederateE2EPassword(t *testing.T) {
	r := newCodeRig(t, nil)
	me := federatedLogin(t, r, "dev")
	if me["sub"] != "dev" || !strings.Contains(strings.Join(anyStrings(me["amr"]), ","), "pwd") || strings.Contains(strings.Join(anyStrings(me["amr"]), ","), "hwk") {
		t.Fatalf("me %v", me)
	}
}

func TestFederateE2ESecurityKey(t *testing.T) {
	r := newCodeRig(t, nil)
	me := federatedLogin(t, r, "boss")
	if me["sub"] != "boss" || strings.Join(anyStrings(me["amr"]), ",") != "pwd,hwk" || strings.Join(anyStrings(me["roles"]), ",") != "admin" {
		t.Fatalf("me %v", me)
	}
}

func anyStrings(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// Step 48: with the page at the issuer, the WebAuthn origin is the
// issuer's. A deployment with fronts in both modes lists both origins: the
// front's (password mode relays assertions made on its page) and the
// issuer's (code mode, made on the issuer's page). Each assertion is held
// to the origin it was made on.
func TestBothModesBothOrigins(t *testing.T) {
	const frontOrigin, issuerOrigin = "https://dash.demo.unheaded.org", "https://auth.demo.unheaded.org"
	r := newCodeRig(t, func(c *issuerConfig) {
		c.RP.Origins = []string{frontOrigin, issuerOrigin}
	})
	for _, origin := range []string{frontOrigin, issuerOrigin, "https://evil.example.org"} {
		r.k1.Origin = origin
		_, out := r.first(t, "boss")
		st, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out)))
		want := 200
		if origin == "https://evil.example.org" {
			want = 401
		}
		if st != want {
			t.Fatalf("an assertion made on %s = %d, want %d", origin, st, want)
		}
	}
	if _, err := newIssuer(issuerConfig{IssuerURL: "http://127.0.0.1:1", KeyFile: r.f.keyFile, UsersFile: r.f.usersFile, DevPlaintext: true,
		RP: webauthn.RelyingParty{ID: mfaRPID, Origins: []string{"https://auth.other.example"}}}); err == nil {
		t.Fatal("an origin off the RP ID was accepted at start")
	}
}

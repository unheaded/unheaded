// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/bff"
	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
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
	// A read and a write behind the front's own auth chain, as a real
	// front's: an observer reads, only operator and above write.
	mux.HandleFunc("GET /api/v1/view", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /api/v1/change", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	chain, err := auth.NewServiceChain(auth.ServiceAuthConfig{Enabled: true, ServiceName: "dashboard-backend"},
		auth.ServiceRoutes{OpenPaths: []string{"/auth"}, Authenticators: []auth.Authenticator{b.Authenticator()}})
	if err != nil {
		t.Fatal(err)
	}
	return &fedFront{h: chain(mux), cookies: map[string]*http.Cookie{}}
}

func (f *fedFront) do(method, target string) int {
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set(bff.HeaderRequestedWith, bff.RequestedWithValue)
	for _, c := range f.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec.Code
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

// S-FEDERATE Step 95: a front in code mode, the issuer, the adopter's
// provider, and back: for an operator, and for an admin with a key.
func providerJourney(t *testing.T, r *fedRig, sub string) map[string]any {
	t.Helper()
	return providerJourneyAs(t, r, fakeidp.Person{Sub: sub})
}

func providerJourneyAs(t *testing.T, r *fedRig, who fakeidp.Person) map[string]any {
	t.Helper()
	me, _ := providerJourneyFront(t, r, who)
	return me
}

func providerJourneyFront(t *testing.T, r *fedRig, who fakeidp.Person) (map[string]any, *fedFront) {
	t.Helper()
	front := newFedFront(t, r.codeRig)
	rec := front.get("/auth/start?return=/board")
	authz := rec.Header().Get("Location")
	c := codeBrowser(t)
	pg := get(t, c, authz)
	req, csrf := hidden(t, pg.body)
	st := postFormWith(t, c, r.ts.URL+"/federation/fake/start", "", url.Values{"req": {req}, "csrf": {csrf}})
	if st.status != http.StatusSeeOther {
		t.Fatalf("start = %d", st.status)
	}
	r.idps["fake"].As(who)
	pg = r.callback(t, c, "fake", r.idps["fake"].Callback(t, st.location))
	callback := pg.location
	if pg.status == 200 && strings.Contains(pg.body, `id="keystep"`) {
		ticket, chal := keyStepData(t, pg.body)
		kreq, kcsrf := keyStepReq(t, pg.body)
		body, _ := json.Marshal(map[string]any{"req": kreq, "csrf": kcsrf, "ticket": ticket, "assertions": []assertionJSON{assertionOf(r.k1, chal)}})
		hr, _ := http.NewRequest(http.MethodPost, r.ts.URL+"/authorize/mfa", bytes.NewReader(body))
		hr.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(hr)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		callback = out["redirect"]
	}
	cu, err := url.Parse(callback)
	if err != nil || !strings.HasPrefix(callback, dashCB+"?") {
		t.Fatalf("issuer sent the browser to %q (%d)", callback, pg.status)
	}
	if rec := front.get("/auth/callback?" + cu.RawQuery); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/board" {
		t.Fatalf("front callback = %d", rec.Code)
	}
	rec = front.get("/auth/me")
	var me map[string]any
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &me) != nil {
		t.Fatalf("/auth/me = %d %s", rec.Code, rec.Body.String())
	}
	return me, front
}

// S-FEDERATE Step 152: a stranger through a public provider becomes an
// observer, reads a front's view, cannot write, and is gone after the
// expiry.
func TestFederateE2EPublic(t *testing.T) {
	r, rev := newPublicRig(t, publicTop, publicPolicy)
	me, front := providerJourneyFront(t, r, fakeidp.Person{Sub: "visitor"})
	if me["sub"] != "fake:visitor" || strings.Join(anyStrings(me["roles"]), ",") != "observer" {
		t.Fatalf("a stranger: %v", me)
	}
	if code := front.do("GET", "/api/v1/view"); code != http.StatusOK {
		t.Fatalf("the observer view = %d", code)
	}
	if code := front.do("POST", "/api/v1/change"); code != http.StatusForbidden {
		t.Fatalf("a write as a public observer = %d", code)
	}
	r.clock.Add(3 * time.Hour)
	r.iss.sweepPublic(context.Background())
	if r.exists("visitor") || len(rev.calls) != 1 {
		t.Fatalf("after the expiry: exists %v, revokes %v", r.exists("visitor"), rev.calls)
	}
}

func TestFederateE2EProvider(t *testing.T) {
	r := newFedRig(t)
	r.add(t, "fake", "op-1", "operator")
	if me := providerJourney(t, r, "op-1"); me["sub"] != "fake:op-1" || strings.Join(anyStrings(me["amr"]), ",") != "fed" || strings.Join(anyStrings(me["roles"]), ",") != "operator" {
		t.Fatalf("operator: %v", me)
	}
	u := r.add(t, "fake", "admin-1", "admin")
	if err := r.mem.AddKey(context.Background(), u.ID, identity.Key{CredID: r.k1.CredID, COSEKey: r.k1.COSEKey(), Alg: r.k1.Alg, Name: "k1"}); err != nil {
		t.Fatal(err)
	}
	if me := providerJourney(t, r, "admin-1"); me["sub"] != "fake:admin-1" || strings.Join(anyStrings(me["amr"]), ",") != "fed,hwk" || strings.Join(anyStrings(me["roles"]), ",") != "admin" {
		t.Fatalf("admin: %v", me)
	}
}

// S-FEDERATE Step 110: a new person from a listed tenant gets an account
// with the mapped role on first login and uses a front at once.
func TestFederateE2EFirstLogin(t *testing.T) {
	r := newFedRigWith(t, map[string]string{"fake": tenantPolicy + "    roles:\n      g-ops: operator\n"})
	me := providerJourneyAs(t, r, fakeidp.Person{Sub: "newcomer", Tid: "tenant-1", Groups: []string{"g-ops"}})
	if me["sub"] != "fake:newcomer" || strings.Join(anyStrings(me["roles"]), ",") != "operator" {
		t.Fatalf("first login: %v", me)
	}
	if !r.exists("newcomer") {
		t.Fatal("no account was made")
	}
}

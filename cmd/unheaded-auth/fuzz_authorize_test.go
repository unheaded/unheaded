// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth/authtest"
)

// S-FEDERATE Step 25: no query to /authorize and no body to
// /authorize/login, /authorize/mfa or /token panics the issuer, sends the
// browser anywhere, or produces a code or a token.

func fuzzProvider(f *testing.F) (*issuer, http.Handler, string) {
	f.Helper()
	fx := newFuzzFixture(f)
	tf := authtest.New(f, serviceName, "dashboard-backend")
	p := filepath.Join(f.TempDir(), "clients.yaml")
	if err := os.WriteFile(p, []byte("clients:\n  - id: dashboard-backend\n    redirect_uris: ["+dashCB+"]\n"), 0o600); err != nil {
		f.Fatal(err)
	}
	iss, err := newIssuer(issuerConfig{IssuerURL: "http://127.0.0.1:19020", KeyFile: fx.keyFile, UsersFile: fx.usersFile, DevPlaintext: true,
		StateDir: f.TempDir(), ClientsFile: p, TrustDir: tf.Trust, Audiences: []string{"unheaded", "dashboard-backend"}})
	if err != nil {
		f.Fatal(err)
	}
	return iss, iss.Handler(), tf.Bearer("dashboard-backend", serviceName)
}

func FuzzAuthorize(f *testing.F) {
	ch := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	for _, q := range []string{
		"response_type=code&client_id=dashboard-backend&redirect_uri=" + url.QueryEscape(dashCB) + "&state=s&code_challenge=" + ch + "&code_challenge_method=S256",
		"client_id=dashboard-backend&redirect_uri=https://evil.example/cb",
		"client_id=dashboard-backend&client_id=x", "", "%zz", "state=" + strings.Repeat("a", 600),
	} {
		f.Add(q, "req=x&csrf=y&username=dev&password=correct+horse+battery")
	}
	iss, h, _ := fuzzProvider(f)
	// A live request, so the fuzzer can reach the login by finding it.
	id, csrf, err := iss.authReqs.open(authReq{client: "dashboard-backend", redirect: dashCB, state: "s", challenge: ch}, time.Now())
	if err != nil {
		f.Fatal(err)
	}
	f.Add("", "req="+id+"&csrf="+csrf+"&username=dev&password=wrong")
	f.Fuzz(func(t *testing.T, query, body string) {
		r := httptest.NewRequest(http.MethodGet, "/authorize", nil)
		r.URL.RawQuery = query
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if loc := w.Header().Get("Location"); loc != "" || (w.Code >= 300 && w.Code < 400) {
			t.Fatalf("query %q: %d to %q", query, w.Code, loc)
		}
		r = httptest.NewRequest(http.MethodPost, "/authorize/login", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: authzCookieBase, Value: csrf})
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "code=") {
			t.Fatalf("body %q: %d produced a code", body, w.Code)
		}
		r = httptest.NewRequest(http.MethodPost, "/authorize/mfa", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: authzCookieBase, Value: csrf})
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "redirect") {
			t.Fatalf("mfa body %q: %d", body, w.Code)
		}
	})
}

func FuzzToken(f *testing.F) {
	for _, b := range []string{
		"grant_type=authorization_code&code=x&redirect_uri=" + url.QueryEscape(dashCB) + "&code_verifier=" + strings.Repeat("a", 43),
		"grant_type=password&username=dev&password=correct+horse+battery",
		"", "%", "code=a&code=b", strings.Repeat("&", 5000),
	} {
		f.Add(b)
	}
	iss, h, bearer := fuzzProvider(f)
	// A live code, so the fuzzer can reach the PKCE check by finding it.
	code, err := iss.codes.issue(codeGrant{client: "dashboard-backend", redirect: dashCB, challenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", user: "dev", roles: []string{"operator"}, amr: []string{"pwd"}, authTime: time.Now()}, time.Now())
	if err != nil {
		f.Fatal(err)
	}
	f.Add("grant_type=authorization_code&code=" + code + "&redirect_uri=" + url.QueryEscape(dashCB) + "&code_verifier=" + strings.Repeat("b", 50))
	f.Fuzz(func(t *testing.T, body string) {
		r := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Authorization", bearer)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "access_token") {
			t.Fatalf("body %q earned a token (%d)", body, w.Code)
		}
	})
}

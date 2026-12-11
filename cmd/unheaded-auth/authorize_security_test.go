// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// S-FEDERATE Steps 27, 28 and 31: the page's headers, the lockout on the
// page, the counters, and no code, verifier, password or token in a log.

func TestAuthorizeHeaders(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	p := newPKCE(t)
	pg := get(t, c, r.ts.URL+"/authorize?"+authzQuery("dashboard-backend", dashCB, "s", p).Encode())
	req, csrf := hidden(t, pg.body)
	bad := get(t, codeBrowser(t), r.ts.URL+"/authorize?client_id=stranger")
	wrong := r.password(t, c, req, csrf, "dev", "wrong password here")
	code := codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, "s")
	tokPage := postFormWith(t, &http.Client{}, r.ts.URL+"/token", r.fx.Bearer("dashboard-backend", serviceName), url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {dashCB}, "code_verifier": {p.verifier},
	})
	if tokPage.status != 200 {
		t.Fatalf("/token = %d", tokPage.status)
	}
	for name, h := range map[string]http.Header{"page": pg.header, "error page": bad.header, "wrong password": wrong.header, "token": tokPage.header} {
		if h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control %q", name, h.Get("Cache-Control"))
		}
		if h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: Referrer-Policy %q", name, h.Get("Referrer-Policy"))
		}
		if h.Get("X-Frame-Options") != "DENY" || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: framing allowed: XFO %q CSP %q", name, h.Get("X-Frame-Options"), h.Get("Content-Security-Policy"))
		}
	}
	csp := pg.header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "form-action 'self' https://dash.example.org", "base-uri 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("page CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(pg.body, "<script>") || regexp.MustCompile(`\son[a-z]+=`).MatchString(pg.body) {
		t.Errorf("inline script on the page or allowed by the CSP")
	}
	// The CSRF cookie: HttpOnly, SameSite=Lax, and Secure with the __Host-
	// prefix outside dev (the rig is dev: plain name, not Secure).
	var ck *http.Cookie
	for _, x := range (&http.Response{Header: pg.header}).Cookies() {
		if x.Name == authzCookieBase {
			ck = x
		}
	}
	if ck == nil || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode {
		t.Fatalf("CSRF cookie %+v", ck)
	}
}

func TestAuthzCookieSecureOutsideDev(t *testing.T) {
	iss := &issuer{cfg: issuerConfig{}}
	if iss.authzCookie() != "__Host-"+authzCookieBase {
		t.Fatalf("cookie name %q", iss.authzCookie())
	}
	w := &headerRecorder{h: http.Header{}}
	iss.setAuthzCookie(w, "v", 60)
	got := w.h.Get("Set-Cookie")
	for _, want := range []string{"__Host-" + authzCookieBase + "=v", "Path=/", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(got, want) {
			t.Fatalf("Set-Cookie %q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "Domain=") {
		t.Fatalf("Set-Cookie %q names a domain", got)
	}
}

type headerRecorder struct{ h http.Header }

func (r *headerRecorder) Header() http.Header         { return r.h }
func (r *headerRecorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *headerRecorder) WriteHeader(int)             {}

// Step 28: a wrong password on the page charges the same pair and source
// windows as POST /login: the browser's address is the source.
func TestAuthorizeCountsFailures(t *testing.T) {
	r := newCodeRig(t, func(c *issuerConfig) { c.Lockout = lockoutLimits{PerPair: 3, PerSource: 5, Window: 10 * time.Minute} })
	c := codeBrowser(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "s", newPKCE(t)))
	for i := 0; i < 3; i++ {
		if pg := r.password(t, c, req, csrf, "dev", "wrong password here"); pg.status != 401 {
			t.Fatalf("failure %d = %d", i, pg.status)
		}
	}
	if pg := r.password(t, c, req, csrf, "dev", mfaPassword); pg.status != http.StatusTooManyRequests || pg.header.Get("Retry-After") == "" {
		t.Fatalf("the right password after 3 failures = %d, want 429 with Retry-After", pg.status)
	}
	// The JSON path from the same address is locked for the same pair.
	if resp, _ := login(t, r.ts, `{"username":"dev","password":"`+mfaPassword+`"}`); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("/login after the page's failures = %d, want 429", resp.StatusCode)
	}
	// And the source window counts across users on the page.
	for i := 0; i < 2; i++ {
		_ = r.password(t, c, req, csrf, "boss", "wrong password here")
	}
	if pg := r.password(t, c, req, csrf, "boss", mfaPassword); pg.status != http.StatusTooManyRequests {
		t.Fatalf("another user from a source past its budget = %d, want 429", pg.status)
	}
	r.clock.Add(11 * time.Minute)
	// The request itself has expired (10 minutes); a fresh one logs in.
	if pg := r.password(t, c, req, csrf, "dev", mfaPassword); pg.status != 400 || pg.location != "" {
		t.Fatalf("an expired request = %d %q", pg.status, pg.location)
	}
	req, csrf = r.start(t, c, authzQuery("dashboard-backend", dashCB, "s2", newPKCE(t)))
	codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, "s2")
}

// Step 31: no code, verifier, password, ticket, CSRF token or access token
// reaches the log, on success or on refusal.
func TestNoSecretsLogged(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	p := newPKCE(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "state-xyz", p))
	_ = r.password(t, c, req, csrf, "dev", "a wrong password typed here")
	code := codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, "state-xyz")
	bearer := r.fx.Bearer("dashboard-backend", serviceName)
	_, _ = r.token(t, bearer, code, dashCB, "x"+p.verifier[1:])
	code2, p2 := r.loginCode(t)
	_, out := r.token(t, bearer, code2, dashCB, p2.verifier)
	_, _ = r.token(t, bearer, code2, dashCB, p2.verifier) // replay: logged loudly
	tok, _ := out["access_token"].(string)
	c3 := codeBrowser(t)
	req3, csrf3 := r.start(t, c3, authzQuery("dashboard-backend", dashCB, "s3", newPKCE(t)))
	ticket, _ := keyStepData(t, r.password(t, c3, req3, csrf3, "boss", mfaPassword).body)

	logged := buf.String()
	if !strings.Contains(logged, "authorization code issued") || !strings.Contains(logged, "auth.code_replayed") {
		t.Fatalf("the log lacks the expected lines:\n%s", logged)
	}
	for name, secret := range map[string]string{
		"code": code, "code2": code2, "verifier": p.verifier, "verifier2": p2.verifier, "password": mfaPassword,
		"wrong password": "a wrong password typed here", "csrf": csrf, "req": req, "access token": tok,
		"ticket": ticket, "service token": strings.TrimPrefix(bearer, "Bearer "), "challenge": p.challenge,
	} {
		if secret == "" {
			t.Fatalf("%s is empty", name)
		}
		if strings.Contains(logged, secret) {
			t.Fatalf("the %s is in the log", name)
		}
	}
}

// The WebAuthn helpers of login.js are the same text as auth.js's.
func TestLoginJSHelpersMatchAuthJS(t *testing.T) {
	page, err := os.ReadFile("static/login.js")
	if err != nil {
		t.Fatal(err)
	}
	front, err := os.ReadFile("../../pkg/bff/static/auth.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"b64uToBuf", "bufToB64u", "getOptions", "assertions"} {
		a, b := jsFunc(t, string(page), fn), jsFunc(t, string(front), fn)
		if a != b {
			t.Errorf("%s differs between login.js and auth.js:\n%s\n---\n%s", fn, a, b)
		}
	}
}

// jsFunc cuts "function name(" up to the closing brace at its indentation.
func jsFunc(t *testing.T, src, name string) string {
	t.Helper()
	i := strings.Index(src, "  function "+name+"(")
	if i < 0 {
		t.Fatalf("no function %s", name)
	}
	j := strings.Index(src[i:], "\n  }\n")
	if j < 0 {
		t.Fatalf("function %s does not end", name)
	}
	return src[i : i+j+4]
}

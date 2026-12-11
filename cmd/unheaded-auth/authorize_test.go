// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
)

// S-FEDERATE Steps 17 and 21: the issuer as an OIDC provider to the fronts,
// authorization code with PKCE (S256 only), a login page at the issuer,
// and the front proving itself at /token with its service token.

const (
	dashCB  = "https://dash.example.org/auth/callback"
	boardCB = "https://board.example.org/auth/callback"
)

type codeRig struct {
	*mfaRig
	fx *authtest.Fixture
}

func newCodeRig(t *testing.T, mod func(*issuerConfig)) *codeRig {
	t.Helper()
	fx := authtest.New(t, serviceName, "dashboard-backend", "kanban-app")
	body := "clients:\n  - id: dashboard-backend\n    redirect_uris: [" + dashCB + "]\n  - id: kanban-app\n    redirect_uris: [" + boardCB + "]\n"
	p := filepath.Join(t.TempDir(), "clients.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newMFARig(t, func(c *issuerConfig) {
		c.ClientsFile = p
		c.TrustDir = fx.Trust
		c.Audiences = []string{"unheaded", "dashboard-backend", "kanban-app"}
		if mod != nil {
			mod(c)
		}
	})
	return &codeRig{mfaRig: r, fx: fx}
}

// browser is a client with a cookie jar that never follows a redirect.
func codeBrowser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type pkce struct{ verifier, challenge string }

func newPKCE(t *testing.T) pkce {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	v := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(v))
	return pkce{v, base64.RawURLEncoding.EncodeToString(sum[:])}
}

func authzQuery(clientID, redirect, state string, p pkce) url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirect},
		"state":                 {state},
		"code_challenge":        {p.challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {"openid"},
	}
}

type page struct {
	status   int
	body     string
	location string
	header   http.Header
}

func get(t *testing.T, c *http.Client, u string) page {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return page{resp.StatusCode, string(b), resp.Header.Get("Location"), resp.Header}
}

func postFormWith(t *testing.T, c *http.Client, u, authz string, form url.Values) page {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return page{resp.StatusCode, string(b), resp.Header.Get("Location"), resp.Header}
}

// postForm is a form POST with no cookies (the /token caller).
func postForm(t *testing.T, u, authz string, form url.Values) reply {
	t.Helper()
	p := postFormWith(t, &http.Client{}, u, authz, form)
	return reply{p.status, p.header}
}

var hiddenRe = regexp.MustCompile(`name="(req|csrf)" value="([^"]*)"`)

func hidden(t *testing.T, body string) (req, csrf string) {
	t.Helper()
	for _, m := range hiddenRe.FindAllStringSubmatch(body, -1) {
		switch m[1] {
		case "req":
			req = html.UnescapeString(m[2])
		case "csrf":
			csrf = html.UnescapeString(m[2])
		}
	}
	if req == "" || csrf == "" {
		t.Fatalf("no req/csrf in page:\n%s", body)
	}
	return req, csrf
}

// start opens /authorize in browser c and returns the page's hidden fields.
func (r *codeRig) start(t *testing.T, c *http.Client, q url.Values) (string, string) {
	t.Helper()
	p := get(t, c, r.ts.URL+"/authorize?"+q.Encode())
	if p.status != 200 {
		t.Fatalf("/authorize = %d: %s", p.status, p.body)
	}
	return hidden(t, p.body)
}

func (r *codeRig) password(t *testing.T, c *http.Client, req, csrf, user, pass string) page {
	t.Helper()
	return postFormWith(t, c, r.ts.URL+"/authorize/login", "", url.Values{"req": {req}, "csrf": {csrf}, "username": {user}, "password": {pass}})
}

// codeFrom checks a redirect to want with state and returns its code.
func codeFrom(t *testing.T, p page, want, state string) string {
	t.Helper()
	if p.status != http.StatusSeeOther {
		t.Fatalf("login = %d, want 303: %s", p.status, p.body)
	}
	u, err := url.Parse(p.location)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != want {
		t.Fatalf("redirect to %q, want %q", got, want)
	}
	if u.Query().Get("state") != state {
		t.Fatalf("state = %q, want %q", u.Query().Get("state"), state)
	}
	code := u.Query().Get("code")
	if len(code) < 43 {
		t.Fatalf("code %q", code)
	}
	return code
}

func (r *codeRig) token(t *testing.T, authz, code, redirect, verifier string) (int, map[string]any) {
	t.Helper()
	p := postFormWith(t, &http.Client{}, r.ts.URL+"/token", authz, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier},
	})
	var out map[string]any
	_ = json.Unmarshal([]byte(p.body), &out)
	return p.status, out
}

// loginCode runs authorize → page → password → code for dev at the dashboard.
func (r *codeRig) loginCode(t *testing.T) (string, pkce) {
	t.Helper()
	c := codeBrowser(t)
	p := newPKCE(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "st-1", p))
	return codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, "st-1"), p
}

func (r *codeRig) frontClaims(t *testing.T, tok, aud string) *auth.Identity {
	t.Helper()
	v := verifier(t, r.ts, aud)
	req, _ := http.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	id, err := v.Authenticate(req.Context(), req)
	if err != nil {
		t.Fatalf("token for %s: %v", aud, err)
	}
	return id
}

func TestAuthorizeHappyPath(t *testing.T) {
	r := newCodeRig(t, nil)
	code, p := r.loginCode(t)
	st, out := r.token(t, r.fx.Bearer("dashboard-backend", serviceName), code, dashCB, p.verifier)
	if st != 200 {
		t.Fatalf("/token = %d %v", st, out)
	}
	tok, _ := out["access_token"].(string)
	if out["token_type"] != "Bearer" || tok == "" {
		t.Fatalf("answer %v", out)
	}
	id := r.frontClaims(t, tok, "dashboard-backend")
	if id.Subject != "dev" || len(id.Roles) != 1 || id.Roles[0] != "operator" {
		t.Fatalf("identity %+v", id)
	}
	if id.Extra["amr"] != "pwd" {
		t.Fatalf("amr %q", id.Extra["amr"])
	}
}

func TestAuthorizeWithASecurityKey(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	p := newPKCE(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "st-k", p))
	pg := r.password(t, c, req, csrf, "boss", mfaPassword)
	if pg.status != 200 || !strings.Contains(pg.body, `id="keystep"`) {
		t.Fatalf("boss's password = %d, want the key step page:\n%s", pg.status, pg.body)
	}
	ticket, chal := keyStepData(t, pg.body)
	body, _ := json.Marshal(map[string]any{"req": req, "csrf": csrf, "ticket": ticket, "assertions": []assertionJSON{assertionOf(r.k1, chal)}})
	hr, _ := http.NewRequest(http.MethodPost, r.ts.URL+"/authorize/mfa", bytes.NewReader(body))
	hr.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 || out["redirect"] == "" {
		t.Fatalf("/authorize/mfa = %d %v", resp.StatusCode, out)
	}
	code := codeFrom(t, page{status: 303, location: out["redirect"]}, dashCB, "st-k")
	st, tokOut := r.token(t, r.fx.Bearer("dashboard-backend", serviceName), code, dashCB, p.verifier)
	if st != 200 {
		t.Fatalf("/token = %d %v", st, tokOut)
	}
	id := r.frontClaims(t, tokOut["access_token"].(string), "dashboard-backend")
	if id.Subject != "boss" || id.Extra["amr"] != "pwd,hwk" {
		t.Fatalf("identity %+v", id)
	}
}

var dataRe = regexp.MustCompile(`data-(ticket|options)="([^"]*)"`)

func keyStepData(t *testing.T, body string) (string, []byte) {
	t.Helper()
	var ticket, opts string
	for _, m := range dataRe.FindAllStringSubmatch(body, -1) {
		if m[1] == "ticket" {
			ticket = html.UnescapeString(m[2])
		} else {
			opts = html.UnescapeString(m[2])
		}
	}
	var pk map[string]any
	if err := json.Unmarshal([]byte(opts), &pk); err != nil || ticket == "" {
		t.Fatalf("key step data: ticket %q options %q: %v", ticket, opts, err)
	}
	return ticket, challengeOf(t, map[string]any{"public_key": pk})
}

// Every refusal at /authorize is a page at the issuer: never a redirect,
// least of all to a URI the client did not register.
func TestAuthorizeRefusesWithoutRedirect(t *testing.T) {
	r := newCodeRig(t, nil)
	p := newPKCE(t)
	base := authzQuery("dashboard-backend", dashCB, "s", p)
	with := func(k, v string) url.Values {
		q := url.Values{}
		for kk, vv := range base {
			q[kk] = append([]string(nil), vv...)
		}
		if v == "\x00drop" {
			q.Del(k)
		} else {
			q.Set(k, v)
		}
		return q
	}
	cases := map[string]url.Values{
		"unknown client":         with("client_id", "stranger"),
		"no client":              with("client_id", "\x00drop"),
		"redirect one char off":  with("redirect_uri", "https://dash.example.org/auth/callbacK"),
		"redirect trailing /":    with("redirect_uri", dashCB+"/"),
		"redirect case":          with("redirect_uri", "https://DASH.example.org/auth/callback"),
		"redirect added query":   with("redirect_uri", dashCB+"?x=1"),
		"redirect other client":  with("redirect_uri", boardCB),
		"redirect prefix":        with("redirect_uri", "https://dash.example.org/auth/callback.evil.example"),
		"no redirect":            with("redirect_uri", "\x00drop"),
		"no state":               with("state", "\x00drop"),
		"empty state":            with("state", ""),
		"state too long":         with("state", strings.Repeat("a", 513)),
		"no challenge":           with("code_challenge", "\x00drop"),
		"short challenge":        with("code_challenge", "abc"),
		"method plain":           with("code_challenge_method", "plain"),
		"no method":              with("code_challenge_method", "\x00drop"),
		"response_type token":    with("response_type", "token"),
		"response_type id_token": with("response_type", "code id_token"),
	}
	cases["client twice"] = func() url.Values {
		q := with("client_id", "dashboard-backend")
		q.Add("client_id", "kanban-app")
		return q
	}()
	cases["redirect twice"] = func() url.Values {
		q := with("redirect_uri", dashCB)
		q.Add("redirect_uri", "https://evil.example/cb")
		return q
	}()
	for name, q := range cases {
		t.Run(name, func(t *testing.T) {
			pg := get(t, codeBrowser(t), r.ts.URL+"/authorize?"+q.Encode())
			if pg.status != 400 || pg.location != "" {
				t.Fatalf("%s = %d Location %q, want 400 and no redirect", name, pg.status, pg.location)
			}
			if strings.Contains(pg.body, `name="password"`) {
				t.Fatalf("%s: the login form was shown", name)
			}
		})
	}
}

func TestAuthorizeStateAt512Accepted(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	p := newPKCE(t)
	st := strings.Repeat("s", 512)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, st, p))
	codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, st)
}

func TestCodeUsedTwice(t *testing.T) {
	r := newCodeRig(t, nil)
	code, p := r.loginCode(t)
	bearer := r.fx.Bearer("dashboard-backend", serviceName)
	if st, out := r.token(t, bearer, code, dashCB, p.verifier); st != 200 {
		t.Fatalf("first = %d %v", st, out)
	}
	before := codesTotal.WithLabelValues("replayed").Value()
	st, out := r.token(t, bearer, code, dashCB, p.verifier)
	if st != 400 || out["error"] != "invalid_grant" || out["access_token"] != nil {
		t.Fatalf("second use = %d %v", st, out)
	}
	if got := codesTotal.WithLabelValues("replayed").Value(); got != before+1 {
		t.Fatalf("replayed counter %v → %v", before, got)
	}
}

func TestCodeExpiresAfter60s(t *testing.T) {
	r := newCodeRig(t, nil)
	code, p := r.loginCode(t)
	r.clock.Add(61 * time.Second)
	st, out := r.token(t, r.fx.Bearer("dashboard-backend", serviceName), code, dashCB, p.verifier)
	if st != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("after 61 s = %d %v", st, out)
	}
}

func TestCodeBoundToClientAndNotConsumedByOthers(t *testing.T) {
	r := newCodeRig(t, nil)
	code, p := r.loginCode(t)
	priv, kid, err := auth.LoadPrivateKey(filepath.Join(r.fx.Keys, "dashboard-backend.key"))
	if err != nil {
		t.Fatal(err)
	}
	old, err := auth.NewServiceTokenMinter("dashboard-backend", priv, kid, func() time.Time { return time.Now().Add(-time.Hour) })
	if err != nil {
		t.Fatal(err)
	}
	oldTok, err := old.AuthorizationHeader(serviceName)
	if err != nil {
		t.Fatal(err)
	}
	_, userOut := login(t, r.ts, `{"username":"dev","password":"`+mfaPassword+`"}`)
	userTok, _ := userOut["access_token"].(string)
	refusals := map[string]string{
		"no token":            "",
		"a user token":        "Bearer " + userTok,
		"another front":       r.fx.Bearer("kanban-app", serviceName),
		"an expired token":    oldTok,
		"an untrusted key":    r.fx.StrangerBearer("dashboard-backend", serviceName),
		"wrong audience":      r.fx.Bearer("dashboard-backend", "unheaded"),
		"not a bearer header": "Basic ZGFzaGJvYXJkLWJhY2tlbmQ6eA==",
	}
	for name, authz := range refusals {
		if st, out := r.token(t, authz, code, dashCB, p.verifier); st != 401 || out["access_token"] != nil {
			t.Fatalf("%s = %d %v, want 401", name, st, out)
		}
	}
	// None of them consumed it.
	if st, out := r.token(t, r.fx.Bearer("dashboard-backend", serviceName), code, dashCB, p.verifier); st != 200 {
		t.Fatalf("the right front after the refusals = %d %v", st, out)
	}
}

func TestCodeWrongVerifierConsumesIt(t *testing.T) {
	r := newCodeRig(t, nil)
	code, p := r.loginCode(t)
	bearer := r.fx.Bearer("dashboard-backend", serviceName)
	if st, out := r.token(t, bearer, code, dashCB, newPKCE(t).verifier); st != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier = %d %v", st, out)
	}
	if st, _ := r.token(t, bearer, code, dashCB, p.verifier); st != 400 {
		t.Fatalf("right verifier after a wrong one = %d, want 400 (one use)", st)
	}
}

func TestCodeVerifierRules(t *testing.T) {
	r := newCodeRig(t, nil)
	bearer := r.fx.Bearer("dashboard-backend", serviceName)
	for name, mut := range map[string]func(string) string{
		"42 characters":    func(v string) string { return v[:42] },
		"129 characters":   func(v string) string { return v + strings.Repeat("a", 129-len(v)) },
		"empty":            func(string) string { return "" },
		"bad character":    func(v string) string { return v[:42] + "+" },
		"the challenge":    func(string) string { return "" },
		"redirect differs": nil,
	} {
		t.Run(name, func(t *testing.T) {
			code, p := r.loginCode(t)
			v, redirect := p.verifier, dashCB
			switch {
			case mut == nil:
				redirect = dashCB + "/"
			case name == "the challenge":
				v = p.challenge
			default:
				v = mut(v)
			}
			if st, out := r.token(t, bearer, code, redirect, v); st != 400 || out["access_token"] != nil {
				t.Fatalf("%s = %d %v", name, st, out)
			}
		})
	}
}

func TestTokenRequestShape(t *testing.T) {
	r := newCodeRig(t, nil)
	code, p := r.loginCode(t)
	bearer := r.fx.Bearer("dashboard-backend", serviceName)
	form := url.Values{"grant_type": {"password"}, "code": {code}, "redirect_uri": {dashCB}, "code_verifier": {p.verifier}}
	if pg := postFormWith(t, &http.Client{}, r.ts.URL+"/token", bearer, form); pg.status != 400 || !strings.Contains(pg.body, "unsupported_grant_type") {
		t.Fatalf("grant_type password = %d %s", pg.status, pg.body)
	}
	req, _ := http.NewRequest(http.MethodPost, r.ts.URL+"/token", strings.NewReader(`{"code":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 && resp.StatusCode != 415 {
		t.Fatalf("JSON body = %d", resp.StatusCode)
	}
	if st, _ := r.token(t, bearer, code, dashCB, p.verifier); st != 200 {
		t.Fatalf("the code after malformed requests = %d", st)
	}
}

func TestAuthorizeLoginNeedsTheCSRFCookie(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	p := newPKCE(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "s", p))
	// Another browser (no cookie) posts the same form.
	if pg := r.password(t, codeBrowser(t), req, csrf, "dev", mfaPassword); pg.status != 400 || pg.location != "" {
		t.Fatalf("no cookie = %d %q", pg.status, pg.location)
	}
	// The right browser with a different csrf field.
	wrong := "x" + csrf[1:]
	if csrf[0] == 'x' { // the token can start with x: change it for sure
		wrong = "y" + csrf[1:]
	}
	if pg := r.password(t, c, req, wrong, "dev", mfaPassword); pg.status != 400 || pg.location != "" {
		t.Fatalf("wrong csrf field = %d %q", pg.status, pg.location)
	}
	// A cookie and field that match each other but not the request.
	c2 := codeBrowser(t)
	_, csrf2 := r.start(t, c2, authzQuery("dashboard-backend", dashCB, "s2", newPKCE(t)))
	if pg := r.password(t, c2, req, csrf2, "dev", mfaPassword); pg.status != 400 || pg.location != "" {
		t.Fatalf("another request's csrf = %d %q", pg.status, pg.location)
	}
	// The right browser still logs in.
	codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, "s")
}

func TestAuthorizeWrongPasswordShowsThePageAgain(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	p := newPKCE(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "s", p))
	pg := r.password(t, c, req, csrf, "dev", "wrong password here")
	if pg.status != 401 || pg.location != "" || !strings.Contains(pg.body, `name="password"`) {
		t.Fatalf("wrong password = %d %q", pg.status, pg.location)
	}
	if strings.Contains(pg.body, "wrong password here") {
		t.Fatal("the password was echoed into the page")
	}
	codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, "s")
}

func TestAuthorizeRequestIsOneUse(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	p := newPKCE(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "s", p))
	codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, "s")
	if pg := r.password(t, c, req, csrf, "dev", mfaPassword); pg.status != 400 || pg.location != "" {
		t.Fatalf("the same request again = %d %q", pg.status, pg.location)
	}
}

func TestPageTicketRefusedAtLoginMFA(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "s", newPKCE(t)))
	pg := r.password(t, c, req, csrf, "boss", mfaPassword)
	ticket, chal := keyStepData(t, pg.body)
	if st, out := r.second(t, ticket, assertionOf(r.k1, chal)); st != 401 || out["access_token"] != nil {
		t.Fatalf("a page ticket at /login/mfa = %d %v", st, out)
	}
}

func TestDiscoveryNamesTheCodeFlow(t *testing.T) {
	r := newCodeRig(t, nil)
	var d map[string]any
	getJSON(t, r.ts.URL+"/.well-known/openid-configuration", &d)
	if d["authorization_endpoint"] != r.ts.URL+"/authorize" || d["token_endpoint"] != r.ts.URL+"/token" {
		t.Fatalf("discovery %v", d)
	}
	for k, want := range map[string]string{"code_challenge_methods_supported": "S256", "response_types_supported": "code", "grant_types_supported": "authorization_code"} {
		l, _ := d[k].([]any)
		if len(l) != 1 || l[0] != want {
			t.Fatalf("%s = %v", k, d[k])
		}
	}
}

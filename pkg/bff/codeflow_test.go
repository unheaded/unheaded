// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
)

// S-FEDERATE Step 39: a front in code mode sends the browser to the
// issuer's /authorize and comes back through /auth/callback with a session.

const frontCB = "https://front.example.org/auth/callback"

type codeApp struct {
	*app
	cf *bfftest.CodeFlow
}

func newCodeApp(t *testing.T, mod func(*bff.Config)) *codeApp {
	t.Helper()
	fx := authtest.New(t, "unheaded-auth", svc, "kanban-app")
	is := bfftest.NewIssuer(t, "unheaded", svc)
	cf := is.EnableCodeFlow(t, fx.Trust, svc, "kanban-app")
	cf.AllowRedirect(frontCB)
	clk := &clock{t: time.Now()}
	cfg := bff.Config{ServiceName: svc, IssuerURL: is.URL, Now: clk.Now, Flow: bff.FlowCode, RedirectURI: frontCB, Minter: fx.Minter(svc)}
	if mod != nil {
		mod(&cfg)
	}
	b, err := bff.New(cfg)
	if err != nil {
		t.Fatalf("bff.New: %v", err)
	}
	t.Cleanup(b.Close)
	mux := http.NewServeMux()
	mux.Handle("/auth/", b.Handler())
	chain, err := auth.NewServiceChain(auth.ServiceAuthConfig{Enabled: true, ServiceName: svc},
		auth.ServiceRoutes{OpenPaths: []string{"/auth"}, Authenticators: []auth.Authenticator{b.Authenticator()}})
	if err != nil {
		t.Fatal(err)
	}
	return &codeApp{app: &app{t: t, is: is, b: b, h: chain(mux), clk: clk}, cf: cf}
}

func cookieNamed(rec *httptest.ResponseRecorder, prefix string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if strings.Contains(c.Name, prefix) {
			return c
		}
	}
	return nil
}

// start is GET /auth/start?return=ret; it returns the state cookie and the
// issuer's /authorize URL.
func (a *codeApp) start(ret string) (*http.Cookie, *url.URL) {
	a.t.Helper()
	rec := a.do("GET", "/auth/start?return="+url.QueryEscape(ret), "")
	if rec.Code != http.StatusSeeOther {
		a.t.Fatalf("/auth/start = %d %s", rec.Code, rec.Body.String())
	}
	ck := cookieNamed(rec, "unheaded_login_")
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode || ck.MaxAge != 600 || ck.Path != "/" {
		a.t.Fatalf("state cookie %+v", ck)
	}
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		a.t.Fatal(err)
	}
	return ck, u
}

// atIssuer follows the browser to the issuer and returns the callback query.
func (a *codeApp) atIssuer(authz *url.URL) url.Values {
	a.t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(authz.String())
	if err != nil {
		a.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		a.t.Fatalf("issuer /authorize = %d", resp.StatusCode)
	}
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		a.t.Fatal(err)
	}
	if back.Scheme+"://"+back.Host+back.Path != frontCB {
		a.t.Fatalf("issuer sent the browser to %q", back)
	}
	return back.Query()
}

func (a *codeApp) callback(q url.Values, ck *http.Cookie) *httptest.ResponseRecorder {
	a.t.Helper()
	opts := []reqOpt{}
	if ck != nil {
		opts = append(opts, withCookie(ck))
	}
	return a.do("GET", "/auth/callback?"+q.Encode(), "", opts...)
}

func (a *codeApp) loginTo(ret string) *httptest.ResponseRecorder {
	a.t.Helper()
	ck, authz := a.start(ret)
	return a.callback(a.atIssuer(authz), ck)
}

func TestCodeFlowLogin(t *testing.T) {
	a := newCodeApp(t, nil)
	a.is.AddKeyUser(t, "boss", "admin")
	a.cf.LogIn("boss", "pwd", "hwk")
	ck, authz := a.start("/board?x=1")
	q := authz.Query()
	if authz.Scheme+"://"+authz.Host+authz.Path != a.is.URL+"/authorize" {
		t.Fatalf("sent to %q", authz)
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"client_id", "code_challenge", "code_challenge_method", "redirect_uri", "response_type", "scope", "state"}
	if !slices.Equal(keys, want) {
		t.Fatalf("authorize query keys %v, want %v", keys, want)
	}
	if q.Get("client_id") != svc || q.Get("redirect_uri") != frontCB || q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 || len(q.Get("state")) < 43 {
		t.Fatalf("authorize query %v", q)
	}
	if strings.Contains(ck.Value, q.Get("state")) {
		t.Fatal("the state cookie holds the state itself, not a handle")
	}
	rec := a.callback(a.atIssuer(authz), ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/board?x=1" {
		t.Fatalf("callback = %d to %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	sess := cookieNamed(rec, "unheaded_session_")
	if sess == nil || sess.Value == "" {
		t.Fatalf("no session cookie: %v", rec.Result().Cookies())
	}
	if c := cookieNamed(rec, "unheaded_login_"); c == nil || c.MaxAge >= 0 {
		t.Fatalf("the state cookie was not cleared: %+v", c)
	}
	me := a.do("GET", "/auth/me", "", withCookie(sess))
	if me.Code != 200 || !strings.Contains(me.Body.String(), `"amr":["pwd","hwk"]`) || !strings.Contains(me.Body.String(), `"sub":"boss"`) {
		t.Fatalf("/auth/me = %d %s", me.Code, me.Body.String())
	}
	if a.cf.Redeems.Load() != 1 {
		t.Fatalf("redeems = %d", a.cf.Redeems.Load())
	}
}

func TestCodeFlowRefusals(t *testing.T) {
	a := newCodeApp(t, nil)
	a.is.AddUser(t, "dev", "operator")
	a.cf.LogIn("dev")

	noSession := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusBadRequest || cookieNamed(rec, "unheaded_session_") != nil || rec.Header().Get("Location") != "" {
			t.Fatalf("%s = %d Location %q cookies %v", name, rec.Code, rec.Header().Get("Location"), rec.Result().Cookies())
		}
	}

	// Another browser's state.
	ckA, authzA := a.start("/")
	ckB, _ := a.start("/")
	qA := a.atIssuer(authzA)
	noSession("another browser's cookie", a.callback(qA, ckB))
	noSession("no cookie", a.callback(qA, nil))
	// B's refused attempt spent B's state, not A's: A's own browser
	// still finishes its login.
	if rec := a.callback(qA, ckA); rec.Code != http.StatusSeeOther {
		t.Fatalf("A's own callback after B's refused one = %d", rec.Code)
	}

	// Reused.
	ck, authz := a.start("/")
	q := a.atIssuer(authz)
	if rec := a.callback(q, ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("first callback = %d", rec.Code)
	}
	noSession("reused", a.callback(q, ck))

	// Expired.
	ck, authz = a.start("/")
	q = a.atIssuer(authz)
	a.clk.Advance(11 * time.Minute)
	noSession("expired", a.callback(q, ck))

	// The issuer said no.
	a.cf.Fail("access_denied")
	ck, authz = a.start("/")
	noSession("error=", a.callback(a.atIssuer(authz), ck))
	a.cf.Fail("")

	// A state that does not match this browser's.
	ck, authz = a.start("/")
	q = a.atIssuer(authz)
	q.Set("state", q.Get("state")+"x")
	noSession("wrong state", a.callback(q, ck))

	// A code that is not redeemable.
	ck, authz = a.start("/")
	q = a.atIssuer(authz)
	q.Set("code", "not-a-code")
	if rec := a.callback(q, ck); rec.Code == http.StatusSeeOther || cookieNamed(rec, "unheaded_session_") != nil {
		t.Fatalf("a bad code = %d", rec.Code)
	}
}

func TestCodeFlowReturnPath(t *testing.T) {
	a := newCodeApp(t, nil)
	a.is.AddUser(t, "dev", "operator")
	a.cf.LogIn("dev")
	for ret, want := range map[string]string{
		"/board":   "/board",
		"/a/b?c=d": "/a/b?c=d",
		// A link to one item comes back with its fragment (auth.js sends
		// it; no server ever sees a fragment otherwise).
		"/#item=pkg%3Agolang%2Fx%40v1": "/#item=pkg%3Agolang%2Fx%40v1",
		"/x?y=1#item=abc":              "/x?y=1#item=abc",
		// A fragment names no origin, whatever it holds (http.Redirect
		// cleans the slashes on the way).
		"/#//evil.example":              "/#/evil.example",
		"":                              "/",
		"https://evil.example/x":        "/",
		"http://evil.example":           "/",
		"//evil.example/x":              "/",
		"/\\evil.example":               "/",
		"\\\\evil.example":              "/",
		"javascript:alert(1)":           "/",
		"/ok\r\nSet-Cookie: x=1":        "/",
		"/%0d%0aSet-Cookie:x":           "/%0d%0aSet-Cookie:x",
		"board":                         "/",
		"/" + strings.Repeat("a", 2100): "/",
	} {
		if got := a.loginTo(ret).Header().Get("Location"); got != want {
			t.Errorf("return %q → %q, want %q", ret, got, want)
		}
	}
}

func TestCodeModeClosesThePasswordPath(t *testing.T) {
	a := newCodeApp(t, nil)
	pw := a.is.AddUser(t, "dev", "operator")
	if rec := a.do("POST", "/auth/login", `{"username":"dev","password":"`+pw+`"}`, withXRW()); rec.Code != http.StatusNotFound {
		t.Fatalf("POST /auth/login in code mode = %d", rec.Code)
	}
	if rec := a.do("POST", "/auth/mfa", `{}`, withXRW()); rec.Code != http.StatusNotFound {
		t.Fatalf("POST /auth/mfa in code mode = %d", rec.Code)
	}
	if a.is.Logins.Load() != 0 {
		t.Fatal("the password reached the issuer")
	}
	me := a.do("GET", "/auth/me", "")
	if me.Code != http.StatusUnauthorized || !strings.Contains(me.Body.String(), `"login":"code"`) {
		t.Fatalf("/auth/me without a session = %d %s", me.Code, me.Body.String())
	}
}

func TestPasswordModeHasNoCodeRoutes(t *testing.T) {
	a := newApp(t, nil)
	for _, p := range []string{"/auth/start", "/auth/callback?code=x&state=y"} {
		if rec := a.do("GET", p, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("%s in password mode = %d", p, rec.Code)
		}
	}
	if me := a.do("GET", "/auth/me", ""); strings.Contains(me.Body.String(), "login") {
		t.Fatalf("/auth/me in password mode says %s", me.Body.String())
	}
}

func TestCodeFlowConfigRefused(t *testing.T) {
	fx := authtest.New(t, "unheaded-auth", svc)
	is := bfftest.NewIssuer(t, "unheaded", svc)
	plain := bfftest.NewIssuer(t, "unheaded", svc) // no code flow in its discovery
	is.EnableCodeFlow(t, fx.Trust, svc)
	good := bff.Config{ServiceName: svc, IssuerURL: is.URL, Flow: bff.FlowCode, RedirectURI: frontCB, Minter: fx.Minter(svc)}
	for name, mod := range map[string]func(*bff.Config){
		"unknown flow":            func(c *bff.Config) { c.Flow = "implicit" },
		"no redirect URI":         func(c *bff.Config) { c.RedirectURI = "" },
		"http redirect URI":       func(c *bff.Config) { c.RedirectURI = "http://front.example.org/auth/callback" },
		"relative redirect":       func(c *bff.Config) { c.RedirectURI = "/auth/callback" },
		"fragment":                func(c *bff.Config) { c.RedirectURI = frontCB + "#x" },
		"no service key":          func(c *bff.Config) { c.Minter = nil },
		"issuer without the flow": func(c *bff.Config) { c.IssuerURL = plain.URL },
	} {
		c := good
		mod(&c)
		if b, err := bff.New(c); err == nil {
			b.Close()
			t.Errorf("%s: accepted", name)
		}
	}
	if b, err := bff.New(good); err != nil {
		t.Fatalf("good config: %v", err)
	} else {
		b.Close()
	}
	t.Setenv("AUTH_BFF_FLOW", "nonsense")
	if b, err := bff.New(bff.ConfigFromEnv(svc)); err == nil {
		b.Close()
		t.Fatal("AUTH_BFF_FLOW=nonsense accepted")
	}
}

// No code, state or verifier in the log; the verifier never in a URL.
func TestCodeFlowLogsNoSecrets(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	a := newCodeApp(t, nil)
	a.is.AddUser(t, "dev", "operator")
	a.cf.LogIn("dev")
	ck, authz := a.start("/")
	q := a.atIssuer(authz)
	rec := a.callback(q, ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("callback = %d", rec.Code)
	}
	_ = a.callback(q, ck) // refused: logged
	for name, s := range map[string]string{"code": q.Get("code"), "state": q.Get("state"), "handle": ck.Value} {
		if strings.Contains(buf.String(), s) {
			t.Fatalf("the %s is in the log", name)
		}
	}
	if strings.Contains(rec.Header().Get("Location"), "verifier") || strings.Contains(authz.String(), "verifier") {
		t.Fatal("a verifier in a URL")
	}
}

// The four fronts build their Config with ConfigFromEnv: in code mode it
// reads the redirect URI and this front's service key from the environment.
func TestCodeFlowFromEnv(t *testing.T) {
	fx := authtest.New(t, "unheaded-auth", svc)
	is := bfftest.NewIssuer(t, "unheaded", svc)
	cf := is.EnableCodeFlow(t, fx.Trust, svc)
	cf.AllowRedirect(frontCB)
	is.AddUser(t, "dev", "operator")
	cf.LogIn("dev")
	t.Setenv("AUTH_ISSUER_URL", is.URL)
	t.Setenv("AUTH_BFF_FLOW", "code")
	t.Setenv("AUTH_BFF_REDIRECT_URI", frontCB)
	t.Setenv("AUTH_KEY_FILE", fx.Config(svc).KeyFile)
	b, err := bff.New(bff.ConfigFromEnv(svc))
	if err != nil {
		t.Fatalf("code mode from the environment: %v", err)
	}
	t.Cleanup(b.Close)
	rec := httptest.NewRecorder()
	b.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/auth/start?return=/x", nil))
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), is.URL+"/authorize?") {
		t.Fatalf("/auth/start = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	t.Setenv("AUTH_KEY_FILE", t.TempDir()+"/missing.key")
	if b2, err := bff.New(bff.ConfigFromEnv(svc)); err == nil {
		b2.Close()
		t.Fatal("code mode without a readable service key started")
	}
}

// Review F1: one client cannot evict another browser's login in progress.
func TestCodeFlowStartFloodSparesOthers(t *testing.T) {
	a := newCodeApp(t, nil)
	a.is.AddUser(t, "dev", "operator")
	a.cf.LogIn("dev")
	ck, authz := a.start("/") // the victim, from the default test address
	refused := 0
	for i := 0; i < 100; i++ {
		if rec := a.do("GET", "/auth/start?return=/", "", fromAddr("203.0.113.9:1234")); rec.Code == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused == 0 {
		t.Fatal("100 starts from one client: none refused")
	}
	if rec := a.callback(a.atIssuer(authz), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the victim's callback after the flood = %d", rec.Code)
	}
}

// A link checker asks with HEAD: no login is begun for it, and it takes
// nothing of what the people behind its address may have open.
func TestCodeFlow_AHeadBeginsNoLogin(t *testing.T) {
	a := newCodeApp(t, nil)
	for range 50 {
		rec := a.do(http.MethodHead, "/auth/start?return=/board", "")
		if rec.Code != http.StatusOK || len(rec.Result().Cookies()) != 0 || rec.Header().Get("Location") != "" {
			t.Fatalf("HEAD /auth/start: %d, cookies %v, Location %q", rec.Code, rec.Result().Cookies(), rec.Header().Get("Location"))
		}
	}
	a.start("/board")
}

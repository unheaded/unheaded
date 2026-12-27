// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
	"unheaded/pkg/bff/sessions"
)

// answers stands before the real transport and gives a set answer for a
// path of the issuer: what a broken or hostile issuer would say.
type answers map[string]answer

type answer struct {
	status int
	header map[string]string
	body   string
}

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) {
	an, ok := a[r.URL.Path]
	if !ok {
		return http.DefaultTransport.RoundTrip(r)
	}
	h := http.Header{"Content-Type": {"application/json"}}
	for k, v := range an.header {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: an.status, Header: h, Body: io.NopCloser(strings.NewReader(an.body)), Request: r}, nil
}

func (a answers) client() *http.Client { return &http.Client{Transport: a} }

func hasSession(rec *httptest.ResponseRecorder) bool {
	c := cookieNamed(rec, "unheaded_session_")
	return c != nil && !strings.HasSuffix(c.Name, "-mfa") && c.Value != ""
}

// Every method that changes something needs X-Requested-With, in both modes.
func TestCSRF_EveryChangingMethodNeedsTheHeader(t *testing.T) {
	for mode, a := range map[string]*app{"token-bound": newApp(t, nil), "server-side": serverApp(t, sessions.NewMem(), nil)} {
		c := a.login("dev", "operator")
		for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			if code := a.do(m, "/api/v1/thing", "", withCookie(c)).Code; code != http.StatusForbidden {
				t.Errorf("%s: %s by cookie alone: %d, want 403", mode, m, code)
			}
			if code := a.do(m, "/api/v1/thing", "", withCookie(c), withXRW()).Code; code != http.StatusOK {
				t.Errorf("%s: %s with the header: %d, want 200", mode, m, code)
			}
		}
	}
}

func TestLogout_OnlyByPost(t *testing.T) {
	a := newApp(t, nil)
	c := a.login("dev", "operator")
	if code := a.do(http.MethodGet, "/auth/logout", "", withCookie(c), withXRW()).Code; code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /auth/logout: %d, want 405", code)
	}
	if code := a.get(c); code != http.StatusOK {
		t.Fatalf("the session after a GET of /auth/logout: %d", code)
	}
}

// An issuer's 200 is not a login: the token in it has to be a bearer token
// that verifies for this front.
func TestLogin_AnIssuerAnswerWithoutAGoodTokenIsNoSession(t *testing.T) {
	is := bfftest.NewIssuer(t, "sword", svc)
	is.AddUser(t, "dev", "operator")
	tok := func(aud, typ string) string {
		b, err := json.Marshal(map[string]string{"access_token": is.Token(t, "dev", aud, time.Minute, "operator"), "token_type": typ})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"a good one":          {tok(svc, "Bearer"), http.StatusOK},
		"no token":            {`{"token_type":"Bearer"}`, http.StatusBadGateway},
		"no JSON":             {`<html>`, http.StatusBadGateway},
		"another type":        {tok(svc, "mac"), http.StatusBadGateway},
		"another audience":    {tok("sword", "Bearer"), http.StatusBadGateway},
		"a token of nobody's": {`{"token_type":"Bearer","access_token":"a.b.c"}`, http.StatusBadGateway},
	} {
		for _, store := range []string{"", bff.SessionStoreDevMemory} {
			b, err := bff.New(bff.Config{ServiceName: svc, IssuerURL: is.URL, SessionStore: store,
				HTTPClient: answers{"/login": {status: http.StatusOK, body: tc.body}}.client()})
			if err != nil {
				t.Fatal(err)
			}
			a := &app{t: t, h: b.Handler()}
			rec := a.do(http.MethodPost, "/auth/login", loginBody("dev", "x"), withXRW())
			b.Close()
			if rec.Code != tc.want || hasSession(rec) != (tc.want == http.StatusOK) {
				t.Errorf("%s, store %q: %d, session cookie %v; want %d", name, store, rec.Code, hasSession(rec), tc.want)
			}
		}
	}
}

// The login carries a password: a redirect from the issuer is not followed.
func TestLogin_ThePasswordFollowsNoRedirect(t *testing.T) {
	var reached atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	t.Cleanup(other.Close)
	a := newApp(t, func(c *bff.Config) {
		c.HTTPClient = answers{"/login": {status: http.StatusTemporaryRedirect, header: map[string]string{"Location": other.URL + "/take"}}}.client()
	})
	if code := a.do(http.MethodPost, "/auth/login", loginBody("dev", "x"), withXRW()).Code; code != http.StatusBadGateway {
		t.Errorf("an issuer that redirects /login: %d, want 502", code)
	}
	if reached.Load() != 0 {
		t.Fatal("the password was sent to where the issuer's redirect points")
	}
}

func TestLogin_OneJSONDocumentAndTheIssuersRetryAfter(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddUser(t, "dev", "operator")
	if code := a.do(http.MethodPost, "/auth/login", loginBody("dev", pw)+"{}", withXRW()).Code; code != http.StatusBadRequest || a.is.Logins.Load() != 0 {
		t.Errorf("two documents in one login: %d, %d reached the issuer", code, a.is.Logins.Load())
	}
	b := newApp(t, func(c *bff.Config) {
		c.HTTPClient = answers{"/login": {status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "17"}}}.client()
	})
	rec := b.do(http.MethodPost, "/auth/login", loginBody("dev", pw), withXRW())
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "17" {
		t.Errorf("the issuer's lockout: %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

// A session ends at its own end by the front's clock, whatever the store
// still gives out and however long the token verifies.
func TestSession_EndsByTheFrontsClockWhateverTheStoreSays(t *testing.T) {
	a := newApp(t, func(c *bff.Config) { c.Store = bff.NewMemStore(0, time.Now) })
	c := a.login("dev", "operator")
	a.clk.Advance(a.is.Lifetime - time.Second)
	if code := a.get(c); code != http.StatusOK {
		t.Fatalf("a second before its end: %d", code)
	}
	a.clk.Advance(time.Second)
	if code := a.get(c); code != http.StatusUnauthorized {
		t.Fatalf("at its end: %d, want 401", code)
	}
}

func TestMemStore_GivesOutNothingExpiredAndNoSharedRoles(t *testing.T) {
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	s := bff.NewMemStore(1, clk.Now)
	put := func(k string) error {
		return s.Put(t.Context(), k, bff.Session{Roles: []string{"viewer"}, Expires: clk.Now().Add(time.Minute)})
	}
	if err := put("a"); err != nil {
		t.Fatal(err)
	}
	got, ok, _ := s.Get(t.Context(), "a")
	if !ok {
		t.Fatal("a live session is not there")
	}
	got.Roles[0] = "admin"
	if again, _, _ := s.Get(t.Context(), "a"); again.Roles[0] != "viewer" {
		t.Error("a caller's change reached the stored session")
	}
	if err := put("b"); err == nil {
		t.Error("a full store took one more")
	}
	clk.Advance(time.Minute)
	if err := put("b"); err != nil {
		t.Errorf("a store full of expired sessions: %v", err)
	}
	clk.Advance(time.Minute)
	if _, ok, _ := s.Get(t.Context(), "b"); ok {
		t.Error("an expired session was given out")
	}
}

func enrolBody(pw string, assertion string) string {
	m := map[string]any{"password": pw}
	if assertion != "" {
		m["assertions"] = []map[string]string{{"id": "a2V5", "client_data_json": assertion, "authenticator_data": "YWQ", "signature": "c2ln"}}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

const finishKey = `{"name":"k1","client_data_json":"Y2Q","attestation_object":"YXR0"}`

// keyApp is an app with boss, who has a security key, logged in.
func keyApp(t *testing.T) (a *app, pw string, sc *http.Cookie, first func() *http.Cookie) {
	t.Helper()
	a = newApp(t, nil)
	pw = a.is.AddKeyUser(t, "boss", "admin")
	first = func() *http.Cookie {
		t.Helper()
		return pendingCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW()))
	}
	sc = sessionCookie(t, a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(first())))
	return a, pw, sc, first
}

func TestPending_RunsOut(t *testing.T) {
	a, _, _, first := keyApp(t)
	for _, tc := range []struct {
		wait time.Duration
		want int
	}{{2 * time.Minute, http.StatusOK}, {2*time.Minute + time.Second, http.StatusUnauthorized}} {
		pc := first()
		a.clk.Advance(tc.wait)
		if code := a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc)).Code; code != tc.want {
			t.Errorf("a key step %v after the password: %d, want %d", tc.wait, code, tc.want)
		}
	}
}

// A half-done step finishes only as what it was started for: an enrolment's
// touch is no login, a login's ticket enrols no key.
func TestPending_IsGoodForItsOwnStepOnly(t *testing.T) {
	a, pw, sc, first := keyApp(t)
	begin := func() *http.Cookie {
		t.Helper()
		return pendingCookie(t, a.do(http.MethodPost, "/auth/keys/begin", enrolBody(pw, ""), withXRW(), withCookie(sc)))
	}
	touched := func() *http.Cookie {
		t.Helper()
		return pendingCookie(t, a.do(http.MethodPost, "/auth/keys/touch", enrolBody(pw, bfftest.GoodAssertion), withXRW(), withCookie(sc), withCookie(begin())))
	}
	bodies := map[string]string{"/auth/mfa": assertionsBody(bfftest.GoodAssertion), "/auth/keys/touch": enrolBody(pw, bfftest.GoodAssertion), "/auth/keys/finish": finishKey}
	for own, start := range map[string]func() *http.Cookie{"/auth/mfa": first, "/auth/keys/touch": begin, "/auth/keys/finish": touched} {
		for path, body := range bodies {
			pc := start()
			before := a.is.MFALogins.Load() + a.is.Enrols.Load()
			rec := a.do(http.MethodPost, path, body, withXRW(), withCookie(sc), withCookie(pc))
			asked := a.is.MFALogins.Load()+a.is.Enrols.Load() != before
			if path == own && rec.Code != http.StatusOK || path != own && (rec.Code != http.StatusUnauthorized || asked) {
				t.Errorf("the step of %s at %s: %d %s, issuer asked %v", own, path, rec.Code, rec.Body, asked)
			}
			a.clk.Advance(11 * time.Minute) // past the budgets
			sc = sessionCookie(t, a.do(http.MethodPost, "/auth/mfa", bodies["/auth/mfa"], withXRW(), withCookie(first())))
		}
	}
}

func TestKeys_EveryStepNeedsTheHeaderAndAPost(t *testing.T) {
	a, pw, sc, _ := keyApp(t)
	pc := pendingCookie(t, a.do(http.MethodPost, "/auth/keys/begin", enrolBody(pw, ""), withXRW(), withCookie(sc)))
	for _, step := range []struct{ path, body string }{
		{"/auth/keys/touch", enrolBody(pw, bfftest.GoodAssertion)},
		{"/auth/keys/finish", finishKey},
	} {
		if code := a.do(http.MethodPost, step.path, step.body, withCookie(sc), withCookie(pc)).Code; code != http.StatusForbidden {
			t.Fatalf("%s without X-Requested-With: %d, want 403", step.path, code)
		}
		if code := a.do(http.MethodGet, step.path, step.body, withXRW(), withCookie(sc), withCookie(pc)).Code; code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s: %d, want 405", step.path, code)
		}
		// Neither spent the step.
		rec := a.do(http.MethodPost, step.path, step.body, withXRW(), withCookie(sc), withCookie(pc))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step.path, rec.Code, rec.Body)
		}
		if step.path == "/auth/keys/touch" {
			pc = pendingCookie(t, rec)
		}
	}
}

func TestMFA_TakesAssertionsAndNothingElse(t *testing.T) {
	a, pw, _, first := keyApp(t)
	before := a.is.MFALogins.Load()
	for name, body := range map[string]string{
		"a password beside them": enrolBody(pw, bfftest.GoodAssertion),
		"none":                   `{"assertions":[]}`,
		"two documents":          assertionsBody(bfftest.GoodAssertion) + "{}",
	} {
		if rec := a.do(http.MethodPost, "/auth/mfa", body, withXRW(), withCookie(first())); rec.Code != http.StatusBadRequest || hasSession(rec) {
			t.Errorf("%s: %d", name, rec.Code)
		}
		a.clk.Advance(11 * time.Minute) // past the budgets
	}
	if a.is.MFALogins.Load() != before {
		t.Error("a malformed key step reached the issuer")
	}
}

// The password asked for before an enrolment is one more place to guess it:
// it spends the login's budget, and only a wrong password does.
func TestKeys_BeginSpendsTheLoginBudget(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddUser(t, "dev", "operator")
	sc := sessionCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("dev", pw), withXRW()))
	perUser, perClient := a.b.LoginFailureBudgets()
	begin := func(pw string) int {
		return a.do(http.MethodPost, "/auth/keys/begin", enrolBody(pw, ""), withXRW(), withCookie(sc)).Code
	}
	a.is.ForceStatus.Store(http.StatusInternalServerError)
	for range perClient + 1 {
		if code := begin(pw); code != http.StatusBadGateway {
			t.Fatalf("an issuer that is broken: %d, want 502 each time", code)
		}
	}
	a.is.ForceStatus.Store(0)
	for range perUser {
		if code := begin("wrong"); code != http.StatusUnauthorized {
			t.Fatalf("a wrong password: %d, want 401", code)
		}
	}
	if n := a.is.Enrols.Load(); n != 0 {
		t.Fatalf("%d enrolments begun with a wrong password", n)
	}
	asked := a.is.Logins.Load()
	if code := begin(pw); code != http.StatusTooManyRequests || a.is.Logins.Load() != asked {
		t.Fatalf("after %d wrong passwords: %d, want 429 with the issuer not asked", perUser, code)
	}
	if code := a.do(http.MethodPost, "/auth/login", loginBody("dev", pw), withXRW()).Code; code != http.StatusTooManyRequests {
		t.Fatalf("the login after them: %d, want 429: one budget", code)
	}
}

// What the issuer refuses at the last step is not reported as done.
func TestKeys_ARefusedSecondStepIsARefusal(t *testing.T) {
	refuse := answers{}
	a := newApp(t, func(c *bff.Config) { c.HTTPClient = refuse.client() })
	pw := a.is.AddUser(t, "dev", "operator")
	sc := sessionCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("dev", pw), withXRW()))
	pc := pendingCookie(t, a.do(http.MethodPost, "/auth/keys/begin", enrolBody(pw, ""), withXRW(), withCookie(sc)))
	refuse["/mfa/enrol/finish"] = answer{status: http.StatusUnauthorized, body: `{"error":"enrol_refused"}`}
	if rec := a.do(http.MethodPost, "/auth/keys/finish", finishKey, withXRW(), withCookie(sc), withCookie(pc)); rec.Code != http.StatusUnauthorized {
		t.Errorf("a registration the issuer refused: %d %s", rec.Code, rec.Body)
	}

	bpw := a.is.AddKeyUser(t, "boss", "admin")
	pc = pendingCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("boss", bpw), withXRW()))
	refuse["/login/mfa"] = answer{status: http.StatusOK, body: `{}`}
	if rec := a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc)); rec.Code != http.StatusUnauthorized || hasSession(rec) {
		t.Errorf("a key step answered without a token: %d %s", rec.Code, rec.Body)
	}
}

// Only a login through a front speaks for a person: an API key's owner is
// not passed on as one, and a planted name does not go through.
func TestAuthorizeOutgoing_OnlyASessionIsAPerson(t *testing.T) {
	m := authtest.New(t, "sword", svc).Minter(svc)
	keys, err := auth.NewAPIKeyAuthenticator(auth.APIKeyConfig{Keys: []string{"k1"}})
	if err != nil {
		t.Fatal(err)
	}
	var in *http.Request
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", "k1")
	auth.Middleware(keys)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { in = r })).ServeHTTP(httptest.NewRecorder(), req)
	if in == nil || auth.IdentityFromContext(in.Context()) == nil {
		t.Fatal("no identity from the API key")
	}
	out := httptest.NewRequest(http.MethodGet, "http://sword:19011/", nil)
	out.Header.Set(bff.HeaderOnBehalfOf, "admin")
	if err := bff.AuthorizeOutgoing(out, in, m, "sword"); err != nil {
		t.Fatal(err)
	}
	if got := out.Header.Values(bff.HeaderOnBehalfOf); len(got) != 0 {
		t.Fatalf("%s = %q for an API key's request", bff.HeaderOnBehalfOf, got)
	}
}

func TestNew_ServiceNameIsAnIdentityName(t *testing.T) {
	for _, name := range []string{"", "a/b", "Dashboard", "a b"} {
		if b, err := bff.New(bff.Config{ServiceName: name, IssuerURL: "https://auth.example"}); err == nil {
			b.Close()
			t.Errorf("service name %q accepted", name)
		}
	}
}

// ---- the code flow ----

func TestCodeFlow_CallbackTakesOneStateAndOneCode(t *testing.T) {
	a := newCodeApp(t, nil)
	a.is.AddUser(t, "dev", "operator")
	a.cf.LogIn("dev")
	for _, k := range []string{"state", "code"} {
		ck, authz := a.start("/")
		q := a.atIssuer(authz)
		q.Add(k, "second")
		if rec := a.callback(q, ck); rec.Code != http.StatusBadRequest || hasSession(rec) {
			t.Errorf("two %ss: %d", k, rec.Code)
		}
	}
	if n := a.cf.Redeems.Load(); n != 0 {
		t.Errorf("%d codes redeemed", n)
	}
}

func TestCodeFlow_Methods(t *testing.T) {
	a := newCodeApp(t, nil)
	a.is.AddUser(t, "dev", "operator")
	a.cf.LogIn("dev")
	if code := a.do(http.MethodPost, "/auth/start", "", withXRW()).Code; code != http.StatusMethodNotAllowed {
		t.Errorf("POST /auth/start: %d", code)
	}
	ck, authz := a.start("/")
	q := a.atIssuer(authz)
	if rec := a.do(http.MethodPost, "/auth/callback?"+q.Encode(), "", withXRW(), withCookie(ck)); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /auth/callback: %d", rec.Code)
	}
	if rec := a.callback(q, ck); rec.Code != http.StatusSeeOther {
		t.Errorf("the callback after a refused POST: %d", rec.Code)
	}
}

// A redeemed code whose token does not verify is no login, and the browser
// is not sent on as if it were.
func TestCodeFlow_ATokenThatDoesNotVerifyIsNoLogin(t *testing.T) {
	set := answers{}
	a := newCodeApp(t, func(c *bff.Config) { c.HTTPClient = set.client() })
	a.is.AddUser(t, "dev", "operator")
	a.cf.LogIn("dev")
	set["/token"] = answer{status: http.StatusOK, body: `{"token_type":"Bearer","access_token":"` + a.is.Token(t, "dev", "unheaded", time.Minute, "admin") + `"}`}
	if rec := a.loginTo("/board"); rec.Code != http.StatusBadGateway || hasSession(rec) || rec.Header().Get("Location") != "" {
		t.Fatalf("another audience's token: %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
}

// The code and this front's service token go where discovery says: only to
// the configured issuer's own origin.
func TestCodeFlow_DiscoveryNamesTheIssuerAndItsOrigin(t *testing.T) {
	const iss = "https://auth.example"
	m := authtest.New(t, "unheaded-auth", svc).Minter(svc)
	try := func(issuer, authorize, token, redirect string) error {
		body, err := json.Marshal(map[string]string{"issuer": issuer, "authorization_endpoint": authorize, "token_endpoint": token})
		if err != nil {
			t.Fatal(err)
		}
		b, err := bff.New(bff.Config{ServiceName: svc, IssuerURL: iss, Flow: bff.FlowCode, RedirectURI: redirect, Minter: m,
			HTTPClient: answers{"/.well-known/openid-configuration": {status: http.StatusOK, body: string(body)}}.client()})
		if err == nil {
			b.Close()
		}
		return err
	}
	if err := try(iss, iss+"/authorize", iss+"/token", frontCB); err != nil {
		t.Fatalf("a good document: %v", err)
	}
	for name, d := range map[string][4]string{
		"another issuer":              {"https://evil.example", iss + "/authorize", iss + "/token", frontCB},
		"token on another host":       {iss, iss + "/authorize", "https://evil.example/token", frontCB},
		"token on plain http":         {iss, iss + "/authorize", "http://auth.example/token", frontCB},
		"token on another port":       {iss, iss + "/authorize", iss + ":8443/token", frontCB},
		"authorize on another host":   {iss, "https://evil.example/authorize", iss + "/token", frontCB},
		"authorize with a query":      {iss, iss + "/authorize?state=x", iss + "/token", frontCB},
		"credentials in the endpoint": {iss, "https://a:b@auth.example/authorize", iss + "/token", frontCB},
		"credentials in the callback": {iss, iss + "/authorize", iss + "/token", "https://a:b@front.example.org/auth/callback"},
	} {
		if try(d[0], d[1], d[2], d[3]) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// ---- server-side sessions ----

func TestServerSession_ASubjectTheStoreCannotHoldIsRefused(t *testing.T) {
	a := serverApp(t, sessions.NewMem(), nil)
	pw := a.is.AddUser(t, "dev\nadmin", "operator")
	rec := a.do(http.MethodPost, "/auth/login", loginBody("dev\nadmin", pw), withXRW())
	if rec.Code != http.StatusBadGateway || hasSession(rec) {
		t.Fatalf("a subject of two lines: %d %s", rec.Code, rec.Body)
	}
}

// Near its maximum age a session says it ends there, not one idle time on.
func TestServerSession_MeNeverPromisesPastTheMaximumAge(t *testing.T) {
	a := serverApp(t, sessions.NewMem(), func(c *bff.Config) { c.SessionIdle, c.SessionMaxAge = 2*time.Minute, 3*time.Minute })
	c := a.login("dev", "operator")
	a.clk.Advance(100 * time.Second)
	var me struct {
		Expires  time.Time `json:"expires_at"`
		Absolute time.Time `json:"absolute_expires_at"`
	}
	if err := json.Unmarshal(a.do(http.MethodGet, "/auth/me", "", withCookie(c)).Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	if me.Absolute.IsZero() || !me.Expires.Equal(me.Absolute) {
		t.Fatalf("expires %v, maximum age %v", me.Expires, me.Absolute)
	}
}

func TestServerSession_UpperBoundsOfTheConfig(t *testing.T) {
	try := func(mod func(*bff.Config)) error {
		c := bff.Config{ServiceName: svc, IssuerURL: "https://auth.example", SessionStore: bff.SessionStoreDevMemory, MaxSessions: 5000}
		mod(&c)
		b, err := bff.New(c)
		if err == nil {
			b.Close()
		}
		return err
	}
	const day = 24 * time.Hour
	for name, tc := range map[string]struct {
		at, over func(*bff.Config)
	}{
		"retention":   {func(c *bff.Config) { c.SessionRetention = 90 * day }, func(c *bff.Config) { c.SessionRetention = 90*day + 1 }},
		"per user":    {func(c *bff.Config) { c.SessionMaxPerUser = 1000 }, func(c *bff.Config) { c.SessionMaxPerUser = 1001 }},
		"miss budget": {func(c *bff.Config) { c.SessionMissBudget = 100000 }, func(c *bff.Config) { c.SessionMissBudget = 100001 }},
	} {
		if err := try(tc.at); err != nil {
			t.Errorf("%s at its bound: %v", name, err)
		}
		if try(tc.over) == nil {
			t.Errorf("%s past its bound: accepted", name)
		}
	}
}

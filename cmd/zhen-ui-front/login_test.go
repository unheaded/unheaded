// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
	"unheaded/pkg/bff/sessions"
	"unheaded/pkg/testport"
	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

// loginWorld is what a front with its own login needs around it: an issuer,
// the front's service key, zhen-agentd's view of that key, and a session
// store that outlives any one front (the Well's part).
type loginWorld struct {
	t      *testing.T
	issuer *bfftest.Issuer
	keys   *authtest.Fixture
	agentd *auth.EdDSAVerifier
	daemon *fakeDaemon
	mem    *sessions.Mem
	now    atomic.Int64 // unix seconds; 0: the real clock
}

// What zhen-agentd does with a token of the front's that names a person.
const (
	daemonSees    = "sees the person"        // the front is named in ZHEN_UI_FRONTS
	daemonOld     = "serves it as the front" // a daemon from before the gate, or act ignored
	daemonRefuses = "refuses it"             // 403: not named, or not let in
	daemonUnready = "is not ready"           // 503
	daemonBusy    = "is busy"                // 429, from its limit for this host's address
	daemonHangsUp = "hangs up"               // no answer
	daemonUnknown = "does not know it"       // 401: the front's key is not trusted any more
)

// fakeDaemon is zhen-agentd's whoami: it verifies the front's token as the
// daemon does (the audience is the daemon's name, written out here) and
// answers in one of the ways a real one can.
type fakeDaemon struct {
	srv   *httptest.Server
	mode  atomic.Value // one of the daemon* constants
	asked atomic.Int64
	as    atomic.Value // the act of the last question
}

func newFakeDaemon(t *testing.T, v *auth.EdDSAVerifier) *fakeDaemon {
	t.Helper()
	d := &fakeDaemon{}
	d.mode.Store(daemonSees)
	d.as.Store("")
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		d.asked.Add(1)
		id, err := v.Authenticate(r.Context(), r)
		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		d.as.Store(id.Extra["act"])
		w.Header().Set("Content-Type", "application/json")
		switch d.mode.Load() {
		case daemonSees:
			if id.Extra["act_roles"] != "viewer" {
				http.Error(w, "Forbidden", http.StatusForbidden) // whoami is a read: a role that reads
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"subject": id.Extra["act"], "roles": []string{"viewer"}, "principal": "ui:" + id.Extra["act"]})
		case daemonOld:
			_ = json.NewEncoder(w).Encode(map[string]any{"subject": id.Subject, "roles": []string{"service"}, "principal": "ui:" + id.Subject})
		case daemonRefuses:
			http.Error(w, "Forbidden", http.StatusForbidden)
		case daemonUnknown:
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
		case daemonBusy:
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		case daemonHangsUp:
			panic(http.ErrAbortHandler)
		default:
			http.Error(w, "starting", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func newLoginWorld(t *testing.T) *loginWorld {
	t.Helper()
	// "zhen-agentd", not the front's own constant: the daemon verifies the
	// audience by its name, and a front that minted for another name must
	// fail here.
	keys := authtest.New(t, "zhen-agentd", serviceName)
	td, err := auth.NewTrustDir(keys.Trust)
	if err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewEdDSAVerifier(auth.EdDSAVerifierConfig{Trust: td, Issuer: auth.EdDSAServiceIssuer, Audience: "zhen-agentd", AllowCallers: []string{serviceName}})
	if err != nil {
		t.Fatal(err)
	}
	return &loginWorld{t: t, issuer: bfftest.NewIssuer(t, serviceName), keys: keys, agentd: v, daemon: newFakeDaemon(t, v), mem: sessions.NewMem()}
}

func (w *loginWorld) clock() time.Time {
	if s := w.now.Load(); s != 0 {
		return time.Unix(s, 0)
	}
	return time.Now()
}

func (w *loginWorld) keyFile() string { return filepath.Join(w.keys.Keys, serviceName+".key") }

// config is the front's login over the world's store, as AUTH_SESSION_STORE=well
// gives it with the Well's store in place of the shared memory one.
func (w *loginWorld) config(store sessions.Store) bff.Config {
	return bff.Config{
		ServiceName:  serviceName,
		IssuerURL:    w.issuer.URL,
		SessionStore: bff.SessionStoreWell,
		Sessions:     store,
		Now:          w.clock,
	}
}

// front starts a front that logs people in, over store (nil: the world's).
func (w *loginWorld) front(app *fakeApp, store sessions.Store) *testFront {
	w.t.Helper()
	if store == nil {
		store = w.mem.Front(serviceName)
	}
	lg, err := newLogin(w.config(store), w.keyFile(), w.daemon.srv.URL)
	if err != nil {
		w.t.Fatalf("newLogin: %v", err)
	}
	w.t.Cleanup(lg.close)
	return startFrontWithLogin(w.t, app.socket, lg)
}

func startFrontWithLogin(t *testing.T, socket string, lg *login) *testFront {
	t.Helper()
	cert := pqtest.SelfSigned(t)
	certFile, keyFile := pqtest.WritePEM(t, t.TempDir(), cert)
	tlsCfg, err := loadTLS(envMap{pqtls.EnvCert: certFile, pqtls.EnvKeyFile: keyFile}.get)
	if err != nil {
		t.Fatalf("loadTLS: %v", err)
	}
	f := newFront(config{socket: socket, timeout: 2 * time.Second, maxBody: defaultMaxBody, maxConns: defaultMaxConns}, zerolog.Nop())
	f.login = lg
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := f.server(tlsCfg)
	go func() { _ = srv.ServeTLS(f.limit(ln), "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return &testFront{front: f, addr: ln.Addr().String(), cert: cert}
}

type reply struct {
	status  int
	header  http.Header
	body    string
	cookies []*http.Cookie
}

// call sends one request to the front. A nil cookie sends none.
func (f *testFront) call(t *testing.T, method, target, body string, session *http.Cookie, hdr map[string]string) reply {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, "https://"+f.addr+target, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if session != nil {
		req.AddCookie(session)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: string(raw), cookies: resp.Cookies()}
}

var xrw = map[string]string{bff.HeaderRequestedWith: bff.RequestedWithValue}

// logIn logs user in at the front and returns the session cookie.
func (f *testFront) logIn(t *testing.T, user, password string) *http.Cookie {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": password})
	r := f.call(t, http.MethodPost, "/auth/login", string(body), nil, xrw)
	if r.status != http.StatusOK {
		t.Fatalf("login as %s: %d %s", user, r.status, r.body)
	}
	for _, c := range r.cookies {
		if c.Name == bff.CookieNameFor(serviceName, false) {
			return &http.Cookie{Name: c.Name, Value: c.Value}
		}
	}
	t.Fatalf("login as %s set no session cookie: %v", user, r.cookies)
	return nil
}

// who is the person the app was told about on its last request: "" for
// nobody.
func who(t *testing.T, app *fakeApp) string {
	t.Helper()
	return app.last(t).Header.Get(bff.HeaderForwardedUser)
}

// Without an issuer the front is what it was: a TLS end that proxies
// everything, the login routes included, and tells the app about nobody.
func TestLoginOff_TheAppStillDoesTheLogin(t *testing.T) {
	app := startApp(t, 0o600)
	f := startFront(t, app.socket, nil)
	r := f.call(t, http.MethodPost, "/auth/login", `{"username":"dev","password":"x"}`, nil, map[string]string{
		bff.HeaderForwardedUser: "root", bff.HeaderForwardedRoles: "admin", bff.HeaderForwardedAct: "t",
	})
	if r.status != http.StatusTeapot {
		t.Fatalf("POST /auth/login without a front login: %d, want the app's answer", r.status)
	}
	got := app.last(t)
	if got.Path != "/auth/login" || got.Body != `{"username":"dev","password":"x"}` {
		t.Fatalf("the app saw %s %q", got.Path, got.Body)
	}
	for _, h := range bff.ForwardedHeaders() {
		if v := got.Header.Values(h); len(v) != 0 {
			t.Errorf("%s reached the app from a client: %q", h, v)
		}
	}
}

// The front logs the person in (pkg/bff), keeps the session, and names the
// person to the app on every request, with a token zhen-agentd will take.
func TestLogin_TheFrontLogsInAndNamesThePerson(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	pw := w.issuer.AddUser(t, "dev", "operator")

	body, _ := json.Marshal(map[string]string{"username": "dev", "password": pw})
	r := f.call(t, http.MethodPost, "/auth/login", string(body), nil, xrw)
	if r.status != http.StatusOK {
		t.Fatalf("login: %d %s", r.status, r.body)
	}
	if app.count() != 0 {
		t.Fatalf("the login reached the app: %+v", app.last(t))
	}
	if strings.Contains(r.body, "access_token") || !strings.Contains(r.body, `"sub":"dev"`) || !strings.Contains(r.body, "absolute_expires_at") {
		t.Fatalf("login body %s", r.body)
	}
	if r.header.Get("X-Content-Type-Options") != "nosniff" || r.header.Get("Content-Security-Policy") != navPolicy {
		t.Errorf("the front's own answer lacks its headers: %v", r.header)
	}
	var session *http.Cookie
	for _, c := range r.cookies {
		if c.Name == "__Host-unheaded_session_zhen_ui_front" {
			session = c
		}
	}
	if session == nil {
		t.Fatalf("no session cookie in %v", r.cookies)
	}
	if !session.Secure || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode || session.Path != "/" || session.MaxAge != 0 {
		t.Fatalf("session cookie %+v", session)
	}
	cookie := &http.Cookie{Name: session.Name, Value: session.Value}

	me := f.call(t, http.MethodGet, "/auth/me", "", cookie, nil)
	if me.status != http.StatusOK || !strings.Contains(me.body, `"sub":"dev"`) || app.count() != 0 {
		t.Fatalf("/auth/me: %d %s (app saw %d requests)", me.status, me.body, app.count())
	}

	// A page request: the app learns who, and never sees the session id.
	req, _ := http.NewRequest(http.MethodGet, "https://"+f.addr+"/api/v1/stats", nil)
	req.Header.Set("Cookie", "zhen_csrf=abc; "+cookie.Name+"="+cookie.Value+"; theme=dark; "+cookie.Name+"-mfa=pending")
	req.Header.Set(bff.HeaderForwardedUser, "root")
	req.Header.Set(bff.HeaderForwardedRoles, "admin")
	resp, err := f.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	got := app.last(t)
	if got.Path != "/api/v1/stats" {
		t.Fatalf("the app saw %s", got.Path)
	}
	if v := got.Header.Values(bff.HeaderForwardedUser); len(v) != 1 || v[0] != "dev" {
		t.Fatalf("%s = %q, want dev alone", bff.HeaderForwardedUser, v)
	}
	if v := got.Header.Values(bff.HeaderForwardedRoles); len(v) != 1 || v[0] != "operator" {
		t.Fatalf("%s = %q", bff.HeaderForwardedRoles, v)
	}
	if c := got.Header.Get("Cookie"); c != "zhen_csrf=abc; theme=dark" {
		t.Fatalf("Cookie to the app %q: the session id and the pending key step's cookie must stay at the front, the rest must pass", c)
	}
	// The token is the front's, for zhen-agentd, with the person in act.
	call, _ := http.NewRequest(http.MethodGet, "http://agentd.invalid/api/v1/whoami", nil)
	call.Header.Set("Authorization", "Bearer "+got.Header.Get(bff.HeaderForwardedAct))
	id, err := w.agentd.Authenticate(context.Background(), call)
	if err != nil {
		t.Fatalf("zhen-agentd refuses the forwarded token: %v", err)
	}
	if id.Subject != serviceName || id.Extra["act"] != "dev" || id.Extra["act_roles"] != "operator" || id.Extra["act_amr"] != "pwd" {
		t.Fatalf("forwarded token %+v", id)
	}
	if got.Header.Get(clientAddrHeader) != "127.0.0.1" {
		t.Errorf("%s = %q", clientAddrHeader, got.Header.Get(clientAddrHeader))
	}
}

// Nobody logged in: the request still reaches the app (its page and its
// open routes are the app's to serve, and its 401 is what shows the login),
// with no identity, whatever the client sent.
func TestLogin_AStrangerIsForwardedAsNobody(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	planted := map[string]string{
		bff.HeaderForwardedUser: "root", bff.HeaderForwardedRoles: "admin",
		bff.HeaderForwardedAMR: "hwk", bff.HeaderForwardedAct: "tok",
	}
	notASession := &http.Cookie{Name: bff.CookieNameFor(serviceName, false), Value: strings.Repeat("A", 43)}
	for name, c := range map[string]*http.Cookie{"no cookie": nil, "a session id nobody holds": notASession} {
		r := f.call(t, http.MethodGet, "/", "", c, planted)
		if r.status != http.StatusTeapot {
			t.Fatalf("%s: %d, want the app's answer", name, r.status)
		}
		got := app.last(t)
		for _, h := range bff.ForwardedHeaders() {
			if v := got.Header.Values(h); len(v) != 0 {
				t.Errorf("%s: %s reached the app: %q", name, h, v)
			}
		}
	}
	if r := f.call(t, http.MethodGet, "/auth/me", "", nil, nil); r.status != http.StatusUnauthorized || !strings.Contains(r.body, "no_session") {
		t.Fatalf("/auth/me as nobody: %d %s", r.status, r.body)
	}
}

// With the front logging people in, nothing under /auth/ reaches the app,
// however the path is spelled: the app's own login is one front too many
// for the issuer's lockout, and a session it made the front knows nothing of.
func TestLogin_NoAuthPathReachesTheApp(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	// A raw request line: a client library would clean the path.
	raw := func(method, target string) string {
		t.Helper()
		conn, err := tls.Dial("tcp", f.addr, f.clientTLS(nil))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, method+" "+target+" HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		answer, _ := io.ReadAll(conn)
		status, _, _ := strings.Cut(string(answer), "\r\n")
		return status
	}
	for _, target := range []string{
		"/auth/login", "/auth/logout", "/auth/me", "/auth", "/auth/", "/auth/anything/else",
		"//auth/login", "/./auth/login", "/x/../auth/login", "/auth/../auth/login", "/auth//login",
		"/auth%2Flogin", "/%61uth/login", "/auth/login?x=1",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			raw(method, target)
		}
	}
	if n := app.count(); n != 0 {
		t.Fatalf("%d request(s) under /auth reached the app; the last: %+v", n, app.last(t))
	}
	// A spelling that is not the plain one is nobody's route: not found,
	// and no redirect that would teach a client the plain one works.
	for _, target := range []string{"//auth/me", "/./auth/me", "/x/../auth/me", "/auth//me", "/auth/"} {
		if status := raw(http.MethodGet, target); !strings.Contains(status, " 404 ") {
			t.Errorf("GET %s: %q, want 404", target, status)
		}
	}
	if status := raw(http.MethodGet, "/auth/me"); !strings.Contains(status, " 401 ") {
		t.Errorf("GET /auth/me as nobody: %q, want 401", status)
	}
	// Not everything that starts with those letters is the login's.
	if r := f.call(t, http.MethodGet, "/authors", "", nil, nil); r.status != http.StatusTeapot || app.last(t).Path != "/authors" {
		t.Fatalf("/authors: %d", r.status)
	}
}

// The reason for all of this: a session is a record that outlives the
// front. A second front over the same store, as after a restart, takes the
// cookie the first one gave.
func TestLogin_ASessionSurvivesARestartOfTheFront(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	first := w.front(app, nil)
	cookie := first.logIn(t, "dev", w.issuer.AddUser(t, "dev", "admin"))
	first.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "dev" {
		t.Fatalf("before the restart the app was told %q", who(t, app))
	}

	second := w.front(app, nil)
	second.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if got := app.last(t); got.Header.Get(bff.HeaderForwardedUser) != "dev" || got.Header.Get(bff.HeaderForwardedRoles) != "admin" {
		t.Fatalf("after the restart the app was told %q with roles %q", got.Header.Get(bff.HeaderForwardedUser), got.Header.Get(bff.HeaderForwardedRoles))
	}
	// The issuer's token is not what keeps it alive: its key can go.
	w.issuer.RotateKey(t)
	second.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "dev" {
		t.Fatal("the session ended with the issuer's key")
	}

	// A front whose sessions are its own memory forgets: this is what the
	// Well is for.
	third := w.front(app, sessions.NewMem().Front(serviceName))
	third.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "" {
		t.Fatalf("a front with an empty store told the app %q", who(t, app))
	}
}

// Revocation from outside (unheaded session revoke) and the person's own
// logout both end the session on the next request.
func TestLogin_RevocationAndLogoutEndTheSession(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	pw := w.issuer.AddUser(t, "dev", "operator")

	cookie := f.logIn(t, "dev", pw)
	list, err := w.mem.List(context.Background(), sessions.Filter{Subject: "dev", Front: serviceName})
	if err != nil || len(list) != 1 {
		t.Fatalf("sessions on record: %v %v", list, err)
	}
	if _, err := w.mem.Revoke(context.Background(), list[0].ID(), time.Now(), sessions.CLIActor("tester")); err != nil {
		t.Fatal(err)
	}
	f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "" {
		t.Fatalf("after a revocation the app was told %q", who(t, app))
	}
	if r := f.call(t, http.MethodGet, "/auth/me", "", cookie, nil); r.status != http.StatusUnauthorized {
		t.Fatalf("/auth/me after a revocation: %d", r.status)
	}

	cookie = f.logIn(t, "dev", pw)
	// Logout is a state change: it needs the header a cross-site page
	// cannot send.
	if r := f.call(t, http.MethodPost, "/auth/logout", "", cookie, nil); r.status != http.StatusForbidden {
		t.Fatalf("logout without %s: %d", bff.HeaderRequestedWith, r.status)
	}
	f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "dev" {
		t.Fatal("a refused logout ended the session")
	}
	out := f.call(t, http.MethodPost, "/auth/logout", "", cookie, xrw)
	if out.status != http.StatusNoContent {
		t.Fatalf("logout: %d %s", out.status, out.body)
	}
	cleared := false
	for _, c := range out.cookies {
		if c.Name == cookie.Name && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Errorf("logout did not clear the cookie: %v", out.cookies)
	}
	f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "" {
		t.Fatalf("after logout the app was told %q", who(t, app))
	}
	all, _ := w.mem.List(context.Background(), sessions.Filter{Subject: "dev", Front: serviceName, Revoked: true})
	by := map[string]bool{}
	for _, s := range all {
		by[s.RevokedBy] = true
	}
	if !by[sessions.ByLogout] || !by["cli:tester"] {
		t.Fatalf("what ended the sessions: %v", by)
	}
}

// The two lifetimes are the other fronts': idle 30 minutes, 12 hours at most.
func TestLogin_IdleAndMaximumAge(t *testing.T) {
	w := newLoginWorld(t)
	start := time.Now().Truncate(time.Second)
	w.now.Store(start.Unix())
	w.mem.SetClock(w.clock)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	pw := w.issuer.AddUser(t, "dev", "operator")
	at := func(d time.Duration) { w.now.Store(start.Add(d).Unix()) }
	told := func(cookie *http.Cookie) string {
		t.Helper()
		f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
		return who(t, app)
	}

	cookie := f.logIn(t, "dev", pw)
	at(bff.DefaultSessionIdle - time.Minute)
	if told(cookie) != "dev" {
		t.Fatal("a session ended before its idle time")
	}
	// That use moved the end forward.
	at(2*bff.DefaultSessionIdle - 2*time.Minute)
	if told(cookie) != "dev" {
		t.Fatal("use did not extend the session")
	}
	at(3*bff.DefaultSessionIdle - time.Minute)
	if told(cookie) != "" {
		t.Fatal("a session unused for the idle time is still accepted")
	}

	// In constant use it still ends at the maximum age.
	at(0)
	cookie = f.logIn(t, "dev", pw)
	for d := 20 * time.Minute; d < bff.DefaultSessionMaxAge; d += 20 * time.Minute {
		at(d)
		if told(cookie) != "dev" {
			t.Fatalf("a session in use ended at %v", d)
		}
	}
	at(bff.DefaultSessionMaxAge + time.Second)
	if told(cookie) != "" {
		t.Fatal("a session outlived its maximum age")
	}
}

// downStore is a session store whose Well went away.
type downStore struct {
	sessions.Store
	down atomic.Bool
}

func (d *downStore) Create(ctx context.Context, s sessions.Session, lim sessions.CreateLimits) (int, error) {
	if d.down.Load() {
		return 0, sessions.ErrUnavailable
	}
	return d.Store.Create(ctx, s, lim)
}

func (d *downStore) Get(ctx context.Context, key string) (sessions.Session, bool, error) {
	if d.down.Load() {
		return sessions.Session{}, false, sessions.ErrUnavailable
	}
	return d.Store.Get(ctx, key)
}

func (d *downStore) Revoke(ctx context.Context, key string, now time.Time, by string) error {
	if d.down.Load() {
		return sessions.ErrUnavailable
	}
	return d.Store.Revoke(ctx, key, now, by)
}

// The Well down means no: nobody logs in, and nobody stays logged in on the
// front's say-so. Nothing falls back to memory. When it is back, a session
// still inside its limits works again.
func TestLogin_NoWellNoLogin(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	store := &downStore{Store: w.mem.Front(serviceName)}
	f := w.front(app, store)
	pw := w.issuer.AddUser(t, "dev", "operator")
	cookie := f.logIn(t, "dev", pw)

	store.down.Store(true)
	body, _ := json.Marshal(map[string]string{"username": "dev", "password": pw})
	if r := f.call(t, http.MethodPost, "/auth/login", string(body), nil, xrw); r.status != http.StatusServiceUnavailable || !strings.Contains(r.body, "sessions_unavailable") {
		t.Fatalf("login with the Well down: %d %s", r.status, r.body)
	}
	f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "" {
		t.Fatalf("with the Well down the app was told %q", who(t, app))
	}
	if r := f.call(t, http.MethodPost, "/auth/logout", "", cookie, xrw); r.status != http.StatusServiceUnavailable || !strings.Contains(r.body, "logout_incomplete") {
		t.Fatalf("logout with the Well down: %d %s", r.status, r.body)
	}

	store.down.Store(false)
	f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "dev" {
		t.Fatal("the session was lost in the outage")
	}
}

// A state-changing request that rides on the session cookie needs the
// header a cross-site page cannot set, as on every other front; the front
// answers, and the app is not asked.
func TestLogin_AWriteOnTheCookieNeedsRequestedWith(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	cookie := f.logIn(t, "dev", w.issuer.AddUser(t, "dev", "operator"))

	before := app.count()
	r := f.call(t, http.MethodPost, "/api/v1/query", `{"question":"x"}`, cookie, nil)
	if r.status != http.StatusForbidden || app.count() != before {
		t.Fatalf("a cookie POST without %s: %d, the app saw %d more request(s)", bff.HeaderRequestedWith, r.status, app.count()-before)
	}
	if !strings.Contains(r.body, bff.HeaderRequestedWith) {
		t.Errorf("the refusal does not name the header: %s", r.body)
	}
	r = f.call(t, http.MethodPost, "/api/v1/query", `{"question":"x"}`, cookie, xrw)
	if r.status != http.StatusTeapot || who(t, app) != "dev" || app.last(t).Body != `{"question":"x"}` {
		t.Fatalf("a cookie POST with the header: %d, the app was told %q", r.status, who(t, app))
	}
	// Nobody's POST is the app's to judge (its own login guard answers 401).
	r = f.call(t, http.MethodPost, "/api/v1/query", `{"question":"x"}`, nil, nil)
	if r.status != http.StatusTeapot || who(t, app) != "" {
		t.Fatalf("a POST with no session: %d, the app was told %q", r.status, who(t, app))
	}
}

// A person the front cannot vouch for whole is not forwarded by halves.
func TestLogin_APersonTheTokenCannotNameIsRefused(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	long := strings.Repeat("a", 129) // a session takes 255; a token's act 128
	cookie := f.logIn(t, long, w.issuer.AddUser(t, long, "operator"))
	r := f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if r.status != http.StatusInternalServerError || app.count() != 0 {
		t.Fatalf("status %d, the app saw %d request(s); want 500 and none", r.status, app.count())
	}
}

// This front's failure budgets are the ones the app's own login had (3 per
// address and username, 5 per address): the sum over a host's fronts is
// unchanged by where the Zhen login is done.
func TestLogin_FailureBudgetsAreTheZhenLogins(t *testing.T) {
	w := newLoginWorld(t)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	if u, c := f.login.b.LoginFailureBudgets(); u != 3 || c != 5 {
		t.Fatalf("budgets %d and %d, want 3 and 5", u, c)
	}
	w.issuer.AddUser(t, "dev", "operator")
	bad, _ := json.Marshal(map[string]string{"username": "dev", "password": "wrong"})
	for i := 1; i <= 3; i++ {
		if r := f.call(t, http.MethodPost, "/auth/login", string(bad), nil, xrw); r.status != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d %s", i, r.status, r.body)
		}
	}
	r := f.call(t, http.MethodPost, "/auth/login", string(bad), nil, xrw)
	if r.status != http.StatusTooManyRequests || r.header.Get("Retry-After") == "" {
		t.Fatalf("the fourth failure: %d %s", r.status, r.body)
	}

	// A host may set its own, with the keys every front reads.
	cfg := w.config(w.mem.Front(serviceName))
	cfg.ClientUserLoginFailures, cfg.ClientLoginFailures = 1, 4
	lg, err := newLogin(cfg, w.keyFile(), w.daemon.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer lg.close()
	if u, c := lg.b.LoginFailureBudgets(); u != 1 || c != 4 {
		t.Fatalf("configured budgets %d and %d, want 1 and 4", u, c)
	}
}

func TestLoginFromEnv(t *testing.T) {
	w := newLoginWorld(t)
	// Never the live Well, whatever a test below gets wrong: nothing
	// listens on port 9.
	t.Setenv("WELL_HOST", "127.0.0.1")
	t.Setenv("WELL_PORT", "9")
	t.Setenv(envAgentdURL, w.daemon.srv.URL)
	for _, k := range []string{"AUTH_ISSUER_URL", "AUTH_BFF_DEV_PLAINTEXT", bff.EnvSessionStore, "AUTH_SESSION_WELL_PASSWORD",
		bff.EnvSessionIdle, bff.EnvSessionMaxAge, bff.EnvClientUserLoginFailures, bff.EnvClientLoginFailures, "AUTH_KEY_FILE", bff.EnvFlow} {
		t.Setenv(k, "")
	}

	lg, err := loginFromEnv()
	if lg != nil || err != nil {
		t.Fatalf("no issuer: %v %v, want no login and no error", lg, err)
	}
	// The key is where unheaded-keygen puts it unless the unit says otherwise.
	if got := keyFileFromEnv(); got != "/etc/unheaded/keys/zhen-ui-front.key" {
		t.Fatalf("the default key file is %q", got)
	}

	t.Setenv("AUTH_ISSUER_URL", w.issuer.URL)
	t.Setenv("AUTH_KEY_FILE", filepath.Join(t.TempDir(), "absent.key"))
	if _, err := loginFromEnv(); err == nil || !strings.Contains(err.Error(), "AUTH_KEY_FILE") {
		t.Fatalf("an issuer and no service key: %v, want a refusal naming AUTH_KEY_FILE", err)
	}

	t.Setenv("AUTH_KEY_FILE", w.keyFile())
	lg, err = loginFromEnv()
	if err != nil || lg == nil {
		t.Fatalf("issuer and key: %v", err)
	}
	if u, c := lg.b.LoginFailureBudgets(); u != defaultUserLoginFailures || c != defaultClientLoginFailures {
		t.Errorf("budgets from an empty environment: %d and %d", u, c)
	}
	if lg.b.CookieName() != "__Host-unheaded_session_zhen_ui_front" {
		t.Errorf("cookie name %q", lg.b.CookieName())
	}
	lg.close()

	t.Setenv(bff.EnvClientUserLoginFailures, "2")
	t.Setenv(bff.EnvClientLoginFailures, "4")
	if lg, err = loginFromEnv(); err != nil {
		t.Fatal(err)
	}
	if u, c := lg.b.LoginFailureBudgets(); u != 2 || c != 4 {
		t.Errorf("budgets from the environment: %d and %d, want 2 and 4", u, c)
	}
	lg.close()
	t.Setenv(bff.EnvClientUserLoginFailures, "many")
	if _, err := loginFromEnv(); err == nil {
		t.Fatal("a budget that is no number was replaced by a default")
	}
	t.Setenv(bff.EnvClientUserLoginFailures, "")
	t.Setenv(bff.EnvClientLoginFailures, "")

	// The front has no plaintext mode, so the switch that drops Secure
	// from the cookie has no meaning here and is refused.
	t.Setenv("AUTH_BFF_DEV_PLAINTEXT", "true")
	if _, err := loginFromEnv(); err == nil || !strings.Contains(err.Error(), "AUTH_BFF_DEV_PLAINTEXT") {
		t.Fatalf("AUTH_BFF_DEV_PLAINTEXT: %v, want a refusal", err)
	}
	t.Setenv("AUTH_BFF_DEV_PLAINTEXT", "")

	// The session keys are the other fronts'.
	t.Setenv(bff.EnvSessionStore, bff.SessionStoreWell)
	if _, err := loginFromEnv(); err == nil || !strings.Contains(err.Error(), "AUTH_SESSION_WELL_PASSWORD") {
		t.Fatalf("%s=well without the role's password: %v, want a refusal naming AUTH_SESSION_WELL_PASSWORD", bff.EnvSessionStore, err)
	}
	t.Setenv(bff.EnvSessionStore, "sqlite")
	if _, err := loginFromEnv(); err == nil {
		t.Fatal("an unknown session store was accepted")
	}
	t.Setenv(bff.EnvSessionStore, "")
	t.Setenv(bff.EnvSessionIdle, "45m")
	if _, err := loginFromEnv(); err == nil {
		t.Fatal("a session limit without a session store was accepted")
	}
	t.Setenv(bff.EnvSessionStore, bff.SessionStoreDevMemory)
	if lg, err = loginFromEnv(); err != nil {
		t.Fatalf("dev-memory: %v", err)
	}
	lg.close()

	// The password login only: the issuer's page (AUTH_BFF_FLOW=code) is
	// not wired through this front.
	t.Setenv(bff.EnvFlow, bff.FlowCode)
	if _, err := loginFromEnv(); err == nil || !strings.Contains(err.Error(), bff.EnvFlow) {
		t.Fatalf("%s=code: %v, want a refusal", bff.EnvFlow, err)
	}
}

// run refuses to start on a login it cannot build: a front that came up
// without it would hand every request to an app that no longer logs anyone in.
func TestRunRefusesABrokenLogin(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	certFile, keyFile := pqtest.WritePEM(t, t.TempDir(), cert)
	t.Setenv(pqtls.EnvCert, certFile)
	t.Setenv(pqtls.EnvKeyFile, keyFile)
	t.Setenv("AUTH_ISSUER_URL", "https://issuer.invalid:19020")
	t.Setenv("AUTH_KEY_FILE", filepath.Join(t.TempDir(), "absent.key"))
	t.Setenv(bff.EnvSessionStore, "")
	listen, err := parseBindAddr("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = run(ctx, config{listens: []netip.AddrPort{listen}, metrics: listen, socket: "/nonexistent/app.sock", timeout: time.Second, maxBody: 1, maxConns: 1}, zerolog.Nop())
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "login") {
		t.Fatalf("run with a login it cannot build: %v, want a refusal that says login", err)
	}
}

// The front logs nobody in on a zhen-agentd that would not take its word:
// one that serves a person-naming call as the front itself (a daemon from
// before the gate) or refuses it (the front not named in ZHEN_UI_FRONTS,
// or not let in). The front does not start, and says what to set.
func TestLogin_TheDaemonMustTakeTheFrontsWord(t *testing.T) {
	w := newLoginWorld(t)
	for _, mode := range []string{daemonOld, daemonRefuses} {
		w.daemon.mode.Store(mode)
		lg, err := newLogin(w.config(w.mem.Front(serviceName)), w.keyFile(), w.daemon.srv.URL)
		if err == nil {
			lg.close()
			t.Fatalf("a zhen-agentd that %s: the front's login was built", mode)
		}
		for _, want := range []string{"ZHEN_UI_FRONTS=zhen-ui-front", "AUTH_ALLOW_CALLERS", w.daemon.srv.URL + "/api/v1/whoami"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("a zhen-agentd that %s: the refusal lacks %q: %v", mode, want, err)
			}
		}
	}
	// What it asked: as a person, a reader, with a token zhen-agentd's own
	// verifier takes (audience zhen-agentd, this front's key).
	if got := w.daemon.as.Load(); got != proofSubject {
		t.Fatalf("the question named %q, want the probe person %q", got, proofSubject)
	}
	// The same through run: no listener is opened on such a daemon.
	cert := pqtest.SelfSigned(t)
	certFile, keyFile := pqtest.WritePEM(t, t.TempDir(), cert)
	for k, v := range map[string]string{pqtls.EnvCert: certFile, pqtls.EnvKeyFile: keyFile, "AUTH_ISSUER_URL": w.issuer.URL,
		"AUTH_KEY_FILE": w.keyFile(), envAgentdURL: w.daemon.srv.URL, bff.EnvSessionStore: bff.SessionStoreDevMemory,
		"AUTH_BFF_DEV_PLAINTEXT": "", bff.EnvFlow: "", bff.EnvSessionIdle: "", bff.EnvSessionMaxAge: ""} {
		t.Setenv(k, v)
	}
	listen, err := parseBindAddr("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = run(ctx, config{listens: []netip.AddrPort{listen}, metrics: listen, socket: "/nonexistent/app.sock", timeout: time.Second, maxBody: 1, maxConns: 1}, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "ZHEN_UI_FRONTS") {
		t.Fatalf("run on a zhen-agentd that refuses the front: %v, want a refusal naming ZHEN_UI_FRONTS", err)
	}
}

// A zhen-agentd that does not answer yet does not stop the front (it may
// come up later), and nobody is logged in until it has confirmed: no login,
// no /auth/me, and a session from before names nobody to the app.
func TestLogin_NobodyIsLoggedInUntilTheDaemonConfirms(t *testing.T) {
	w := newLoginWorld(t)
	start := time.Now().Truncate(time.Second)
	w.now.Store(start.Unix())
	w.mem.SetClock(w.clock)
	app := startApp(t, 0o600)
	pw := w.issuer.AddUser(t, "dev", "operator")
	cookie := w.front(app, nil).logIn(t, "dev", pw) // a session from when all was well

	for _, mode := range []string{daemonUnready, "is not listening"} {
		url := w.daemon.srv.URL
		if mode == daemonUnready {
			w.daemon.mode.Store(daemonUnready)
		} else {
			url = "http://" + testport.Unheard(t)
		}
		lg, err := newLogin(w.config(w.mem.Front(serviceName)), w.keyFile(), url)
		if err != nil {
			t.Fatalf("a zhen-agentd that %s stopped the front: %v", mode, err)
		}
		t.Cleanup(lg.close)
		if lg.unconfirmed == nil {
			t.Fatalf("a zhen-agentd that %s counts as confirmed", mode)
		}
		var warned atomic.Int64
		lg.warn = func(error) { warned.Add(1) }
		f := startFrontWithLogin(t, app.socket, lg)

		body, _ := json.Marshal(map[string]string{"username": "dev", "password": pw})
		before := app.count()
		if r := f.call(t, http.MethodPost, "/auth/login", string(body), nil, xrw); r.status != http.StatusServiceUnavailable || !strings.Contains(r.body, "login_unavailable") {
			t.Fatalf("%s: login: %d %s, want 503 login_unavailable", mode, r.status, r.body)
		}
		if r := f.call(t, http.MethodGet, "/auth/me", "", cookie, nil); r.status != http.StatusUnauthorized {
			t.Fatalf("%s: /auth/me on a session from before: %d, want 401", mode, r.status)
		}
		if app.count() != before {
			t.Fatalf("%s: a login route reached the app", mode)
		}
		f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
		if got := who(t, app); got != "" {
			t.Fatalf("%s: the app was told %q by a front the daemon has not confirmed", mode, got)
		}
		if warned.Load() == 0 {
			t.Errorf("%s: nothing was said about it", mode)
		}
		// A person may always end their session.
		if r := f.call(t, http.MethodPost, "/auth/logout", "", nil, xrw); r.status != http.StatusNoContent {
			t.Errorf("%s: logout: %d", mode, r.status)
		}
	}

	// The daemon comes up and takes the front's word: no restart needed.
	w.daemon.mode.Store(daemonUnready)
	lg, err := newLogin(w.config(w.mem.Front(serviceName)), w.keyFile(), w.daemon.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lg.close)
	f := startFrontWithLogin(t, app.socket, lg)
	w.daemon.mode.Store(daemonSees)
	f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "" {
		t.Fatal("a failed answer was asked again at once: the daemon would be asked on every request of an outage")
	}
	w.now.Store(start.Add(proofRetry + time.Second).Unix())
	f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
	if who(t, app) != "dev" {
		t.Fatalf("after the daemon confirmed, the app was told %q", who(t, app))
	}
	if c := f.logIn(t, "dev", pw); c == nil {
		t.Fatal("no login after the daemon confirmed")
	}
}

// The daemon's word is asked again: a yes is good for proofTTL and no
// longer, so a daemon swapped for one that serves the call as the front is
// noticed while the front runs.
func TestLogin_TheDaemonIsAskedAgain(t *testing.T) {
	w := newLoginWorld(t)
	start := time.Now().Truncate(time.Second)
	w.now.Store(start.Unix())
	w.mem.SetClock(w.clock)
	app := startApp(t, 0o600)
	f := w.front(app, nil)
	cookie := f.logIn(t, "dev", w.issuer.AddUser(t, "dev", "operator"))
	told := func() string {
		t.Helper()
		f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
		return who(t, app)
	}
	if told() != "dev" {
		t.Fatal("not forwarded on a daemon that confirms")
	}
	asked := w.daemon.asked.Load()
	for i := 0; i < 5; i++ {
		told()
	}
	if got := w.daemon.asked.Load(); got != asked {
		t.Fatalf("the daemon was asked %d more times inside %v: once is enough", got-asked, proofTTL)
	}

	w.daemon.mode.Store(daemonOld)
	if told() != "dev" {
		t.Fatal("a yes did not last its time")
	}
	w.now.Store(start.Add(proofTTL + time.Second).Unix())
	if got := told(); got != "" {
		t.Fatalf("on a daemon that now serves the call as the front, the app was told %q", got)
	}
	body, _ := json.Marshal(map[string]string{"username": "dev", "password": "x"})
	if r := f.call(t, http.MethodPost, "/auth/login", string(body), nil, xrw); r.status != http.StatusServiceUnavailable {
		t.Fatalf("login on such a daemon: %d, want 503", r.status)
	}

	w.daemon.mode.Store(daemonSees)
	w.now.Store(start.Add(proofTTL + proofRetry + 2*time.Second).Unix())
	if told() != "dev" {
		t.Fatal("not forwarded again after the daemon confirmed again")
	}
}

// A daemon that is busy or away for a while has not taken its yes back (review
// of 2026-12-24, M3: any program on the host could spend the daemon's allowance
// for this address, and with it end every login and the emergency stop). The
// last yes holds for proofGrace, and not a moment of it once the daemon says
// anything else.
func TestLogin_ABusyDaemonLogsNobodyOut(t *testing.T) {
	for _, away := range []string{daemonBusy, daemonUnready, daemonHangsUp} {
		w := newLoginWorld(t)
		start := time.Now().Truncate(time.Second)
		at := func(d time.Duration) { w.now.Store(start.Add(d).Unix()) }
		at(0)
		w.mem.SetClock(w.clock)
		app := startApp(t, 0o600)
		f := w.front(app, nil)
		var late, warned atomic.Int64
		f.front.login.proof.late = func(err error, until time.Time) {
			if err == nil || !until.Equal(start.Add(proofGrace)) {
				t.Errorf("%s: late says %v until %v", away, err, until)
			}
			late.Add(1)
		}
		f.front.login.warn = func(error) { warned.Add(1) }
		pw := w.issuer.AddUser(t, "dev", "operator")
		cookie := f.logIn(t, "dev", pw)
		told := func() string {
			t.Helper()
			f.call(t, http.MethodPost, "/api/v1/query", `{"question":"emergency stop"}`, cookie, xrw)
			return who(t, app)
		}
		w.daemon.mode.Store(away)
		for _, d := range []time.Duration{proofTTL + time.Second, 5 * time.Minute, proofGrace - time.Second} {
			at(d)
			if got := told(); got != "dev" {
				t.Fatalf("a daemon that %s, %v after its yes: the app was told %q", away, d, got)
			}
			asked := w.daemon.asked.Load()
			told()
			if got := w.daemon.asked.Load(); got != asked {
				t.Errorf("a daemon that %s is asked on every request", away)
			}
			if r := f.call(t, http.MethodGet, "/auth/me", "", cookie, nil); r.status != http.StatusOK {
				t.Errorf("a daemon that %s, %v after its yes: /auth/me %d", away, d, r.status)
			}
			if away != daemonHangsUp {
				f.logIn(t, "dev", pw)
			}
		}
		if late.Load() != 3 || warned.Load() != 0 {
			t.Errorf("a daemon that %s: said %d times that its yes is old, %d times that there is none", away, late.Load(), warned.Load())
		}
		// The bound: nobody is logged in from here.
		at(proofGrace)
		if got := told(); got != "" {
			t.Fatalf("a daemon that %s, %v after its yes: the app was told %q", away, proofGrace, got)
		}
		at(proofGrace + 5*time.Minute)
		if told() != "" || warned.Load() == 0 {
			t.Fatalf("a daemon that %s for longer: somebody is logged in, or nothing was said", away)
		}
		w.daemon.mode.Store(daemonSees)
		at(proofGrace + 5*time.Minute + proofRetry)
		if told() != "dev" {
			t.Fatalf("not named again after the daemon that %s confirmed", away)
		}
	}
}

// What the proof is for: an answer that is not the person ends every login at
// once, also when it comes after a while of none, and no later silence brings
// the old yes back.
func TestLogin_AnotherAnswerEndsTheOldYes(t *testing.T) {
	for _, wrong := range []string{daemonOld, daemonRefuses, daemonUnknown} {
		w := newLoginWorld(t)
		start := time.Now().Truncate(time.Second)
		at := func(d time.Duration) { w.now.Store(start.Add(d).Unix()) }
		at(0)
		w.mem.SetClock(w.clock)
		app := startApp(t, 0o600)
		f := w.front(app, nil)
		cookie := f.logIn(t, "dev", w.issuer.AddUser(t, "dev", "operator"))
		told := func(d time.Duration, mode string) string {
			t.Helper()
			at(d)
			w.daemon.mode.Store(mode)
			f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
			return who(t, app)
		}
		now := proofTTL + time.Second
		if told(now, daemonBusy) != "dev" {
			t.Fatal("a busy daemon ended the login")
		}
		if got := told(now+proofRetry, wrong); got != "" {
			t.Errorf("a daemon that %s: the app was told %q", wrong, got)
		}
		if got := told(now+2*proofRetry, daemonBusy); got != "" {
			t.Errorf("a daemon that %s and then is busy: the app was told %q", wrong, got)
		}
		if told(now+3*proofRetry, daemonSees) != "dev" {
			t.Error("not named again after a new yes")
		}
	}
	// Whoever answers with a certificate the CA did not sign is not the daemon.
	w := newLoginWorld(t)
	lg := w.front(startApp(t, 0o600), nil).front.login
	other := httptest.NewUnstartedServer(http.NotFoundHandler())
	other.Config.ErrorLog = stdlog.New(io.Discard, "", 0)
	other.StartTLS()
	t.Cleanup(other.Close)
	p, err := newDaemonProof(other.URL, lg.minter, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.lastYes = time.Now()
	if p.confirmed(t.Context()) == nil {
		t.Error("the old yes holds for a stranger at the daemon's address")
	}
}

// The question carries a token that names a person: it goes to the daemon's
// own address, through no proxy, and to nowhere an answer points at.
func TestTheQuestionGoesNowhereElse(t *testing.T) {
	w := newLoginWorld(t)
	lg := w.front(startApp(t, 0o600), nil).front.login
	asked := w.daemon.asked.Load()
	away := httptest.NewServer(http.RedirectHandler(w.daemon.srv.URL+"/api/v1/whoami", http.StatusTemporaryRedirect))
	t.Cleanup(away.Close)
	p, err := newDaemonProof(away.URL, lg.minter, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.confirmed(t.Context()); err == nil || w.daemon.asked.Load() != asked {
		t.Errorf("a redirect: %v, and %d questions where it pointed", err, w.daemon.asked.Load()-asked)
	}
	if tr, ok := p.client.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Error("the question would go through the environment's proxy")
	}
}

// One answer serves every request that waits for it: a browser that leaves
// while it is asked does not turn it into a no for the others.
func TestABrowserThatLeavesDoesNotCutTheQuestion(t *testing.T) {
	w := newLoginWorld(t)
	lg := w.front(startApp(t, 0o600), nil).front.login
	p, err := newDaemonProof(w.daemon.srv.URL, lg.minter, nil)
	if err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.confirmed(gone); err != nil {
		t.Errorf("asked for a browser that left: %v", err)
	}
}

func TestAgentdBase(t *testing.T) {
	for raw, want := range map[string]string{
		"":                              "http://127.0.0.1:20111",
		"http://127.0.0.1:20111/":       "http://127.0.0.1:20111",
		"http://localhost:20111":        "http://localhost:20111",
		"http://[::1]:20111":            "http://[::1]:20111",
		"https://agentd.internal:20111": "https://agentd.internal:20111",
	} {
		u, err := agentdBase(raw)
		if err != nil || u.String() != want {
			t.Errorf("agentdBase(%q) = %v, %v; want %s", raw, u, err, want)
		}
	}
	for _, raw := range []string{
		"http://10.0.0.5:20111",        // the token would cross a network in the clear
		"http://agentd.internal:20111", // a name is not loopback
		"http://127.0.0.1.evil.example:20111",
		"ftp://127.0.0.1:20111", "127.0.0.1:20111", "http://", "http://127.0.0.1:20111/api", "http://127.0.0.1:20111?x=1",
		"http://user@127.0.0.1:20111", "file:///etc/passwd",
	} {
		if u, err := agentdBase(raw); err == nil {
			t.Errorf("agentdBase(%q) = %v, want a refusal", raw, u)
		}
	}
}

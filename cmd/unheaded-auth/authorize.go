// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// The issuer as an OIDC provider to the fronts (ADR-158 build order 1,
// S-FEDERATE Phase 1). A front sends the browser to GET /authorize with
// its client id, an exact registered redirect URI, a state and an S256
// PKCE challenge; the issuer shows its own login page (password, then the
// security key when the user's roles ask for one) and sends the browser
// back with a one-use code the front redeems at POST /token (token.go).
//
// Every refusal before the login is a page at the issuer, never a
// redirect: a redirect carrying an error is one more way to send a
// browser somewhere, and nothing here needs it.

const (
	// authReqTTL is how long an /authorize request waits for its login.
	authReqTTL = 10 * time.Minute
	// maxAuthReqs bounds the open requests; past it new ones are refused,
	// never old ones dropped (review F1).
	maxAuthReqs = 10000
	// maxAuthReqsPerSource bounds one source's open requests (an IPv6
	// source is its /64), so one source cannot fill the table.
	maxAuthReqsPerSource = 20
	// maxStartsPerRequest bounds the provider sign-ins one authorization
	// request may start.
	maxStartsPerRequest = 3
	// maxStateLen caps the front's state.
	maxStateLen = 512
	// maxPageForm caps the login page's form body.
	maxPageForm = 8 << 10
	// authzCookieBase is the login-CSRF cookie: __Host- prefixed outside
	// DevPlaintext.
	authzCookieBase = "unheaded_authz"
)

var authorizeTotal = auto.NewCounterVec(prom.CounterOpts{
	Name: "unheaded_auth_authorize_total",
	Help: "Authorization requests and page logins at the built-in provider by result (page, bad_request, csrf, invalid, locked, busy, mfa_required, code)",
}, []string{"result"})

//go:embed static/login.js static/login.css
var pageFS embed.FS

// authReq is one /authorize request, kept until its login succeeds or it
// expires.
type authReq struct {
	client    string
	redirect  string
	state     string
	challenge string
	csrfHash  [32]byte
	expires   time.Time
	src       string // the source (sourceUnit) that opened it
	starts    int    // provider sign-ins started from it
}

// errTooManyOpen: a source has too many sign-ins open, or the table is full.
var errTooManyOpen = errors.New("too many sign-ins in progress")

// sourceUnit is the unit a source is counted in: an IPv4 address, or an
// IPv6 address's /64 (one host usually holds a whole /64).
func sourceUnit(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	a = a.Unmap()
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// authRequests holds the open requests by the SHA-256 of their id.
type authRequests struct {
	mu sync.Mutex
	m  map[string]*authReq
}

func newAuthRequests() *authRequests { return &authRequests{m: map[string]*authReq{}} }

func hashKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// random256 is 256 random bits, base64url.
func random256() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// open stores a request and returns its id and its CSRF token.
func (a *authRequests) open(r authReq, now time.Time) (string, string, error) {
	id, err := random256()
	if err != nil {
		return "", "", err
	}
	csrf, err := random256()
	if err != nil {
		return "", "", err
	}
	r.csrfHash = sha256.Sum256([]byte(csrf))
	r.expires = now.Add(authReqTTL)
	a.mu.Lock()
	defer a.mu.Unlock()
	mine := 0
	for k, v := range a.m {
		if now.After(v.expires) {
			delete(a.m, k)
			continue
		}
		if v.src == r.src {
			mine++
		}
	}
	if len(a.m) >= maxAuthReqs || mine >= maxAuthReqsPerSource {
		return "", "", errTooManyOpen
	}
	a.m[hashKey(id)] = &r
	return id, csrf, nil
}

// chargeStart counts one provider sign-in started from request id; false
// past maxStartsPerRequest.
func (a *authRequests) chargeStart(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	v, ok := a.m[hashKey(id)]
	if !ok || v.starts >= maxStartsPerRequest {
		return false
	}
	v.starts++
	return true
}

// check finds an open request whose CSRF token is csrf. It is not spent.
func (a *authRequests) check(id, csrf string, now time.Time) (authReq, bool) {
	if id == "" || len(id) > 64 || csrf == "" || len(csrf) > 64 {
		return authReq{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	v, ok := a.m[hashKey(id)]
	if !ok {
		return authReq{}, false
	}
	if now.After(v.expires) {
		delete(a.m, hashKey(id))
		return authReq{}, false
	}
	sum := sha256.Sum256([]byte(csrf))
	if subtle.ConstantTimeCompare(sum[:], v.csrfHash[:]) != 1 {
		return authReq{}, false
	}
	return *v, true
}

// spend removes a request: its login has produced a code.
func (a *authRequests) spend(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := hashKey(id)
	if _, ok := a.m[k]; !ok {
		return false
	}
	delete(a.m, k)
	return true
}

func (s *issuer) authzCookie() string {
	if s.cfg.DevPlaintext {
		return authzCookieBase
	}
	return "__Host-" + authzCookieBase
}

// single reads a query parameter that must appear exactly once.
func single(q url.Values, k string) (string, bool) {
	v := q[k]
	if len(v) != 1 {
		return "", false
	}
	return v[0], true
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// validChallenge: an S256 challenge is BASE64URL(SHA-256(verifier)), 43
// characters, no padding.
func validChallenge(c string) bool {
	if len(c) != 43 {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(c)
	return err == nil && len(b) == sha256.Size
}

// authorize is GET /authorize.
func (s *issuer) authorize(w http.ResponseWriter, r *http.Request) {
	if len(s.clients) == 0 {
		http.NotFound(w, r)
		return
	}
	refuse := func(msg string) {
		authorizeTotal.WithLabelValues("bad_request").Inc()
		s.errorPage(w, http.StatusBadRequest, msg)
	}
	q := r.URL.Query()
	cid, ok := single(q, "client_id")
	c, known := s.clients[cid]
	if !ok || !known {
		refuse("This application is not known to the sign-in service.")
		return
	}
	redirect, ok := single(q, "redirect_uri")
	if !ok || !c.redirectAllowed(redirect) {
		refuse("This application asked to return to an address it has not registered.")
		return
	}
	rt, ok1 := single(q, "response_type")
	state, ok2 := single(q, "state")
	chal, ok3 := single(q, "code_challenge")
	method, ok4 := single(q, "code_challenge_method")
	switch {
	case !ok1 || rt != "code":
		refuse("Only the authorization code flow is offered.")
	case !ok2 || state == "" || len(state) > maxStateLen || !visibleASCII(state):
		refuse("The request has no usable state.")
	case !ok3 || !ok4 || method != "S256" || !validChallenge(chal):
		refuse("The request needs a PKCE challenge with method S256.")
	default:
		id, csrf, err := s.authReqs.open(authReq{client: cid, redirect: redirect, state: state, challenge: chal, src: sourceUnit(sourceAddr(r))}, s.now())
		if errors.Is(err, errTooManyOpen) {
			authorizeTotal.WithLabelValues("too_many").Inc()
			w.Header().Set("Retry-After", "60")
			s.errorPage(w, http.StatusTooManyRequests, "Too many sign-ins are in progress from here. Finish one, or try again in a few minutes.")
			return
		}
		if err != nil {
			s.errorPage(w, http.StatusInternalServerError, "The sign-in service could not start this request.")
			return
		}
		s.setAuthzCookie(w, csrf, int(authReqTTL.Seconds()))
		authorizeTotal.WithLabelValues("page").Inc()
		s.loginPage(w, http.StatusOK, redirect, pageData{Req: id, CSRF: csrf, Client: cid})
	}
}

func (s *issuer) setAuthzCookie(w http.ResponseWriter, v string, maxAge int) {
	s.writeCookie(w, s.authzCookie(), v, maxAge)
}

// writeCookie is the one place the issuer builds a cookie: HttpOnly,
// SameSite=Lax (the provider's and the issuer's redirects are top-level
// navigations from another origin), Path=/.
func (s *issuer) writeCookie(w http.ResponseWriter, name, v string, maxAge int) {
	// #nosec G124 -- HttpOnly and SameSite=Lax always; Secure unless -dev-plaintext, the documented mode for a stack without TLS (ADR-103)
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: v, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: !s.cfg.DevPlaintext, SameSite: http.SameSiteLaxMode,
	})
}

// pageRequest is the authorization request a page post belongs to: the
// form's req and csrf fields, and a CSRF cookie equal to the csrf field.
func (s *issuer) pageRequest(r *http.Request, id, csrf string) (authReq, bool) {
	ck, err := r.Cookie(s.authzCookie())
	if err != nil || subtle.ConstantTimeCompare([]byte(ck.Value), []byte(csrf)) != 1 {
		return authReq{}, false
	}
	return s.authReqs.check(id, csrf, s.now())
}

// authorizeLogin is POST /authorize/login: the page's password form.
func (s *issuer) authorizeLogin(w http.ResponseWriter, r *http.Request) {
	if len(s.clients) == 0 {
		http.NotFound(w, r)
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" {
		authorizeTotal.WithLabelValues("bad_request").Inc()
		s.errorPage(w, http.StatusUnsupportedMediaType, "The sign-in form was not sent as a form.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPageForm)
	if err := r.ParseForm(); err != nil {
		authorizeTotal.WithLabelValues("bad_request").Inc()
		s.errorPage(w, http.StatusBadRequest, "The sign-in form could not be read.")
		return
	}
	f := r.PostForm
	id, csrf := f.Get("req"), f.Get("csrf")
	ar, ok := s.pageRequest(r, id, csrf)
	if !ok {
		authorizeTotal.WithLabelValues("csrf").Inc()
		s.errorPage(w, http.StatusBadRequest, "This sign-in form has expired or was not opened in this browser. Go back to the application and sign in again.")
		return
	}
	pd := pageData{Req: id, CSRF: csrf, Client: ar.client}
	username, password := f.Get("username"), f.Get("password")
	if username == "" || password == "" || len(username) > maxUsernameLen || len(password) > maxPasswordLen {
		authorizeTotal.WithLabelValues("bad_request").Inc()
		pd.Message = "Enter a username and a password."
		s.loginPage(w, http.StatusBadRequest, ar.redirect, pd)
		return
	}
	src := sourceAddr(r)
	u, outcome, wait := s.passwordStep(r, username, password, src)
	switch outcome {
	case pwLocked:
		authorizeTotal.WithLabelValues("locked").Inc()
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds()+0.999)))
		pd.Message = "Too many attempts. Wait a while and try again."
		s.loginPage(w, http.StatusTooManyRequests, ar.redirect, pd)
		return
	case pwBusy:
		authorizeTotal.WithLabelValues("busy").Inc()
		pd.Message = "The sign-in service is busy. Try again."
		s.loginPage(w, http.StatusServiceUnavailable, ar.redirect, pd)
		return
	case pwInvalid:
		authorizeTotal.WithLabelValues("invalid").Inc()
		pd.Message = "Wrong username or password."
		s.loginPage(w, http.StatusUnauthorized, ar.redirect, pd)
		return
	}
	now := s.now()
	roles, extra := u.roles, map[string]string(nil)
	if s.needsKey(u) {
		if len(u.keys) >= s.cfg.MFAMinKeys {
			s.lock.abandon(username, src)
			t, chal, err := s.tickets.issueBound(u.name, ar.client, hashKey(id), now)
			if err != nil {
				s.errorPage(w, http.StatusInternalServerError, "The sign-in service could not continue.")
				return
			}
			opts, err := json.Marshal(s.mfaOptions(u, chal))
			if err != nil {
				s.errorPage(w, http.StatusInternalServerError, "The sign-in service could not continue.")
				return
			}
			authorizeTotal.WithLabelValues("mfa_required").Inc()
			pd.KeyStep, pd.Ticket, pd.Options, pd.KeysNeeded = true, t, string(opts), s.cfg.MFAMinKeys
			s.loginPage(w, http.StatusOK, ar.redirect, pd)
			return
		}
		roles, extra = nil, map[string]string{"mfa": auth.MFAEnrol}
		mfaEnrolOnly.Inc()
	}
	s.lock.success(username, src)
	target, err := s.finishAuthorize(id, ar, u, roles, []string{"pwd"}, extra, now, src)
	if err != nil {
		s.errorPage(w, http.StatusBadRequest, "This sign-in form has already been used. Go back to the application and sign in again.")
		return
	}
	s.setAuthzCookie(w, "", -1)
	http.Redirect(w, r, target, http.StatusSeeOther)
}

type pageMFARequest struct {
	Req        string          `json:"req"`
	CSRF       string          `json:"csrf"`
	Ticket     string          `json:"ticket"`
	Assertions []assertionJSON `json:"assertions"`
}

// authorizeMFA is POST /authorize/mfa: the page's key step, JSON from
// login.js. The answer names where the browser goes next.
func (s *issuer) authorizeMFA(w http.ResponseWriter, r *http.Request) {
	if len(s.clients) == 0 {
		http.NotFound(w, r)
		return
	}
	failed := func(status int, result, msg string) {
		mfaTotal.WithLabelValues(result).Inc()
		writeJSON(w, status, map[string]string{"error": msg})
	}
	var req pageMFARequest
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		failed(http.StatusBadRequest, "bad_request", "invalid_request")
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMFABody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		failed(http.StatusBadRequest, "bad_request", "invalid_request")
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) || req.Ticket == "" || len(req.Ticket) > 64 || len(req.Assertions) == 0 || len(req.Assertions) > maxAssertions {
		failed(http.StatusBadRequest, "bad_request", "invalid_request")
		return
	}
	ar, ok := s.pageRequest(r, req.Req, req.CSRF)
	if !ok {
		authorizeTotal.WithLabelValues("csrf").Inc()
		failed(http.StatusBadRequest, "bad_request", "expired")
		return
	}
	now := s.now()
	tk, err := s.tickets.take(req.Ticket, now)
	switch {
	case errors.Is(err, errTicketReplayed):
		failed(http.StatusUnauthorized, "replayed", "mfa_failed")
		return
	case errors.Is(err, errTicketExpired):
		failed(http.StatusUnauthorized, "expired", "mfa_failed")
		return
	case err != nil, tk.bind != hashKey(req.Req), tk.aud != ar.client:
		failed(http.StatusUnauthorized, "failed", "mfa_failed")
		return
	}
	src := sourceAddr(r)
	u, names, outcome, wait := s.keyStep(tk, req.Assertions, src, now)
	switch outcome {
	case keyLocked:
		mfaTotal.WithLabelValues("locked").Inc()
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds()+0.999)))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "temporarily_locked"})
		return
	case keyFailed:
		failed(http.StatusUnauthorized, "failed", "mfa_failed")
		return
	case keyCounter:
		failed(http.StatusUnauthorized, "counter", "mfa_failed")
		return
	case keyServerError:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	first := tk.first
	if first == "" {
		first = "pwd"
	}
	var extra map[string]string
	if tk.assurance != "" {
		extra = map[string]string{"assurance": tk.assurance}
	}
	target, err := s.finishAuthorize(req.Req, ar, u, u.roles, []string{first, "hwk"}, extra, now, src)
	if err != nil {
		failed(http.StatusBadRequest, "bad_request", "expired")
		return
	}
	mfaTotal.WithLabelValues("ok").Inc()
	log.Info().Str("service", serviceName).Str("user", u.name).Str("client", ar.client).Strs("keys", names).Str("source", src).Msg("authorization code after a security key")
	s.setAuthzCookie(w, "", -1)
	writeJSON(w, http.StatusOK, map[string]string{"redirect": target})
}

// finishAuthorize spends the request, issues the code and returns the
// redirect URI with code and state.
func (s *issuer) finishAuthorize(id string, ar authReq, u user, roles, amr []string, extra map[string]string, now time.Time, src string) (string, error) {
	if !s.authReqs.spend(id) {
		return "", errors.New("request already spent")
	}
	code, err := s.codes.issue(codeGrant{
		client: ar.client, redirect: ar.redirect, challenge: ar.challenge,
		user: u.name, roles: roles, amr: amr, extra: extra, authTime: now,
	}, now)
	if err != nil {
		return "", err
	}
	authorizeTotal.WithLabelValues("code").Inc()
	log.Info().Str("service", serviceName).Str("user", u.name).Str("client", ar.client).Str("source", src).Msg("authorization code issued")
	q := url.Values{"code": {code}, "state": {ar.state}}
	return s.registeredRedirect(ar) + "?" + q.Encode(), nil
}

// pageData fills the login page.
type pageData struct {
	Base       string
	Req        string
	CSRF       string
	Client     string
	Message    string
	KeyStep    bool
	Ticket     string
	Options    string
	KeysNeeded int
	Providers  []pageProvider
}

// pageProvider is one "Sign in with" button.
type pageProvider struct {
	ID, Label string
}

var pageTmpl = template.Must(template.New("page").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
<title>Sign in</title>
<link rel="stylesheet" href="{{.Base}}/authorize/static/login.css">
</head>
<body>
<main>
<h1>Sign in</h1>
{{if .Client}}<p class="client">to <strong>{{.Client}}</strong></p>{{end}}
{{if .Message}}<p class="message" role="alert">{{.Message}}</p>{{end}}
{{if .KeyStep}}
<section id="keystep" data-endpoint="{{.Base}}/authorize/mfa" data-req="{{.Req}}" data-csrf="{{.CSRF}}" data-ticket="{{.Ticket}}" data-options="{{.Options}}" data-keys="{{.KeysNeeded}}">
<p>Touch your security key{{if gt .KeysNeeded 1}}s ({{.KeysNeeded}} different keys){{end}}.</p>
<p class="message" id="keystatus" role="status"></p>
<button type="button" id="keyretry">Try the key again</button>
</section>
<script src="{{.Base}}/authorize/static/login.js"></script>
{{else if .Req}}
<form method="post" action="{{.Base}}/authorize/login" autocomplete="on">
<input type="hidden" name="req" value="{{.Req}}">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<label>Username <input name="username" autocomplete="username" required maxlength="64"></label>
<label>Password <input name="password" type="password" autocomplete="current-password" required maxlength="1024"></label>
<button type="submit">Sign in</button>
</form>
{{range .Providers}}
<form method="post" action="{{$.Base}}/federation/{{.ID}}/start" class="provider">
<input type="hidden" name="req" value="{{$.Req}}">
<input type="hidden" name="csrf" value="{{$.CSRF}}">
<button type="submit">Sign in with {{.Label}}</button>
</form>
{{end}}
{{end}}
</main>
</body>
</html>
`))

// pageCSP lets the page load its own script and style, post its form to
// the issuer, and follow the issuer's redirect to the client's registered
// origin (form-action covers the redirect after a form post).
func (s *issuer) pageCSP(redirect string) string {
	formAction := "'self'"
	if u, err := url.Parse(redirect); err == nil && u.Scheme != "" && u.Host != "" {
		formAction += " " + u.Scheme + "://" + u.Host
	}
	for _, o := range s.providerOrigins() {
		formAction += " " + o
	}
	return "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; form-action " + formAction + "; frame-ancestors 'none'; base-uri 'none'"
}

func (s *issuer) loginPage(w http.ResponseWriter, status int, redirect string, pd pageData) {
	pd.Base = s.cfg.IssuerURL
	if pd.Req != "" && !pd.KeyStep {
		pd.Providers = s.pageProviders()
	}
	h := w.Header()
	h.Set("Content-Security-Policy", s.pageCSP(redirect))
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	w.WriteHeader(status)
	if err := pageTmpl.Execute(w, pd); err != nil {
		log.Warn().Err(err).Str("service", serviceName).Msg("login page")
	}
}

func (s *issuer) errorPage(w http.ResponseWriter, status int, msg string) {
	s.loginPage(w, status, "", pageData{Message: msg})
}

// pageStatic serves login.js and login.css.
func (s *issuer) pageStatic(w http.ResponseWriter, r *http.Request) {
	name, ctype := "", ""
	switch r.PathValue("file") {
	case "login.js":
		name, ctype = "static/login.js", "text/javascript; charset=utf-8"
	case "login.css":
		name, ctype = "static/login.css", "text/css; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	b, err := pageFS.ReadFile(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	_, _ = w.Write(b)
}

// registeredRedirect is the request's redirect URI as the clients file
// has it: the browser is only ever sent to a string from that file, never
// to one a request carried (it was checked equal at /authorize; this makes
// the provenance plain, to readers and to gosec's taint analysis).
func (s *issuer) registeredRedirect(ar authReq) string {
	for _, u := range s.clients[ar.client].RedirectURIs {
		if u == ar.redirect {
			return u
		}
	}
	return ""
}

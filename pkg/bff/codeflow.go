// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// The code flow (S-FEDERATE Phase 2, ADR-158 build order 1). With
// AUTH_BFF_FLOW=code a front no longer takes a password: GET /auth/start
// sends the browser to the issuer's /authorize with a state and an S256
// challenge, and GET /auth/callback redeems the code at the issuer's
// /token with the verifier and this front's service token, then makes the
// session exactly as a password login does. The password path stays the
// default until a deployment switches.

const (
	// FlowPassword is today's login: the front posts the password.
	FlowPassword = "password"
	// FlowCode is the authorization code flow at the issuer's page.
	FlowCode = "code"
	// EnvFlow chooses the flow; anything but the two values refuses New.
	EnvFlow = "AUTH_BFF_FLOW"
	// EnvRedirectURI is this front's /auth/callback as the issuer has it
	// registered (clients.yaml): absolute https.
	EnvRedirectURI = "AUTH_BFF_REDIRECT_URI"

	// issuerIdentity is the issuer's service identity: the audience of the
	// service token a front shows at /token.
	issuerIdentity = "unheaded-auth"

	loginCookieBase = "unheaded_login_"
	loginStateTTL   = 10 * time.Minute
	maxLoginStates  = 10000
	// maxLoginStatesPerClient bounds one client address's open logins;
	// past either bound /auth/start refuses, never dropping another
	// browser's (review F1).
	maxLoginStatesPerClient = 20
	maxReturnPath           = 2048
	maxDiscovery            = 64 << 10
	maxTokenReply           = 64 << 10
)

// loginState is one browser's way out to the issuer, kept here; the
// browser's cookie holds only a random handle to it.
type loginState struct {
	state, verifier, ret string
	client               string
	expires              time.Time
}

type loginStates struct {
	mu sync.Mutex
	m  map[string]loginState
}

func newLoginStates() *loginStates { return &loginStates{m: map[string]loginState{}} }

func handleKey(h string) string {
	sum := sha256.Sum256([]byte(h))
	return hex.EncodeToString(sum[:])
}

func (ls *loginStates) put(handle string, s loginState, now time.Time) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	mine := 0
	for k, v := range ls.m {
		if now.After(v.expires) {
			delete(ls.m, k)
			continue
		}
		if v.client == s.client {
			mine++
		}
	}
	if len(ls.m) >= maxLoginStates || mine >= maxLoginStatesPerClient {
		return false
	}
	ls.m[handleKey(handle)] = s
	return true
}

// take removes and returns the state for handle: one use, whatever the
// outcome.
func (ls *loginStates) take(handle string, now time.Time) (loginState, bool) {
	if handle == "" || len(handle) > 64 {
		return loginState{}, false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	k := handleKey(handle)
	s, ok := ls.m[k]
	delete(ls.m, k)
	if !ok || now.After(s.expires) {
		return loginState{}, false
	}
	return s, true
}

func random32() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// checkFrontRedirect: this front's callback, absolute https (http only in
// the development mode), no credentials, no fragment.
func checkFrontRedirect(raw string, dev bool) error {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return fmt.Errorf("bff: %s %q is not a URL", EnvRedirectURI, raw)
	}
	if !(u.Scheme == "https" || (dev && u.Scheme == "http")) || u.Host == "" || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("bff: %s %q: want an absolute https URL with no credentials or fragment", EnvRedirectURI, raw)
	}
	return nil
}

// discoverEndpoints reads the issuer's discovery document once: it must
// name the same issuer and offer the code flow, with both endpoints on the
// issuer's own origin.
func (b *BFF) discoverEndpoints() error {
	ctx, cancel := context.WithTimeout(context.Background(), issuerTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("bff: issuer discovery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bff: issuer discovery: status %d", resp.StatusCode)
	}
	var d struct {
		Issuer        string `json:"issuer"`
		Authorization string `json:"authorization_endpoint"`
		Token         string `json:"token_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDiscovery)).Decode(&d); err != nil {
		return fmt.Errorf("bff: issuer discovery: %w", err)
	}
	if strings.TrimRight(d.Issuer, "/") != b.issuer {
		return fmt.Errorf("bff: issuer discovery names %q, configured %q", d.Issuer, b.issuer)
	}
	iu, err := url.Parse(b.issuer)
	if err != nil {
		return err
	}
	for name, e := range map[string]string{"authorization_endpoint": d.Authorization, "token_endpoint": d.Token} {
		u, err := url.Parse(e)
		if err != nil || e == "" || u.Scheme != iu.Scheme || u.Host != iu.Host || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("bff: issuer discovery: %s %q is not on the issuer's origin (%s=code needs an issuer with clients)", name, e, EnvFlow)
		}
	}
	b.authorizeURL, b.tokenURL = d.Authorization, d.Token
	return nil
}

func (b *BFF) codeFlow() bool { return b.cfg.Flow == FlowCode }

func (b *BFF) loginCookieName() string {
	n := loginCookieBase + strings.ReplaceAll(b.cfg.ServiceName, "-", "_")
	if b.cfg.DevPlaintext {
		return n
	}
	return "__Host-" + n
}

// setLoginCookie: SameSite=Lax, since the callback is a top-level
// navigation from the issuer's origin and a Strict cookie would not come
// with it.
func (b *BFF) setLoginCookie(w http.ResponseWriter, v string, maxAge int) {
	b.writeCookie(w, b.loginCookieName(), v, maxAge, http.SameSiteLaxMode)
}

// safeReturn keeps a return path on this front's own origin: a path that
// starts with one slash, with no backslash and no control character;
// anything else is "/".
func safeReturn(p string) string {
	if p == "" || len(p) > maxReturnPath || p[0] != '/' || strings.HasPrefix(p, "//") || strings.ContainsRune(p, '\\') {
		return "/"
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return "/"
		}
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	return p
}

// start is GET /auth/start?return=/path. HEAD answers 200 and begins nothing.
func (b *BFF) start(w http.ResponseWriter, r *http.Request) {
	if !b.codeFlow() {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	if r.Method == http.MethodHead {
		// A link checker's question: no login is begun, so none is counted.
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		return
	}
	if b.unknownRoad(r) {
		b.logUnknownRoad(r)
		callbackRefused(w, http.StatusForbidden, "Sign-in refused: "+unknownProxyLine+".")
		return
	}
	handle, err1 := random32()
	state, err2 := random32()
	verifier, err3 := random32()
	if err := errors.Join(err1, err2, err3); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	now := b.now()
	if !b.states.put(handle, loginState{state: state, verifier: verifier, ret: safeReturn(r.URL.Query().Get("return")), client: clientAddr(r), expires: now.Add(loginStateTTL)}, now) {
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too_many_logins_in_progress"})
		return
	}
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {b.cfg.ServiceName},
		"redirect_uri":          {b.cfg.RedirectURI},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"scope":                 {"openid"},
	}
	b.setLoginCookie(w, handle, int(loginStateTTL.Seconds()))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, b.authorizeURL+"?"+q.Encode(), http.StatusSeeOther)
}

func callbackRefused(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg+"\n")
}

// callback is GET /auth/callback?code&state.
func (b *BFF) callback(w http.ResponseWriter, r *http.Request) {
	if !b.codeFlow() {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	if b.unknownRoad(r) {
		b.logUnknownRoad(r)
		callbackRefused(w, http.StatusForbidden, "Sign-in refused: "+unknownProxyLine+".")
		return
	}
	client := clientAddr(r)
	ck, err := r.Cookie(b.loginCookieName())
	if err != nil {
		callbackRefused(w, http.StatusBadRequest, "Sign-in failed: this browser did not start it here. Go back and log in again.")
		return
	}
	// The state goes whatever happens next: one use.
	ls, ok := b.states.take(ck.Value, b.now())
	b.setLoginCookie(w, "", -1)
	q := r.URL.Query()
	switch {
	case !ok:
		log.Warn().Str("service", b.cfg.ServiceName).Str("source", client).Msg("bff: login callback with an unknown, used or expired state")
		callbackRefused(w, http.StatusBadRequest, "Sign-in failed: the attempt expired or was used. Go back and log in again.")
		return
	case q.Get("error") != "":
		log.Warn().Str("service", b.cfg.ServiceName).Str("source", client).Str("error", truncate(q.Get("error"), 64)).Msg("bff: the issuer refused the login")
		callbackRefused(w, http.StatusBadRequest, "Sign-in was refused. Go back and log in again.")
		return
	case len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(ls.state)) != 1:
		log.Warn().Str("service", b.cfg.ServiceName).Str("source", client).Msg("bff: login callback state does not match this browser's")
		callbackRefused(w, http.StatusBadRequest, "Sign-in failed: the answer does not belong to this browser. Go back and log in again.")
		return
	case len(q["code"]) != 1 || q.Get("code") == "" || len(q.Get("code")) > 512:
		callbackRefused(w, http.StatusBadRequest, "Sign-in failed. Go back and log in again.")
		return
	}
	tok, status := b.redeem(r.Context(), q.Get("code"), ls.verifier)
	if status != http.StatusOK {
		log.Warn().Str("service", b.cfg.ServiceName).Str("source", client).Int("status", status).Msg("bff: the issuer did not redeem the code")
		callbackRefused(w, http.StatusBadGateway, "Sign-in failed at the sign-in service. Go back and log in again.")
		return
	}
	// The session is made by the same code as a password login; its JSON
	// answer is caught here, and the browser is sent back instead.
	rec := &captureWriter{h: http.Header{}, code: http.StatusOK}
	b.finishLogin(rec, r, issuerReply{AccessToken: tok}, client)
	if rec.code != http.StatusOK {
		callbackRefused(w, rec.code, "Sign-in succeeded but no session could be made. Try again later.")
		return
	}
	for _, c := range rec.h.Values("Set-Cookie") {
		w.Header().Add("Set-Cookie", c)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, ls.ret, http.StatusSeeOther)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// redeem posts the code to the issuer's /token with this front's service
// token and returns the access token.
func (b *BFF) redeem(ctx context.Context, code, verifier string) (string, int) {
	authz, err := b.cfg.Minter.AuthorizationHeader(issuerIdentity)
	if err != nil {
		log.Error().Err(err).Str("service", b.cfg.ServiceName).Msg("bff: cannot mint the service token for /token")
		return "", http.StatusInternalServerError
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {b.cfg.RedirectURI}, "code_verifier": {verifier}}
	req, err := http.NewRequestWithContext(context.WithoutCancel(ctx), http.MethodPost, b.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", http.StatusInternalServerError
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", authz)
	resp, err := b.client.Do(req)
	if err != nil {
		return "", http.StatusBadGateway
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenReply)).Decode(&out); err != nil || out.AccessToken == "" {
		return "", http.StatusBadGateway
	}
	return out.AccessToken, http.StatusOK
}

// captureWriter keeps what finishLogin answers: its status and headers
// (the session cookie); the JSON body is dropped.
type captureWriter struct {
	h    http.Header
	code int
}

func (c *captureWriter) Header() http.Header         { return c.h }
func (c *captureWriter) Write(p []byte) (int, error) { return len(p), nil }
func (c *captureWriter) WriteHeader(code int)        { c.code = code }

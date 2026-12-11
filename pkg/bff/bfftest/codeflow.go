// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bfftest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
)

// The code flow of unheaded-auth as a provider to the fronts (S-FEDERATE
// Phase 1), as small as a front's tests need: GET /authorize answers at
// once with a code for CodeUser (no page: the issuer's own page is tested
// with the issuer), POST /token checks the front's service token, the
// code's one use, the redirect URI and the PKCE verifier.

// CodeFlow is the provider half of a test issuer.
type CodeFlow struct {
	is        *Issuer
	fronts    *auth.EdDSAVerifier
	redirects map[string]string // registered redirect URIs, as the issuer's clients file has them
	user      atomic.Value      // string
	amr       atomic.Value      // []string
	errParam  atomic.Value      // string: answer /authorize with error=this
	// Authorizes and Redeems count /authorize and good /token calls.
	Authorizes atomic.Int64
	Redeems    atomic.Int64
	// LastAuthorize is the last /authorize query.
	LastAuthorize atomic.Value // url.Values
}

type grant struct {
	client, redirect, challenge, user string
	amr                               []string
	used                              bool
}

// EnableCodeFlow switches the code flow on: fronts prove themselves at
// /token with service tokens their keys in trustDir verify.
func (is *Issuer) EnableCodeFlow(t testing.TB, trustDir string, fronts ...string) *CodeFlow {
	t.Helper()
	td, err := auth.NewTrustDir(trustDir)
	if err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewEdDSAVerifier(auth.EdDSAVerifierConfig{Trust: td, Issuer: auth.EdDSAServiceIssuer, Audience: "unheaded-auth", AllowCallers: fronts})
	if err != nil {
		t.Fatal(err)
	}
	cf := &CodeFlow{is: is, fronts: v, redirects: map[string]string{}}
	cf.user.Store("")
	cf.amr.Store([]string{"pwd"})
	cf.errParam.Store("")
	is.mu.Lock()
	is.code = cf
	is.grants = map[string]*grant{}
	is.mu.Unlock()
	return cf
}

// AllowRedirect registers a front's redirect URI; /authorize refuses any
// other, as the issuer's clients file does. Call it before the first login.
func (cf *CodeFlow) AllowRedirect(uri string) {
	cf.is.mu.Lock()
	cf.redirects[uri] = uri
	cf.is.mu.Unlock()
}

// LogIn makes /authorize answer with a code for user, with amr.
func (cf *CodeFlow) LogIn(user string, amr ...string) {
	cf.user.Store(user)
	if len(amr) == 0 {
		amr = []string{"pwd"}
	}
	cf.amr.Store(amr)
}

// Fail makes /authorize answer with error=code instead.
func (cf *CodeFlow) Fail(code string) { cf.errParam.Store(code) }

func (is *Issuer) authorize(w http.ResponseWriter, r *http.Request) {
	is.mu.Lock()
	cf := is.code
	is.mu.Unlock()
	if cf == nil {
		http.NotFound(w, r)
		return
	}
	cf.Authorizes.Add(1)
	q := r.URL.Query()
	cf.LastAuthorize.Store(q)
	is.mu.Lock()
	redirect, registered := cf.redirects[q.Get("redirect_uri")]
	is.mu.Unlock()
	state := q.Get("state")
	if !registered || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || state == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if e, _ := cf.errParam.Load().(string); e != "" {
		http.Redirect(w, r, redirect+"?"+url.Values{"error": {e}, "state": {state}}.Encode(), http.StatusSeeOther)
		return
	}
	user, _ := cf.user.Load().(string)
	if _, ok := is.userRoles(user); !ok {
		http.Error(w, "no user", http.StatusBadRequest)
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	code := base64.RawURLEncoding.EncodeToString(b)
	amr, _ := cf.amr.Load().([]string)
	is.mu.Lock()
	is.grants[code] = &grant{client: q.Get("client_id"), redirect: redirect, challenge: q.Get("code_challenge"), user: user, amr: amr}
	is.mu.Unlock()
	http.Redirect(w, r, redirect+"?"+url.Values{"code": {code}, "state": {state}}.Encode(), http.StatusSeeOther)
}

func (is *Issuer) userRoles(name string) ([]string, bool) {
	is.mu.Lock()
	defer is.mu.Unlock()
	u, ok := is.users[name]
	return u.roles, ok
}

func (is *Issuer) token(w http.ResponseWriter, r *http.Request) {
	is.mu.Lock()
	cf := is.code
	is.mu.Unlock()
	if cf == nil {
		http.NotFound(w, r)
		return
	}
	id, err := cf.fronts.Authenticate(r.Context(), r)
	if err != nil {
		httputil.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	if r.ParseForm() != nil || r.PostForm.Get("grant_type") != "authorization_code" {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	f := r.PostForm
	is.mu.Lock()
	g, ok := is.grants[f.Get("code")]
	bad := !ok || g.used || g.client != id.ServiceSubject() || g.redirect != f.Get("redirect_uri")
	if ok {
		g.used = true
	}
	is.mu.Unlock()
	sum := sha256.Sum256([]byte(f.Get("code_verifier")))
	if bad || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	roles, _ := is.userRoles(g.user)
	tok, err := is.sign(g.user, g.client, is.Lifetime, roles, g.amr...)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	cf.Redeems.Add(1)
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": int(is.Lifetime.Seconds())})
}

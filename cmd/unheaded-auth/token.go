// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// POST /token: the front redeems a code (authorize.go) for the Kingdom
// access token, proving itself with its own service token (Step 20: no
// client secret exists anywhere) and the code with its PKCE verifier.

const (
	// codeTTL is a code's life (RFC 6749 recommends at most 10 minutes;
	// a front redeems at once).
	codeTTL = 60 * time.Second
	// maxCodes bounds the table; the oldest goes past it.
	maxCodes = 10000
	// maxTokenForm caps the /token body.
	maxTokenForm = 4 << 10
)

var codesTotal = auto.NewCounterVec(prom.CounterOpts{
	Name: "unheaded_auth_codes_total",
	Help: "Authorization codes redeemed at /token by result (ok, invalid_client, wrong_client, unknown, replayed, expired, mismatch, bad_request)",
}, []string{"result"})

// codeGrant is what a code stands for.
type codeGrant struct {
	client    string
	redirect  string
	challenge string
	user      string
	roles     []string
	amr       []string
	extra     map[string]string
	authTime  time.Time
	expires   time.Time
	used      bool
}

// codes holds issued codes by their SHA-256: the code itself is never
// kept.
type codes struct {
	mu sync.Mutex
	m  map[string]*codeGrant
}

func newCodes() *codes { return &codes{m: map[string]*codeGrant{}} }

func (c *codes) issue(g codeGrant, now time.Time) (string, error) {
	code, err := random256()
	if err != nil {
		return "", err
	}
	g.expires, g.used = now.Add(codeTTL), false
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.m {
		if now.After(v.expires) {
			delete(c.m, k)
		}
	}
	if len(c.m) >= maxCodes {
		var oldest string
		var at time.Time
		for k, v := range c.m {
			if oldest == "" || v.expires.Before(at) {
				oldest, at = k, v.expires
			}
		}
		delete(c.m, oldest)
	}
	c.m[hashKey(code)] = &g
	return code, nil
}

var (
	errCodeUnknown  = errors.New("unknown code")
	errCodeReplayed = errors.New("code used already")
	errCodeExpired  = errors.New("code expired")
	errCodeClient   = errors.New("code belongs to another client")
)

// take spends a code for client: good once, whatever comes after. A code
// held by another client is refused without being spent, so a front that
// is not its owner cannot burn it.
func (c *codes) take(code, client string, now time.Time) (codeGrant, error) {
	if code == "" || len(code) > 64 {
		return codeGrant{}, errCodeUnknown
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	k := hashKey(code)
	v, ok := c.m[k]
	switch {
	case !ok:
		return codeGrant{}, errCodeUnknown
	case v.client != client:
		return codeGrant{}, errCodeClient
	case v.used:
		return *v, errCodeReplayed
	case now.After(v.expires):
		delete(c.m, k)
		return codeGrant{}, errCodeExpired
	}
	v.used = true // kept until it expires, so a second use reads as a replay
	return *v, nil
}

// validVerifier: RFC 7636 section 4.1, 43 to 128 unreserved characters.
func validVerifier(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

// pkceMatches: BASE64URL(SHA-256(verifier)) == challenge.
func pkceMatches(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

func oauthError(w http.ResponseWriter, status int, code string) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="unheaded-auth"`)
	}
	writeJSON(w, status, map[string]string{"error": code})
}

// token is POST /token.
func (s *issuer) token(w http.ResponseWriter, r *http.Request) {
	if len(s.clients) == 0 || s.fronts == nil {
		http.NotFound(w, r)
		return
	}
	// The caller first: nothing about a code is looked at for a caller that
	// is not a front, so a stranger can neither spend nor probe one.
	id, err := s.fronts.Authenticate(r.Context(), r)
	if err != nil || id == nil {
		codesTotal.WithLabelValues("invalid_client").Inc()
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	front := id.ServiceSubject()
	if _, ok := s.clients[front]; !ok {
		codesTotal.WithLabelValues("invalid_client").Inc()
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" {
		codesTotal.WithLabelValues("bad_request").Inc()
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTokenForm)
	if err := r.ParseForm(); err != nil {
		codesTotal.WithLabelValues("bad_request").Inc()
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	f := r.PostForm
	for _, k := range []string{"grant_type", "code", "redirect_uri", "code_verifier"} {
		if len(f[k]) != 1 {
			codesTotal.WithLabelValues("bad_request").Inc()
			oauthError(w, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	if f.Get("grant_type") != "authorization_code" {
		codesTotal.WithLabelValues("bad_request").Inc()
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	now := s.now()
	g, err := s.codes.take(f.Get("code"), front, now)
	switch {
	case errors.Is(err, errCodeClient):
		codesTotal.WithLabelValues("wrong_client").Inc()
		log.Warn().Str("service", serviceName).Str("client", front).Msg("a front presented another front's authorization code")
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	case errors.Is(err, errCodeReplayed):
		// The token the first use produced cannot be called back (it is a
		// signed, self-contained token): the replay is said loudly instead.
		codesTotal.WithLabelValues("replayed").Inc()
		log.Error().Str("service", serviceName).Str("client", front).Str("user", g.user).Str("event", "auth.code_replayed").
			Msg("an authorization code was presented twice: a stolen code or a retrying front; the first token stands until it expires")
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	case errors.Is(err, errCodeExpired):
		codesTotal.WithLabelValues("expired").Inc()
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	case err != nil:
		codesTotal.WithLabelValues("unknown").Inc()
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	v := f.Get("code_verifier")
	if f.Get("redirect_uri") != g.redirect || !validVerifier(v) || !pkceMatches(v, g.challenge) {
		codesTotal.WithLabelValues("mismatch").Inc()
		log.Warn().Str("service", serviceName).Str("client", front).Str("user", g.user).Msg("authorization code refused: redirect URI or PKCE verifier does not match")
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	tok, err := s.signTokenAt(g.user, g.client, g.roles, g.amr, g.extra, now, g.authTime)
	if err != nil {
		log.Error().Err(err).Str("service", serviceName).Msg("sign token")
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	codesTotal.WithLabelValues("ok").Inc()
	tokensIssued.Inc()
	log.Info().Str("service", serviceName).Str("user", g.user).Str("aud", g.client).Strs("amr", slices.Clone(g.amr)).Msg("token issued for an authorization code")
	writeJSON(w, http.StatusOK, map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": int(tokenLifetime.Seconds())})
}

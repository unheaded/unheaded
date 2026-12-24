// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

// Package bfftest is an OIDC issuer on loopback shaped like unheaded-auth
// (discovery, JWKS, POST /login), for tests of a backend-for-frontend.
// Keys and passwords are generated at run time. Tests only.
package bfftest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
)

// Issuer is a test issuer. URL is its issuer URL (the tokens' iss).
type Issuer struct {
	URL string

	// Logins counts POST /login requests.
	Logins atomic.Int64
	// ForceStatus, when non-zero, answers every login with that status.
	ForceStatus atomic.Int64
	// Lifetime is the minted token lifetime (default 15 minutes).
	Lifetime time.Duration

	audiences []string

	// MFALogins counts POST /login/mfa; Enrols counts enrolment calls.
	MFALogins atomic.Int64
	Enrols    atomic.Int64

	tickets map[string]string // ticket -> user (one use)
	mu      sync.Mutex
	priv    ed25519.PrivateKey
	kid     string
	users   map[string]user

	code   *CodeFlow         // the provider half, nil until EnableCodeFlow
	grants map[string]*grant // codes of the provider half
}

type user struct {
	password string
	roles    []string
	key      bool // needs a security key after the password (ADR-157)
	// keyNames, when named, is /login's key_names after a right password,
	// as the real issuer says it for a user who needs a key.
	keyNames []string
	// belowFloor: /login says the password is shorter than asked for now.
	belowFloor bool
	named      bool
}

// GoodAssertion is the client_data_json the test issuer takes as a good
// security key assertion; anything else fails the second step.
const GoodAssertion = "Z29vZA" // base64url of "good"

// NewIssuer starts an issuer that mints tokens for the given audiences.
func NewIssuer(t testing.TB, audiences ...string) *Issuer {
	t.Helper()
	return NewIssuerTLS(t, nil, audiences...)
}

// NewIssuerTLS is NewIssuer served over TLS with cfg (nil: plain http).
func NewIssuerTLS(t testing.TB, cfg *tls.Config, audiences ...string) *Issuer {
	t.Helper()
	is := &Issuer{audiences: audiences, users: map[string]user{}, tickets: map[string]string{}, Lifetime: 15 * time.Minute}
	is.RotateKey(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		d := map[string]any{"issuer": is.URL, "jwks_uri": is.URL + "/jwks.json"}
		is.mu.Lock()
		if is.code != nil {
			d["authorization_endpoint"] = is.URL + "/authorize"
			d["token_endpoint"] = is.URL + "/token"
			d["response_types_supported"] = []string{"code"}
			d["code_challenge_methods_supported"] = []string{"S256"}
		}
		is.mu.Unlock()
		httputil.WriteJSON(w, http.StatusOK, d)
	})
	mux.HandleFunc("GET /authorize", is.authorize)
	mux.HandleFunc("POST /token", is.token)
	mux.HandleFunc("GET /jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		is.mu.Lock()
		pub, ok := is.priv.Public().(ed25519.PublicKey)
		if !ok {
			is.mu.Unlock()
			http.Error(w, "signing key is not Ed25519", http.StatusInternalServerError)
			return
		}
		kid := is.kid
		is.mu.Unlock()
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
			"kty": "OKP", "crv": "Ed25519", "kid": kid, "use": "sig", "alg": auth.AlgEdDSA,
			"x": base64.RawURLEncoding.EncodeToString(pub),
		}}})
	})
	mux.HandleFunc("POST /login", is.login)
	mux.HandleFunc("POST /login/mfa", is.loginMFA)
	mux.HandleFunc("POST /mfa/enrol/begin", is.enrol)
	mux.HandleFunc("POST /mfa/enrol/finish", is.enrol)
	srv := httptest.NewUnstartedServer(mux)
	if cfg != nil {
		srv.TLS = cfg
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	is.URL = srv.URL
	return is
}

// RotateKey replaces the signing key; tokens signed by the old one no
// longer verify once a verifier refetches the JWKS.
func (is *Issuer) RotateKey(t testing.TB) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	is.mu.Lock()
	is.priv, is.kid = priv, auth.KeyID(pub)
	is.mu.Unlock()
}

// AddUser creates a user with roles and returns its random password.
func (is *Issuer) AddUser(t testing.TB, name string, roles ...string) string {
	t.Helper()
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	pw := base64.RawURLEncoding.EncodeToString(b)
	is.mu.Lock()
	is.users[name] = user{password: pw, roles: roles}
	is.mu.Unlock()
	return pw
}

// SetBelowFloor makes /login say, after a right password, that it is shorter
// than the issuer asks for now ("password_below_floor").
func (is *Issuer) SetBelowFloor(name string) {
	is.mu.Lock()
	defer is.mu.Unlock()
	u := is.users[name]
	u.belowFloor = true
	is.users[name] = u
}

// SetKeyNames makes /login name these enrolled keys for name after a right
// password ("key_names"); with no names, an empty list.
func (is *Issuer) SetKeyNames(name string, names ...string) {
	is.mu.Lock()
	defer is.mu.Unlock()
	u := is.users[name]
	u.keyNames, u.named = append([]string{}, names...), true
	is.users[name] = u
}

// AddKeyUser is AddUser for a user who needs a security key: /login answers
// mfa_required with a ticket, and /login/mfa takes GoodAssertion.
func (is *Issuer) AddKeyUser(t testing.TB, name string, roles ...string) string {
	t.Helper()
	pw := is.AddUser(t, name, roles...)
	is.mu.Lock()
	u := is.users[name]
	u.key = true
	is.users[name] = u
	is.mu.Unlock()
	return pw
}

// Token mints a token as the issuer would at login.
func (is *Issuer) Token(t testing.TB, sub, aud string, life time.Duration, roles ...string) string {
	t.Helper()
	tok, err := is.sign(sub, aud, life, roles)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (is *Issuer) sign(sub, aud string, life time.Duration, roles []string, amr ...string) (string, error) {
	is.mu.Lock()
	priv, kid := is.priv, is.kid
	is.mu.Unlock()
	now := time.Now()
	return auth.SignEdDSA(priv, kid, &auth.JWTClaims{
		Sub: sub, Iss: is.URL, Aud: aud, Iat: now.Unix(), Nbf: now.Unix(), Exp: now.Add(life).Unix(), Roles: roles,
		Amr: amr, AuthTime: now.Unix(),
	})
}

func (is *Issuer) loginMFA(w http.ResponseWriter, r *http.Request) {
	is.MFALogins.Add(1)
	var req struct {
		Ticket     string `json:"ticket"`
		Assertions []struct {
			ID                string `json:"id"`
			ClientDataJSON    string `json:"client_data_json"`
			AuthenticatorData string `json:"authenticator_data"`
			Signature         string `json:"signature"`
		} `json:"assertions"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	is.mu.Lock()
	entry, ok := is.tickets[req.Ticket]
	delete(is.tickets, req.Ticket)
	name, aud, _ := strings.Cut(entry, "\x00")
	u := is.users[name]
	is.mu.Unlock()
	if !ok || len(req.Assertions) == 0 || req.Assertions[0].ClientDataJSON != GoodAssertion {
		httputil.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "mfa_failed"})
		return
	}
	tok, err := is.sign(name, aud, is.Lifetime, u.roles, "pwd", "hwk")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": int(is.Lifetime.Seconds())})
}

// enrol stands in for /mfa/enrol/begin and /finish: a bearer token and a
// body are needed; begin answers options and a ticket, finish the name.
func (is *Issuer) enrol(w http.ResponseWriter, r *http.Request) {
	is.Enrols.Add(1)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		httputil.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return
	}
	var req map[string]any
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/begin") {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"enrol_ticket": "enrol-1", "public_key": map[string]any{"challenge": "Y3JlYXRl"}})
		return
	}
	if req["enrol_ticket"] != "enrol-1" {
		httputil.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "enrol_refused"})
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"enrolled": req["name"]})
}

func (is *Issuer) login(w http.ResponseWriter, r *http.Request) {
	is.Logins.Add(1)
	if st := is.ForceStatus.Load(); st != 0 {
		w.WriteHeader(int(st))
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Audience string `json:"audience"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if r.Header.Get("Content-Type") != "application/json" || dec.Decode(&req) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	aud := ""
	for _, a := range is.audiences {
		if a == req.Audience {
			aud = a
		}
	}
	if aud == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	is.mu.Lock()
	u, ok := is.users[req.Username]
	is.mu.Unlock()
	if !ok || subtle.ConstantTimeCompare([]byte(u.password), []byte(req.Password)) != 1 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_credentials"}`))
		return
	}
	if u.key {
		b := make([]byte, 12)
		if _, err := rand.Read(b); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		ticket := base64.RawURLEncoding.EncodeToString(b)
		is.mu.Lock()
		is.tickets[ticket] = req.Username + "\x00" + aud
		is.mu.Unlock()
		answer := map[string]any{"mfa_required": true, "ticket": ticket, "keys_needed": 1,
			"public_key": map[string]any{"challenge": "Y2hhbGxlbmdl", "rpId": "demo.unheaded.org"}}
		if u.named {
			answer["key_names"] = u.keyNames
		}
		httputil.WriteJSON(w, http.StatusOK, answer)
		return
	}
	tok, err := is.sign(req.Username, aud, is.Lifetime, u.roles, "pwd")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	answer := map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": int(is.Lifetime.Seconds())}
	if u.named {
		answer["key_names"] = u.keyNames
	}
	if u.belowFloor {
		answer["password_below_floor"] = true
	}
	httputil.WriteJSON(w, http.StatusOK, answer)
}

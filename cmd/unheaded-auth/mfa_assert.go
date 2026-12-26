// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/webauthn"
)

// A security key touch for one action, asked by a service (ADR-157 section
// 3; S-KEY-GATE Phase 8). zhen-agentd builds a 32-byte challenge from the
// revert it is about to do and asks here for the user's key options
// (POST /mfa/assert/begin); the browser signs that challenge, and the
// service brings the assertion back (POST /mfa/assert/verify). The issuer
// checks it as it checks a login's: the user's own enrolled key, its UV
// rule, the RP ID and origins, the counter. Only callers named in
// AUTH_MFA_VERIFIERS, with a service token for this issuer, may ask; a
// user's token never may. Each begun challenge is good once, for two
// minutes, for the caller and user that began it.

const (
	assertTTL      = 2 * time.Minute
	maxAsserts     = 1000
	assertChalSize = 32
	maxAssertBody  = 16 << 10
)

type assertOpen struct {
	user    string
	caller  string
	mark    string // the user's factorMark when it was begun
	expires time.Time
}

type openAsserts struct {
	mu sync.Mutex
	m  map[string]assertOpen // by challenge
}

func newOpenAsserts() *openAsserts { return &openAsserts{m: map[string]assertOpen{}} }

var errAssertsFull = errors.New("too many open key checks")

func (o *openAsserts) open(chal []byte, a assertOpen, now time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, v := range o.m {
		if now.After(v.expires) {
			delete(o.m, k)
		}
	}
	if _, dup := o.m[string(chal)]; dup {
		return errors.New("challenge already open")
	}
	if len(o.m) >= maxAsserts {
		return errAssertsFull
	}
	o.m[string(chal)] = a
	return nil
}

// take spends an open challenge: once, for the same caller and user.
func (o *openAsserts) take(chal []byte, user, caller string, now time.Time) (assertOpen, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	a, ok := o.m[string(chal)]
	if !ok {
		return assertOpen{}, false
	}
	delete(o.m, string(chal))
	return a, a.user == user && a.caller == caller && !now.After(a.expires)
}

// verifierCaller returns the calling service named in AUTH_MFA_VERIFIERS, or
// the status to answer: 403 when none is configured or the caller is not
// named, 401 for anything that is not a valid service token for this issuer.
func (s *issuer) verifierCaller(r *http.Request) (string, int) {
	if s.svc == nil {
		return "", http.StatusForbidden
	}
	id, err := s.svc.Authenticate(r.Context(), r)
	switch {
	case errors.Is(err, auth.ErrCallerNotAllowed):
		return "", http.StatusForbidden
	case err != nil:
		return "", http.StatusUnauthorized
	}
	return id.Subject, 0
}

type assertBeginRequest struct {
	User      string `json:"user"`
	Challenge string `json:"challenge"`
	// AuthTime is when the person logged in, Unix seconds, as their
	// session's token said. A login that is not after the last change of
	// their factors begins no check; nor does one the caller cannot date.
	AuthTime int64 `json:"auth_time"`
}

type assertVerifyRequest struct {
	User      string        `json:"user"`
	Challenge string        `json:"challenge"`
	Assertion assertionJSON `json:"assertion"`
}

func decodeChallenge(s string) ([]byte, bool) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return b, err == nil && len(b) == assertChalSize
}

// assertBegin is POST /mfa/assert/begin {user, challenge, auth_time}.
func (s *issuer) assertBegin(w http.ResponseWriter, r *http.Request) {
	caller, status := s.verifierCaller(r)
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": "not_a_verifier"})
		return
	}
	var req assertBeginRequest
	if !decodeStrict(w, r, maxAssertBody, &req) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	chal, ok := decodeChallenge(req.Challenge)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "challenge must be 32 bytes, base64url"})
		return
	}
	s.syncUsers()
	s.mu.RLock()
	u, known := s.users[req.User]
	s.mu.RUnlock()
	if !known || len(u.keys) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no_keys"})
		return
	}
	if s.loginIsOld(u.name, req.AuthTime) {
		log.Warn().Str("user", u.name).Str("caller", caller).Msg("security key check for a service refused: signed in before the last change of password or keys")
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "login_too_old"})
		return
	}
	now := s.now()
	if err := s.asserts.open(chal, assertOpen{user: u.name, caller: caller, mark: u.factorMark(), expires: now.Add(assertTTL)}, now); err != nil {
		status := http.StatusConflict
		if errors.Is(err, errAssertsFull) {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"public_key": s.mfaOptions(u, chal)})
}

// assertVerify is POST /mfa/assert/verify {user, challenge, assertion}. It
// answers {credential, credential_id} for the key that signed.
func (s *issuer) assertVerify(w http.ResponseWriter, r *http.Request) {
	caller, status := s.verifierCaller(r)
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": "not_a_verifier"})
		return
	}
	var req assertVerifyRequest
	if !decodeStrict(w, r, maxAssertBody, &req) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	chal, ok := decodeChallenge(req.Challenge)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "challenge must be 32 bytes, base64url"})
		return
	}
	now := s.now()
	src := "service:" + caller
	failed := func(result, reason string) {
		mfaTotal.WithLabelValues(result).Inc()
		log.Warn().Str("user", req.User).Str("caller", caller).Str("reason", reason).Msg("security key check for a service refused")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "mfa_failed"})
	}
	open, ok := s.asserts.take(chal, req.User, caller, now)
	if !ok {
		failed("expired", "no open check for this challenge, user and caller")
		return
	}
	// A failed touch costs what a failed login key step costs.
	if locked, wait := s.lock.begin(req.User, src); locked {
		mfaTotal.WithLabelValues("locked").Inc()
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds()+0.999)))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "temporarily_locked"})
		return
	}
	s.syncUsers()
	s.mu.RLock()
	u, known := s.users[req.User]
	s.mu.RUnlock()
	a := req.Assertion
	id, err1 := b64(a.ID)
	cd, err2 := b64(a.ClientDataJSON)
	ad, err3 := b64(a.AuthenticatorData)
	sig, err4 := b64(a.Signature)
	if !known || errors.Join(err1, err2, err3, err4) != nil {
		failed("failed", "unknown user or malformed assertion")
		return
	}
	if u.factorMark() != open.mark {
		failed("failed", "the password or a key was changed after the check was begun")
		return
	}
	var key *userKey
	for i := range u.keys {
		if string(u.keys[i].cred.ID) == string(id) {
			key = &u.keys[i]
		}
	}
	if key == nil {
		failed("failed", "not one of the user's keys")
		return
	}
	count, _, err := webauthn.VerifyAssertion(s.cfg.RP, key.cred, chal, cd, ad, sig)
	if err != nil {
		failed("failed", err.Error())
		return
	}
	if err := s.mfa.advance(key.cred.ID, count, now); err != nil {
		if errors.Is(err, errCounterRegressed) {
			mfaCounterRegressed.Inc()
			log.Error().Str("user", u.name).Str("key", key.name).Str("caller", caller).
				Str("event", "auth.key_counter_regressed").Msg("security key counter went back: a cloned key or a replay; check refused")
			failed("counter", "counter went back")
			return
		}
		log.Error().Err(err).Msg("mfa state")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	s.lock.success(req.User, src)
	mfaTotal.WithLabelValues("ok").Inc()
	sum := sha256.Sum256(chal)
	log.Info().Str("user", u.name).Str("key", key.name).Str("caller", caller).
		Str("challenge_sha256", base64.RawURLEncoding.EncodeToString(sum[:8])).Msg("security key check for a service passed")
	writeJSON(w, http.StatusOK, map[string]string{"credential": key.name, "credential_id": a.ID})
}

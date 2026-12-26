// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/webauthn"
)

// The second step of a login (ADR-157 section 1; S-KEY-GATE Phase 4). A
// user holding a role in MFARoles gets no token from the password alone:
// /login answers with a ticket and the options for
// navigator.credentials.get, and /login/mfa takes the ticket and one
// assertion from each of MFAMinKeys different enrolled keys. The token that
// follows carries amr ["pwd","hwk"] and auth_time.

const (
	ticketTTL      = 2 * time.Minute
	maxTickets     = 10000
	maxMFABody     = 16 << 10
	maxAssertions  = 8
	challengeBytes = 32
	// mfaTimeoutMS is the browser's timeout for the key prompt.
	mfaTimeoutMS = 120000
)

var (
	mfaTotal = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_auth_mfa_total",
		Help: "Second login steps at the built-in issuer by result (ok, failed, expired, replayed, counter, locked, bad_request)",
	}, []string{"result"})
	mfaCounterRegressed = auto.NewCounter(prom.CounterOpts{
		Name: "unheaded_auth_mfa_counter_regressed_total",
		Help: "Assertions refused because a security key's signature counter went back: a cloned key or a replay",
	})
	mfaEnrolOnly = auto.NewCounter(prom.CounterOpts{
		Name: "unheaded_auth_mfa_enrol_only_total",
		Help: "Password logins of users who need a security key and have too few: a token good only for enrolling one",
	})
)

// randomPair is a ticket (256 bits, base64url) and a challenge.
func randomPair() (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	chal := make([]byte, challengeBytes)
	if _, err := rand.Read(chal); err != nil {
		return "", nil, err
	}
	return base64.RawURLEncoding.EncodeToString(raw), chal, nil
}

// pubKey is the issuer's own public key.
func (s *issuer) pubKey() ed25519.PublicKey {
	pub, _ := s.priv.Public().(ed25519.PublicKey)
	return pub
}

// ticket is the first step's outcome, kept until the second.
type ticket struct {
	user string
	// mark is the user's factorMark at the first step: a ticket ends when
	// the password or a key is changed.
	mark      string
	aud       string
	challenge []byte
	expires   time.Time
	used      bool
	// bind is the provider page's authorization request this ticket
	// belongs to (authorize.go); "" for a ticket from POST /login.
	bind string
	// first is the first factor's amr ("pwd", or "fed" after the adopter's
	// provider) and assurance the federated user's (federation.go).
	first, assurance string
}

// tickets holds the open second steps, by the SHA-256 of the ticket.
type tickets struct {
	mu sync.Mutex
	m  map[string]*ticket
}

func newTickets() *tickets { return &tickets{m: map[string]*ticket{}} }

func ticketKey(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// issue makes a ticket for user, whose factorMark is mark, and aud; the oldest goes when the table is
// full.
func (ts *tickets) issue(user, mark, aud string, now time.Time) (string, []byte, error) {
	return ts.issueBound(user, mark, aud, "", now)
}

// issueBound is issue for a ticket that belongs to one authorization
// request of the provider's page.
func (ts *tickets) issueBound(user, mark, aud, bind string, now time.Time) (string, []byte, error) {
	return ts.issueBoundFirst(user, mark, aud, bind, "", "", now)
}

// issueBoundFirst is issueBound with the first factor named.
func (ts *tickets) issueBoundFirst(user, mark, aud, bind, first, assurance string, now time.Time) (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	chal := make([]byte, challengeBytes)
	if _, err := rand.Read(chal); err != nil {
		return "", nil, err
	}
	t := base64.RawURLEncoding.EncodeToString(raw)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for k, v := range ts.m {
		if now.After(v.expires) {
			delete(ts.m, k)
		}
	}
	if len(ts.m) >= maxTickets {
		var oldest string
		var at time.Time
		for k, v := range ts.m {
			if oldest == "" || v.expires.Before(at) {
				oldest, at = k, v.expires
			}
		}
		delete(ts.m, oldest)
	}
	ts.m[ticketKey(t)] = &ticket{user: user, mark: mark, aud: aud, challenge: chal, expires: now.Add(ticketTTL), bind: bind, first: first, assurance: assurance}
	return t, chal, nil
}

var (
	errTicketUnknown  = errors.New("unknown ticket")
	errTicketReplayed = errors.New("ticket used already")
	errTicketExpired  = errors.New("ticket expired")
)

// take spends a ticket: it is good once, whatever the outcome.
func (ts *tickets) take(t string, now time.Time) (ticket, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	v, ok := ts.m[ticketKey(t)]
	switch {
	case !ok:
		return ticket{}, errTicketUnknown
	case v.used:
		return ticket{}, errTicketReplayed
	case now.After(v.expires):
		delete(ts.m, ticketKey(t))
		return ticket{}, errTicketExpired
	}
	v.used = true // kept until it expires, so a second use reads as a replay
	return *v, nil
}

// needsKey reports whether u's roles ask for a security key. A federated
// admin always needs one, whatever AUTH_MFA_ROLES says: ADR-158, admin is
// never granted by a mapping alone (review F4). AUTH_MFA_ROLES=none still
// lets a local admin in without a key (the lockout recovery).
func (s *issuer) needsKey(u user) bool {
	if isFederatedName(u.name) && slices.Contains(u.roles, "admin") {
		return true
	}
	for _, r := range u.roles {
		for _, m := range s.cfg.MFARoles {
			if r == m {
				return true
			}
		}
	}
	return false
}

// mfaOptions are navigator.credentials.get's options for u's keys.
func (s *issuer) mfaOptions(u user, chal []byte) map[string]any {
	allow := make([]map[string]string, 0, len(u.keys))
	for _, k := range u.keys {
		allow = append(allow, map[string]string{"type": "public-key", "id": base64.RawURLEncoding.EncodeToString(k.cred.ID)})
	}
	return map[string]any{
		"challenge":        base64.RawURLEncoding.EncodeToString(chal),
		"rpId":             s.cfg.RP.ID,
		"allowCredentials": allow,
		// "preferred": a key that can verify its user (the YubiKey 5) asks for
		// its PIN; the YubiKey 4 cannot and answers without. Each assertion is
		// then held to its own credential's uv_required (ADR-157 Q4).
		// "discouraged" would never ask, and a key enrolled with UV could not
		// log in at all.
		"userVerification": "preferred",
		"timeout":          mfaTimeoutMS,
	}
}

// signToken mints the issuer's token.
func (s *issuer) signToken(sub, aud string, roles, amr []string, extra map[string]string, now time.Time) (string, error) {
	return s.signTokenAt(sub, aud, roles, amr, extra, now, now)
}

// signTokenAt is signToken for a login that happened at authTime (a code
// redeemed after its login).
func (s *issuer) signTokenAt(sub, aud string, roles, amr []string, extra map[string]string, now, authTime time.Time) (string, error) {
	return auth.SignEdDSA(s.priv, s.kid, &auth.JWTClaims{
		Sub: sub, Iss: s.cfg.IssuerURL, Aud: aud,
		Iat: now.Unix(), Nbf: now.Unix(), Exp: now.Add(tokenLifetime).Unix(),
		Roles: roles, Extra: extra, Amr: amr, AuthTime: authTime.Unix(),
	})
}

type assertionJSON struct {
	ID                string `json:"id"`
	ClientDataJSON    string `json:"client_data_json"`
	AuthenticatorData string `json:"authenticator_data"`
	Signature         string `json:"signature"`
}

type mfaRequest struct {
	Ticket     string          `json:"ticket"`
	Assertions []assertionJSON `json:"assertions"`
}

func decodeMFA(w http.ResponseWriter, r *http.Request) (mfaRequest, bool) {
	var req mfaRequest
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return req, false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMFABody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return req, false
	}
	return req, req.Ticket != "" && len(req.Ticket) <= 64 && len(req.Assertions) > 0 && len(req.Assertions) <= maxAssertions
}

func b64(s string) ([]byte, error) { return base64.RawURLEncoding.Strict().DecodeString(s) }

// loginMFA is POST /login/mfa.
func (s *issuer) loginMFA(w http.ResponseWriter, r *http.Request) {
	failed := func(result string) {
		mfaTotal.WithLabelValues(result).Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "mfa_failed"})
	}
	req, ok := decodeMFA(w, r)
	if !ok {
		mfaTotal.WithLabelValues("bad_request").Inc()
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	now := s.now()
	tk, err := s.tickets.take(req.Ticket, now)
	switch {
	case errors.Is(err, errTicketReplayed):
		failed("replayed")
		return
	case errors.Is(err, errTicketExpired):
		failed("expired")
		return
	case err != nil:
		failed("failed")
		return
	}
	if tk.bind != "" {
		// A ticket from the provider's login page belongs to that page's
		// authorization request, not to a token handed to the caller.
		failed("failed")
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
		failed("failed")
		return
	case keyCounter:
		failed("counter")
		return
	case keyServerError:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	tok, err := s.signToken(u.name, tk.aud, u.roles, []string{"pwd", "hwk"}, nil, now)
	if err != nil {
		log.Error().Err(err).Msg("sign token")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	mfaTotal.WithLabelValues("ok").Inc()
	tokensIssued.Inc()
	log.Info().Str("user", u.name).Str("aud", tk.aud).Strs("keys", names).Str("source", src).Msg("token issued after a security key")
	writeJSON(w, http.StatusOK, map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": int(tokenLifetime.Seconds())})
}

// keyOutcome is what the key step decided.
type keyOutcome int

const (
	keyOK keyOutcome = iota
	keyLocked
	keyFailed
	keyCounter
	keyServerError
)

// keyStep checks one assertion from each of MFAMinKeys different enrolled
// keys of the ticket's user against the ticket's challenge, under the
// lockout. POST /login/mfa and the provider's page share it. On keyOK the
// counters have advanced and the lockout pair is cleared; names are the
// keys used.
func (s *issuer) keyStep(tk ticket, as []assertionJSON, src string, now time.Time) (user, []string, keyOutcome, time.Duration) {
	if locked, wait := s.lock.begin(tk.user, src); locked {
		return user{}, nil, keyLocked, wait
	}
	u, known := s.keyUser(tk.user)
	if !known || !s.needsKey(u) {
		return user{}, nil, keyFailed, 0
	}
	if u.factorMark() != tk.mark {
		log.Warn().Str("user", u.name).Str("source", src).Msg("key step refused: the password or a key was changed after the first step")
		return user{}, nil, keyFailed, 0
	}
	type good struct {
		key   userKey
		count uint32
	}
	var goods []good
	seen := map[string]bool{}
	for _, a := range as {
		id, err1 := b64(a.ID)
		cd, err2 := b64(a.ClientDataJSON)
		ad, err3 := b64(a.AuthenticatorData)
		sig, err4 := b64(a.Signature)
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			return user{}, nil, keyFailed, 0
		}
		var key *userKey
		for i := range u.keys {
			if string(u.keys[i].cred.ID) == string(id) {
				key = &u.keys[i]
			}
		}
		if key == nil || seen[string(id)] {
			return user{}, nil, keyFailed, 0
		}
		seen[string(id)] = true
		count, _, err := webauthn.VerifyAssertion(s.cfg.RP, key.cred, tk.challenge, cd, ad, sig)
		if err != nil {
			log.Warn().Str("user", u.name).Str("key", key.name).Str("source", src).Str("reason", err.Error()).Msg("security key assertion refused")
			return user{}, nil, keyFailed, 0
		}
		goods = append(goods, good{key: *key, count: count})
	}
	if len(goods) < s.cfg.MFAMinKeys {
		return user{}, nil, keyFailed, 0
	}
	for _, g := range goods {
		if err := s.mfa.advance(g.key.cred.ID, g.count, now); err != nil {
			if errors.Is(err, errCounterRegressed) {
				mfaCounterRegressed.Inc()
				log.Error().Str("user", u.name).Str("key", g.key.name).Str("source", src).
					Str("event", "auth.key_counter_regressed").Msg("security key counter went back: a cloned key or a replay; login refused")
				return user{}, nil, keyCounter, 0
			}
			log.Error().Err(err).Msg("mfa state")
			return user{}, nil, keyServerError, 0
		}
	}
	s.lock.success(tk.user, src)
	names := make([]string, 0, len(goods))
	for _, g := range goods {
		names = append(names, g.key.name)
	}
	return u, names, keyOK, 0
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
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

// Enrolling a security key in the browser (ADR-157 Q2; S-KEY-GATE Phase 5).
// A logged-in user asks with their own token and their password again. The
// first key, and each key up to AUTH_MFA_MIN_KEYS, also needs a one-time
// code read on the host (`user key enrol-code`); a later key needs a touch
// of a key already enrolled, which the token proves: amr holds "hwk" and
// auth_time is under five minutes old, and only /login/mfa makes such a
// token. The issuer trusts no header
// about the page's origin: the signed client data names it, and it must be
// one of AUTH_WEBAUTHN_ORIGINS (Step 96).

const (
	enrolTTL       = 5 * time.Minute
	freshTouch     = 5 * time.Minute
	maxEnrolBody   = 8 << 10
	maxEnrolOpen   = 1000
	rpDisplayName  = "Unheaded"
	enrolChallenge = 32
)

var (
	enrolTotal = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_auth_mfa_enrol_total",
		Help: "Security key enrolments at the built-in issuer by result (ok, refused, bad_request, locked)",
	}, []string{"result"})
	mfaResets = auto.NewCounter(prom.CounterOpts{
		Name: "unheaded_auth_mfa_resets_total",
		Help: "Users whose keys were all removed with `unheaded-auth user mfa reset`, counted when the issuer next reads the users file or starts",
	})
	mfaStateReset = auto.NewCounter(prom.CounterOpts{
		Name: "unheaded_auth_mfa_state_reset_total",
		Help: "Starts with enrolled keys and no security key state file: every key's counter starts again from 0",
	})
)

// enrolOpen is one begun enrolment.
type enrolOpen struct {
	user      string
	mark      string // the user's factorMark when it was begun
	challenge []byte
	expires   time.Time
}

type enrolments struct {
	mu sync.Mutex
	m  map[string]enrolOpen // by SHA-256 of the enrolment ticket
}

func newEnrolments() *enrolments { return &enrolments{m: map[string]enrolOpen{}} }

func (e *enrolments) open(user, mark string, now time.Time) (string, []byte, error) {
	t, chal, err := randomPair()
	if err != nil {
		return "", nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, v := range e.m {
		if now.After(v.expires) || v.user == user { // one open enrolment a user
			delete(e.m, k)
		}
	}
	if len(e.m) >= maxEnrolOpen {
		return "", nil, errors.New("too many enrolments open")
	}
	e.m[ticketKey(t)] = enrolOpen{user: user, mark: mark, challenge: chal, expires: now.Add(enrolTTL)}
	return t, chal, nil
}

func (e *enrolments) take(t, user string, now time.Time) (enrolOpen, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, ok := e.m[ticketKey(t)]
	if !ok {
		return enrolOpen{}, false
	}
	delete(e.m, ticketKey(t))
	return v, v.user == user && !now.After(v.expires)
}

// callerClaims is the bearer token of the request, which must be this
// issuer's own.
func (s *issuer) callerClaims(r *http.Request) (*auth.JWTClaims, error) {
	tok, err := auth.BearerToken(r)
	if err != nil {
		return nil, err
	}
	return auth.VerifyIssued(tok, s.pubKey(), s.kid, s.cfg.IssuerURL, s.now())
}

func decodeStrict(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false
	}
	_, err = dec.Token()
	return errors.Is(err, io.EOF)
}

type enrolBeginRequest struct {
	Password string `json:"password"`
	Code     string `json:"code,omitempty"`
}

// checkEnrolCode spends u's one-time code if it matches and u's factors are
// those it was made under.
func (s *issuer) checkEnrolCode(u user, code string, now time.Time) bool {
	path := filepath.Join(s.cfg.StateDir, enrolCodesFile)
	unlock, err := lockUsersFile(path)
	if err != nil {
		log.Error().Err(err).Str("file", path).Msg("host codes cannot be read: no key that needs one can be enrolled")
		return false
	}
	defer unlock()
	codes, err := readEnrolCodes(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Error().Err(err).Str("file", path).Msg("host codes cannot be read: no key that needs one can be enrolled")
		}
		return false
	}
	c, ok := codes[u.name]
	if !ok {
		return false
	}
	sum := sha256.Sum256([]byte(normaliseCode(code)))
	want, err := hex.DecodeString(c.SHA256)
	good := err == nil && subtle.ConstantTimeCompare(sum[:], want) == 1 && !now.After(c.Expires) && c.Mark == u.factorMark()
	if good {
		delete(codes, u.name) // one use
		out, err := json.Marshal(codes)
		if err != nil || writeFileAtomic(path, ".enrol-codes-*.json", out) != nil {
			return false
		}
	}
	return good
}

// enrolBegin is POST /mfa/enrol/begin.
func (s *issuer) enrolBegin(w http.ResponseWriter, r *http.Request) {
	claims, err := s.callerClaims(r)
	if err != nil {
		enrolTotal.WithLabelValues("refused").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return
	}
	var req enrolBeginRequest
	fed := isFederatedName(claims.Sub)
	// A federated user has no password here: their provider was the first
	// factor, and a host code or a fresh key touch the second (below).
	if !decodeStrict(w, r, maxEnrolBody, &req) || (req.Password == "") != fed || len(req.Password) > maxPasswordLen || len(req.Code) > 64 {
		enrolTotal.WithLabelValues("bad_request").Inc()
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	src := sourceAddr(r)
	if locked, wait := s.lock.begin(claims.Sub, src); locked {
		enrolTotal.WithLabelValues("locked").Inc()
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds()+0.999)))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "temporarily_locked"})
		return
	}
	refuse := func(reason string) {
		enrolTotal.WithLabelValues("refused").Inc()
		log.Warn().Str("user", claims.Sub).Str("source", src).Str("reason", reason).Msg("security key enrolment refused")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "enrol_refused"})
	}
	u, known := s.keyUser(claims.Sub)
	if !known {
		refuse("unknown user")
		return
	}
	if !fed {
		select {
		case s.hashSlots <- struct{}{}:
		case <-r.Context().Done():
			s.lock.abandon(claims.Sub, src)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "busy"})
			return
		}
		pwOK := u.hash.verify(req.Password)
		<-s.hashSlots
		if !pwOK {
			refuse("wrong password")
			return
		}
	}
	if !fed && s.loginIsOld(u.name, claims.AuthTime) {
		refuse("signed in before the last change of password or keys")
		return
	}
	now := s.now()
	switch {
	case len(u.keys) >= maxKeysPerUser:
		refuse("eight keys enrolled already")
		return
	case len(u.keys) < s.cfg.MFAMinKeys:
		// Below the floor no key step can be passed, so no token holds
		// hwk: each key up to AUTH_MFA_MIN_KEYS needs a host code, as the
		// first does (S-KEY-GATE Step 128 [DECIDE]).
		if req.Code == "" || !s.checkEnrolCode(u, req.Code, now) {
			refuse("a key below the floor without a good host code")
			return
		}
	default:
		fresh := claims.AuthTime > 0 && now.Sub(time.Unix(claims.AuthTime, 0)) <= freshTouch
		if !slices.Contains(claims.Amr, "hwk") || !fresh {
			refuse("a later key needs a fresh touch of an enrolled key")
			return
		}
	}
	s.lock.success(claims.Sub, src)
	t, chal, err := s.enrols.open(u.name, u.factorMark(), now)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "busy"})
		return
	}
	exclude := make([]map[string]string, 0, len(u.keys))
	for _, k := range u.keys {
		exclude = append(exclude, map[string]string{"type": "public-key", "id": base64.RawURLEncoding.EncodeToString(k.cred.ID)})
	}
	uid := sha256.Sum256([]byte(u.name))
	writeJSON(w, http.StatusOK, map[string]any{
		"enrol_ticket": t,
		"public_key": map[string]any{
			"rp":                 map[string]string{"id": s.cfg.RP.ID, "name": rpDisplayName},
			"user":               map[string]string{"id": base64.RawURLEncoding.EncodeToString(uid[:]), "name": u.name, "displayName": u.name},
			"challenge":          base64.RawURLEncoding.EncodeToString(chal),
			"pubKeyCredParams":   []map[string]any{{"type": "public-key", "alg": webauthn.AlgES256}, {"type": "public-key", "alg": webauthn.AlgEdDSA}},
			"attestation":        "none",
			"excludeCredentials": exclude,
			// "preferred": a key with a PIN is enrolled with it, so its entry
			// says uv_required and every login asks for the PIN (ADR-157 Q4).
			"authenticatorSelection": map[string]string{"userVerification": "preferred", "residentKey": "discouraged"},
			"timeout":                mfaTimeoutMS,
		},
	})
}

type enrolFinishRequest struct {
	EnrolTicket       string `json:"enrol_ticket"`
	Name              string `json:"name"`
	ClientDataJSON    string `json:"client_data_json"`
	AttestationObject string `json:"attestation_object"`
}

// enrolFinish is POST /mfa/enrol/finish.
func (s *issuer) enrolFinish(w http.ResponseWriter, r *http.Request) {
	claims, err := s.callerClaims(r)
	if err != nil {
		enrolTotal.WithLabelValues("refused").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return
	}
	var req enrolFinishRequest
	if !decodeStrict(w, r, maxEnrolBody, &req) || !validKeyName(req.Name) || req.EnrolTicket == "" || len(req.EnrolTicket) > 64 {
		enrolTotal.WithLabelValues("bad_request").Inc()
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	refuse := func(reason string) {
		enrolTotal.WithLabelValues("refused").Inc()
		log.Warn().Str("user", claims.Sub).Str("reason", reason).Msg("security key enrolment refused")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "enrol_refused"})
	}
	now := s.now()
	open, ok := s.enrols.take(req.EnrolTicket, claims.Sub, now)
	if !ok {
		refuse("no open enrolment for this user")
		return
	}
	cd, err1 := b64(req.ClientDataJSON)
	att, err2 := b64(req.AttestationObject)
	if err1 != nil || err2 != nil {
		refuse("bad encoding")
		return
	}
	cred, _, err := webauthn.ParseRegistration(s.cfg.RP, open.challenge, cd, att)
	if err != nil {
		refuse(err.Error())
		return
	}
	rec := keyRecord{
		ID:      base64.RawURLEncoding.EncodeToString(cred.ID),
		COSEKey: base64.RawURLEncoding.EncodeToString(cred.COSEKey),
		Alg:     cred.Alg, UVRequired: cred.UVRequired, Name: req.Name, Added: now.UTC().Format(time.RFC3339),
	}
	if err := s.addKey(claims.Sub, open.mark, rec); err != nil {
		refuse(err.Error())
		return
	}
	enrolTotal.WithLabelValues("ok").Inc()
	log.Info().Str("user", claims.Sub).Str("key", req.Name).Str("alg", algName(cred.Alg)).Bool("uv", cred.UVRequired).Msg("security key enrolled")
	writeJSON(w, http.StatusOK, map[string]string{"enrolled": req.Name})
}

var errFactorsChanged = errors.New("the password or a key was changed after the enrolment was begun")

// addKey appends a key to the user in the users file, under the file's
// lock, and reloads. mark is the user's factorMark when the
// enrolment was begun: a password or a key changed since ends it. parseUsers refuses a ninth key, a name used twice and
// a credential id another user holds.
func (s *issuer) addKey(user, mark string, rec keyRecord) error {
	if isFederatedName(user) {
		return s.addFedKey(user, mark, rec)
	}
	unlock, err := lockUsersFile(s.cfg.UsersFile)
	if err != nil {
		return err
	}
	defer unlock()
	uf, err := readUsersFile(s.cfg.UsersFile)
	if err != nil {
		return err
	}
	r := findUser(&uf, user)
	if r == nil {
		return fmt.Errorf("no user %q", user)
	}
	users, err := usersOf(uf)
	if err != nil {
		return err
	}
	if users[user].factorMark() != mark {
		return errFactorsChanged
	}
	r.WebAuthn = append(r.WebAuthn, rec)
	if err := writeUsersFile(s.cfg.UsersFile, uf); err != nil {
		return err
	}
	return s.ReloadUsers()
}

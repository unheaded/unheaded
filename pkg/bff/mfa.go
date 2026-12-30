// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/bff/sessions"
	"unheaded/pkg/httputil"
)

// Security keys through a front (ADR-157; S-KEY-GATE Phase 6). The issuer
// does the checking; a front relays. When a login needs a key, the issuer's
// ticket stays here, under a pending cookie of its own (HttpOnly, Secure,
// SameSite=Strict, two minutes), and the browser gets only the options for
// navigator.credentials.get. POST /auth/mfa brings the assertions back.
//
// Enrolment through a front logs the user in again at the issuer with the
// password they type (a session here may hold no issuer token: server-side
// sessions keep none), then relays the issuer's enrolment calls; an account
// that already has a key answers that login with a key step, so a later key
// needs a touch of an enrolled one (POST /auth/keys/touch). Listing and
// removing keys are host commands (ADR-157 section 2), not front routes.
// Each of the three enrolment calls needs the live session of the user it
// was begun for: a logout or a revocation on the way ends the enrolment.
// /auth/keys/begin passes on the names of the user's keys when the issuer
// says them, for the page's "Add a security key" window.

const (
	pendingLoginTTL = 2 * time.Minute
	pendingEnrolTTL = 5 * time.Minute
	maxPending      = 1000
	maxMFARelayBody = 16 << 10
	pendingIDBytes  = 32
)

type pendingKind int

const (
	pendingLogin       pendingKind = iota + 1
	pendingEnrolTouch              // an enrolment waiting for a touch of an enrolled key
	pendingEnrolFinish             // an enrolment waiting for the new key's registration
)

// pending is a step left half done, by the SHA-256 of its cookie.
type pending struct {
	kind    pendingKind
	from    httputil.Addr // the client the step is bound to, by its Unit
	user    string
	ticket  string // the issuer's ticket (login) or enrolment ticket
	token   string // the issuer token an enrolment relays with
	expires time.Time
}

type pendingTable struct {
	mu sync.Mutex
	m  map[string]pending
}

func newPendingTable() *pendingTable { return &pendingTable{m: map[string]pending{}} }

func (t *pendingTable) put(p pending, now time.Time) (string, error) {
	raw := make([]byte, pendingIDBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, v := range t.m {
		if now.After(v.expires) {
			delete(t.m, k)
		}
	}
	if len(t.m) >= maxPending {
		return "", errors.New("bff: too many half-done logins")
	}
	t.m[storeKey(id)] = p
	return id, nil
}

// take spends a pending step: one use, the same client, the right kind.
func (t *pendingTable) take(id string, kind pendingKind, unit string, now time.Time) (pending, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := storeKey(id)
	p, ok := t.m[k]
	if !ok {
		return pending{}, false
	}
	delete(t.m, k)
	return p, p.kind == kind && p.from.Unit == unit && !now.After(p.expires)
}

// sessionFactors is how and when a session's user logged in: the issuer's
// amr, and its auth_time as the identity carries it.
type sessionFactors struct {
	amr      []string
	authTime string
	since    time.Time // when this session logged in
	ends     time.Time // when it runs out unless used again, as last seen
}

// authTimeOf is the login time of a session's identity, 0 when unknown.
func authTimeOf(id *auth.Identity) int64 {
	at, err := strconv.ParseInt(id.Extra["auth_time"], 10, 64)
	if err != nil {
		return 0
	}
	return at
}

// factorTable holds each server-side session's factors: the Well's session
// row has no column for them and this plan adds none. A restart forgets
// them, and the session then reads as password-only with no login time,
// which is the side that fails closed. At its bound the ended sessions go
// first, then the one that logged in longest ago.
type factorTable struct {
	mu sync.Mutex
	m  map[string]sessionFactors
}

func (f *factorTable) set(key string, v sessionFactors) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]sessionFactors{}
	}
	if _, held := f.m[key]; !held && len(f.m) >= maxLimiterKeys {
		f.evictLocked(v.since)
		for len(f.m) >= maxLimiterKeys {
			oldest := ""
			for k, e := range f.m {
				if oldest == "" || e.since.Before(f.m[oldest].since) {
					oldest = k
				}
			}
			delete(f.m, oldest)
		}
	}
	f.m[key] = v
}

// get returns a live session's factors and notes when it now ends.
func (f *factorTable) get(key string, ends time.Time) sessionFactors {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[key]
	if ok && ends.After(v.ends) {
		v.ends = ends
		f.m[key] = v
	}
	return v
}

// drop forgets a session that has ended.
func (f *factorTable) drop(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, key)
}

func (f *factorTable) evict(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evictLocked(now)
}

func (f *factorTable) evictLocked(now time.Time) {
	for k, v := range f.m {
		if !now.Before(v.ends) {
			delete(f.m, k)
		}
	}
}

func (b *BFF) pendingCookieName() string { return b.cfg.CookieName + "-mfa" }

func (b *BFF) setPendingCookie(w http.ResponseWriter, value string, maxAge int) {
	b.setCookie(w, b.pendingCookieName(), value, maxAge)
}

func (b *BFF) startPending(w http.ResponseWriter, p pending, ttl time.Duration) bool {
	now := b.now()
	p.expires = now.Add(ttl)
	id, err := b.pending.put(p, now)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "busy"})
		return false
	}
	b.setPendingCookie(w, id, int(ttl/time.Second))
	return true
}

// takePending reads and spends the pending cookie; the cookie is cleared
// whatever happens next.
func (b *BFF) takePending(w http.ResponseWriter, r *http.Request, kind pendingKind) (pending, bool) {
	c, err := r.Cookie(b.pendingCookieName())
	b.setPendingCookie(w, "", -1)
	if err != nil || !validSessionID(c.Value) {
		return pending{}, false
	}
	return b.pending.take(c.Value, kind, b.clientAddr(r).Unit, b.now())
}

// issuerReply is what the issuer answers a login or a second step with.
type issuerReply struct {
	AccessToken string          `json:"access_token"`
	TokenType   string          `json:"token_type"`
	MFARequired bool            `json:"mfa_required"`
	Ticket      string          `json:"ticket"`
	PublicKey   json.RawMessage `json:"public_key"`
	KeysNeeded  int             `json:"keys_needed"`
	EnrolTicket string          `json:"enrol_ticket"`
	Enrolled    string          `json:"enrolled"`
	// KeyNames: the user's enrolled keys, which /login says after a right
	// password to a user who needs a key; nil from an issuer that does not.
	KeyNames []string `json:"key_names"`
	// BelowFloor: the password just taken is shorter than the issuer asks
	// for now. The login stands; the page may say so.
	BelowFloor bool `json:"password_below_floor"`

	// unanswered: the issuer gave no answer, or a 5xx. Set by issuerPost.
	unanswered bool
}

// Bounds on the key names a front passes on: the issuer's own (a user has
// at most eight keys; a name is 1 to 32 printable characters, no space).
const (
	maxShownKeys   = 8
	maxKeyNameSize = 32
)

// shownKeyNames is what a front passes on of the issuer's key names: nil
// when the issuer named none, else the names a key can have, never nil.
// The browser shows them as text (auth.js).
func shownKeyNames(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, n := range in {
		ok := n != "" && len(n) <= maxKeyNameSize
		for i := 0; ok && i < len(n); i++ {
			ok = n[i] >= 0x21 && n[i] <= 0x7e
		}
		if ok && len(out) < maxShownKeys {
			out = append(out, n)
		}
	}
	return out
}

// withKeyNames adds "keys" to an answer of /auth/keys/begin when the
// issuer named the user's keys. Only that route calls it: it has checked
// the session and the issuer has just taken the password.
func withKeyNames(answer map[string]any, names []string) map[string]any {
	if shown := shownKeyNames(names); shown != nil {
		answer["keys"] = shown
	}
	return answer
}

// issuerPost posts body to the issuer at path (with bearer when given) and
// returns its answer, or the status to give the browser (401, 429, 400,
// else 502) and any Retry-After.
func (b *BFF) issuerPost(ctx context.Context, path, bearer string, body any) (issuerReply, int, string) {
	raw, err := json.Marshal(body)
	if err != nil {
		return issuerReply{}, http.StatusBadGateway, ""
	}
	ctx, cancel := context.WithTimeout(ctx, issuerTimeout)
	defer cancel()
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, b.issuer+path, bytes.NewReader(raw))
	if err != nil {
		return issuerReply{}, http.StatusBadGateway, ""
	}
	hr.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		hr.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := b.client.Do(hr)
	if err != nil {
		log.Warn().Err(err).Str("service", b.cfg.ServiceName).Str("issuer", b.issuer).Msg("bff: issuer unreachable")
		return issuerReply{unanswered: true}, http.StatusBadGateway, ""
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusBadRequest:
		return issuerReply{}, resp.StatusCode, ""
	case http.StatusTooManyRequests:
		return issuerReply{}, resp.StatusCode, resp.Header.Get("Retry-After")
	default:
		return issuerReply{unanswered: resp.StatusCode >= http.StatusInternalServerError}, http.StatusBadGateway, ""
	}
	var out issuerReply
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxIssuerReply)).Decode(&out); err != nil {
		return issuerReply{}, http.StatusBadGateway, ""
	}
	if out.AccessToken != "" && !strings.EqualFold(out.TokenType, "bearer") {
		return issuerReply{}, http.StatusBadGateway, ""
	}
	return out, http.StatusOK, ""
}

// assertionBody is the browser's assertions, relayed as they are.
type assertionBody struct {
	Assertions []struct {
		ID                string `json:"id"`
		ClientDataJSON    string `json:"client_data_json"`
		AuthenticatorData string `json:"authenticator_data"`
		Signature         string `json:"signature"`
	} `json:"assertions"`
	Password string `json:"password,omitempty"`
	Code     string `json:"code,omitempty"`
}

func decodeRelay(w http.ResponseWriter, r *http.Request, v any) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMFARelayBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false
	}
	_, err = dec.Token()
	return errors.Is(err, io.EOF)
}

func (b *BFF) postOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return false
	}
	if !requestedWith(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing " + HeaderRequestedWith + ": " + RequestedWithValue})
		return false
	}
	return true
}

// loginMFA is POST <base>/auth/mfa: the second step of a login.
func (b *BFF) loginMFA(w http.ResponseWriter, r *http.Request) {
	if !b.postOnly(w, r) {
		return
	}
	p, ok := b.takePending(w, r, pendingLogin)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "mfa_failed"})
		return
	}
	var req assertionBody
	if !decodeRelay(w, r, &req) || len(req.Assertions) == 0 || req.Password != "" || req.Code != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	// The password step's charge stays until this one succeeds: a failed
	// key step costs what a wrong password costs. Only a step the issuer
	// did not answer gives it back.
	reply, status, retry := b.issuerPost(context.WithoutCancel(r.Context()), "/login/mfa", "", map[string]any{"ticket": p.ticket, "assertions": req.Assertions})
	if status != http.StatusOK || reply.AccessToken == "" {
		b.refundUnanswered(p, reply)
		if retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		b.answerLine(p.from, keyStepStatus(reply)).Int("issuer_status", status).Msg("bff: security key step refused")
		refuseKeyStep(w, reply)
		return
	}
	b.failures.success(p.from.Unit, p.user)
	b.finishLogin(w, r, reply, p.from)
}

// keysBegin is POST <base>/auth/keys/begin {password[, code]}: the first
// step of enrolling a key for the session's user.
func (b *BFF) keysBegin(w http.ResponseWriter, r *http.Request) {
	if !b.postOnly(w, r) {
		return
	}
	id, err := b.Authenticator().Authenticate(r.Context(), r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no_session"})
		return
	}
	var req assertionBody
	if !decodeRelay(w, r, &req) || req.Password == "" || len(req.Assertions) != 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	client := b.clientAddr(r)
	if wait, ok := b.failures.charge(client.Unit, id.Subject); !ok {
		w.Header().Set("Retry-After", itoaCeil(wait))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "temporarily_locked"})
		return
	}
	reply, status, retry := b.issuerPost(context.WithoutCancel(r.Context()), "/login", "",
		map[string]string{"username": id.Subject, "password": req.Password, "audience": b.cfg.ServiceName})
	if status != http.StatusOK {
		b.relayRefusal(w, client, id.Subject, status, retry)
		return
	}
	if reply.MFARequired {
		// The account has a key: a later key needs a touch of it first.
		if !b.startPending(w, pending{kind: pendingEnrolTouch, from: client, user: id.Subject, ticket: reply.Ticket}, pendingEnrolTTL) {
			return
		}
		writeJSON(w, http.StatusOK, withKeyNames(map[string]any{"touch_required": true, "public_key": reply.PublicKey}, reply.KeyNames))
		return
	}
	b.enrolBeginWith(w, r, client, id.Subject, reply.AccessToken, req.Password, req.Code, reply.KeyNames)
}

// stillLoggedIn answers 401 unless the request carries a live session of the
// user the enrolment was begun for. A session that cannot be checked is not
// live. The step is spent either way: the person begins again.
func (b *BFF) stillLoggedIn(w http.ResponseWriter, r *http.Request, p pending) bool {
	id, err := b.Authenticator().Authenticate(r.Context(), r)
	if err == nil && id.Subject == p.user {
		return true
	}
	b.answerLine(p.from, http.StatusUnauthorized).Err(err).Str("user", p.user).
		Msg("bff: enrolment of a security key refused: no live session of the user who began it")
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no_session"})
	return false
}

// keysTouch is POST <base>/auth/keys/touch {assertions, password}: the touch
// of an enrolled key a later key needs.
func (b *BFF) keysTouch(w http.ResponseWriter, r *http.Request) {
	if !b.postOnly(w, r) {
		return
	}
	p, ok := b.takePending(w, r, pendingEnrolTouch)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "mfa_failed"})
		return
	}
	if !b.stillLoggedIn(w, r, p) {
		return
	}
	var req assertionBody
	if !decodeRelay(w, r, &req) || len(req.Assertions) == 0 || req.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	reply, status, retry := b.issuerPost(context.WithoutCancel(r.Context()), "/login/mfa", "", map[string]any{"ticket": p.ticket, "assertions": req.Assertions})
	if status != http.StatusOK || reply.AccessToken == "" {
		b.refundUnanswered(p, reply)
		if retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		refuseKeyStep(w, reply)
		return
	}
	// The names went to the page with the touch it has just made.
	b.enrolBeginWith(w, r, p.from, p.user, reply.AccessToken, req.Password, "", nil)
}

func (b *BFF) enrolBeginWith(w http.ResponseWriter, r *http.Request, from httputil.Addr, user, tok, password, code string, names []string) {
	body := map[string]string{"password": password}
	if code != "" {
		body["code"] = code
	}
	reply, status, retry := b.issuerPost(context.WithoutCancel(r.Context()), "/mfa/enrol/begin", tok, body)
	if status != http.StatusOK || reply.EnrolTicket == "" {
		b.relayRefusal(w, from, user, status, retry)
		return
	}
	b.failures.success(from.Unit, user)
	if !b.startPending(w, pending{kind: pendingEnrolFinish, from: from, user: user, ticket: reply.EnrolTicket, token: tok}, pendingEnrolTTL) {
		return
	}
	writeJSON(w, http.StatusOK, withKeyNames(map[string]any{"public_key": reply.PublicKey}, names))
}

type finishBody struct {
	Name              string `json:"name"`
	ClientDataJSON    string `json:"client_data_json"`
	AttestationObject string `json:"attestation_object"`
}

// keysFinish is POST <base>/auth/keys/finish: the new key's registration.
func (b *BFF) keysFinish(w http.ResponseWriter, r *http.Request) {
	if !b.postOnly(w, r) {
		return
	}
	p, ok := b.takePending(w, r, pendingEnrolFinish)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "enrol_refused"})
		return
	}
	if !b.stillLoggedIn(w, r, p) {
		return
	}
	var req finishBody
	if !decodeRelay(w, r, &req) || req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	reply, status, _ := b.issuerPost(context.WithoutCancel(r.Context()), "/mfa/enrol/finish", p.token, map[string]string{
		"enrol_ticket": p.ticket, "name": req.Name, "client_data_json": req.ClientDataJSON, "attestation_object": req.AttestationObject})
	if status != http.StatusOK {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "enrol_refused"})
		return
	}
	log.Info().Str("service", b.cfg.ServiceName).Str("user", p.user).Str("key", reply.Enrolled).Msg("bff: security key enrolled")
	writeJSON(w, http.StatusOK, map[string]string{"enrolled": reply.Enrolled})
}

// refundUnanswered gives back the charge of a key step the issuer did not
// answer: a 5xx, or no answer at all. Whatever the issuer refused stays
// charged, a request it calls malformed included, since the browser writes
// that. The step was one use, so one charge comes back at most once.
func (b *BFF) refundUnanswered(p pending, reply issuerReply) {
	if reply.unanswered {
		b.failures.refund(p.from.Unit, p.user)
	}
}

// keyStepStatus is what the browser gets for a key step that failed.
func keyStepStatus(reply issuerReply) int {
	if reply.unanswered {
		return http.StatusBadGateway
	}
	return http.StatusUnauthorized
}

// refuseKeyStep answers a key step that did not succeed. A 5xx of the issuer,
// or no answer from it, is said as the password step says it: the key was
// not at fault.
func refuseKeyStep(w http.ResponseWriter, reply issuerReply) {
	status := keyStepStatus(reply)
	if status == http.StatusBadGateway {
		writeJSON(w, status, map[string]string{"error": "issuer_unavailable"})
		return
	}
	writeJSON(w, status, map[string]string{"error": "mfa_failed"})
}

// relayRefusal answers a refused issuer call, keeping or refunding the
// failure charge as a login does.
func (b *BFF) relayRefusal(w http.ResponseWriter, from httputil.Addr, user string, status int, retry string) {
	if status != http.StatusUnauthorized {
		b.failures.refund(from.Unit, user)
	}
	if retry != "" {
		w.Header().Set("Retry-After", retry)
	}
	msg := map[int]string{http.StatusUnauthorized: "refused", http.StatusTooManyRequests: "temporarily_locked", http.StatusBadRequest: "invalid_request"}[status]
	if msg == "" {
		msg = "issuer_unavailable"
		status = http.StatusBadGateway
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

// sessionAMR is a server-side session's factors.
func (b *BFF) sessionAMR(s sessions.Session) []string {
	return b.factors.get(s.KeyHash, s.ExpiresAt).amr
}

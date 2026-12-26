// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/httputil"
	pqtls "unheaded/pkg/tls"
)

// Reverting an executor write through the API (ADR-157 section 3; S-KEY-GATE
// Phase 8). The second way after `zhen-claude confirm revert`: a person
// logged in at a front with a security key asks for one revert, and touches
// a key for exactly that revert.
//
//	GET  /api/v1/executor/actions/{id}/revert-challenge
//	     -> {nonce, path, expect_sha256 | absent, challenge, public_key}
//	POST /api/v1/executor/actions/{id}/revert {nonce, assertion}
//
// Who asks (Step 137 [DECIDE]): only a front named in ZHEN_REVERT_FRONTS
// (default empty: every call is 403), by its service token, whose signed act
// claim names the person (act.sub), their roles (admin needed) and factors
// (hwk needed). The person's own token never leaves the front (ADR-103
// section 4), and a service that is not a front cannot claim a person.
//
// The challenge binds the whole signed revert (champion.RevertSpec: action,
// snapshot row, path, the hashes, whether the file existed) and a one-use
// nonce: SHA-256("unheaded-zhen-revert-v1" 0x00 canonical-spec nonce). The
// issuer checks the touch (POST /mfa/assert/begin|verify, AUTH_MFA_VERIFIERS
// names zhen-agentd); then the executor's Champion runs RevertAction, which
// checks the snapshot row and the file again and refuses a file changed
// since (409). Every refusal and every revert is audited with the person
// and the key.

const (
	revertNonceTTL   = 2 * time.Minute
	maxRevertNonces  = 1000
	maxRevertBody    = 16 << 10
	revertDomain     = "unheaded-zhen-revert-v1"
	envRevertFronts  = "ZHEN_REVERT_FRONTS"
	issuerAudience   = "unheaded-auth"
	revertCallPrefix = "/api/v1/executor/actions/"
)

// keyChecker is the issuer's two calls (cmd/unheaded-auth mfa_assert.go).
type keyChecker interface {
	Begin(ctx context.Context, user string, authTime int64, challenge []byte) (json.RawMessage, error)
	Verify(ctx context.Context, user string, challenge []byte, assertion json.RawMessage) (credential string, err error)
}

// snapshotLister finds the executor's snapshot rows of an action.
type snapshotLister interface {
	SnapshotsOfAction(ctx context.Context, actionID int64) ([]champion.SnapshotRecord, error)
}

type revertNonce struct {
	action  int64
	spec    champion.RevertSpec
	front   string
	user    string
	chal    []byte
	expires time.Time
}

type revertAPI struct {
	root        string
	fronts      []string
	snaps       snapshotLister
	newChampion func(id string) (*champion.Champion, error) // nil: the executor is off
	keys        keyChecker
	audit       claudebridge.ConfirmAuditor
	now         func() time.Time

	mu     sync.Mutex
	nonces map[string]revertNonce
}

// person is who asks: the front, and the person it vouches for.
type person struct {
	front, user string
	authTime    int64 // when they logged in, 0 when the front did not say
}

// errStatus carries the status to answer.
type errStatus struct {
	code int
	msg  string
}

func (e errStatus) Error() string { return e.msg }

func refusal(code int, msg string) error { return errStatus{code, msg} }

// whoAsks checks the caller: a named front, acting for an admin with hwk.
func (a *revertAPI) whoAsks(r *http.Request) (person, error) {
	id := auth.IdentityFromContext(r.Context())
	if id == nil {
		return person{}, refusal(http.StatusUnauthorized, "no identity")
	}
	p := person{front: id.Subject, user: id.Extra["act"]}
	switch {
	case !slices.Contains(id.Roles, auth.RoleService) || !slices.Contains(a.fronts, id.Subject):
		return p, refusal(http.StatusForbidden, "not a front named in "+envRevertFronts)
	case p.user == "":
		return p, refusal(http.StatusForbidden, "no person in the token (act)")
	case !slices.Contains(strings.Split(id.Extra["act_roles"], ","), auth.RoleAdmin):
		return p, refusal(http.StatusForbidden, "the person is not an admin")
	case !slices.Contains(strings.Split(id.Extra["act_amr"], ","), "hwk"):
		return p, refusal(http.StatusForbidden, "the person's session holds no security key (hwk)")
	}
	if at, err := strconv.ParseInt(id.Extra["act_auth_time"], 10, 64); err == nil {
		p.authTime = at
	}
	return p, nil
}

func actionID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, refusal(http.StatusBadRequest, "action id must be a positive integer")
	}
	return id, nil
}

// specOf is the one executor snapshot row of the action, as a revert.
func (a *revertAPI) specOf(ctx context.Context, id int64) (champion.RevertSpec, error) {
	recs, err := a.snaps.SnapshotsOfAction(ctx, id)
	if err != nil {
		return champion.RevertSpec{}, refusal(http.StatusServiceUnavailable, "snapshots: "+err.Error())
	}
	if len(recs) != 1 {
		return champion.RevertSpec{}, refusal(http.StatusNotFound, fmt.Sprintf("action %d has %d snapshot rows the executor wrote; a revert needs exactly one", id, len(recs)))
	}
	spec, err := champion.SpecFor(recs[0])
	if err != nil {
		return champion.RevertSpec{}, refusal(http.StatusConflict, err.Error())
	}
	if !strings.HasPrefix(spec.Path, a.root+"/") {
		return champion.RevertSpec{}, refusal(http.StatusConflict, "the change is outside the executor's root")
	}
	return spec, nil
}

// revertChallenge is SHA-256 over the domain, the canonical spec and nonce.
func revertChallenge(spec champion.RevertSpec, nonce []byte) ([]byte, error) {
	canon, err := json.Marshal(spec.Args()) // map keys sorted: canonical
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	h.Write([]byte(revertDomain))
	h.Write([]byte{0})
	h.Write(canon)
	h.Write(nonce)
	return h.Sum(nil), nil
}

func (a *revertAPI) putNonce(n revertNonce) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	key := base64.RawURLEncoding.EncodeToString(raw)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	for k, v := range a.nonces {
		if now.After(v.expires) {
			delete(a.nonces, k)
		}
	}
	if len(a.nonces) >= maxRevertNonces {
		return "", refusal(http.StatusServiceUnavailable, "too many open reverts")
	}
	a.nonces[key] = n
	return key, nil
}

// takeNonce spends a nonce: once, for the same action, front and person.
func (a *revertAPI) takeNonce(key string, id int64, p person) (revertNonce, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n, ok := a.nonces[key]
	if !ok {
		return revertNonce{}, false
	}
	delete(a.nonces, key)
	return n, n.action == id && n.front == p.front && n.user == p.user && !a.now().After(n.expires)
}

func (a *revertAPI) record(ctx context.Context, action string, id int64, p person, chal []byte, reason, credential string) {
	if a.audit == nil {
		return
	}
	a.audit.Confirmation(ctx, claudebridge.ConfirmRecord{
		Tool: champion.RevertTool, Action: action, QueueID: "action-" + strconv.FormatInt(id, 10),
		CallSHA256: hex.EncodeToString(chal), DecidedBy: p.user, Source: "zhen-agentd",
		Reason: strings.TrimSpace(reason + " (front " + p.front + ")"), DeviceKey: credential,
	})
}

func (a *revertAPI) fail(w http.ResponseWriter, r *http.Request, id int64, p person, chal []byte, err error) {
	code, msg := http.StatusInternalServerError, err.Error()
	var es errStatus
	if errors.As(err, &es) {
		code = es.code
	}
	a.record(r.Context(), "api_revert_refused", id, p, chal, msg, "")
	writeRevertJSON(w, code, map[string]string{"error": msg})
}

func writeRevertJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, code, v)
}

// handleChallenge is GET .../{id}/revert-challenge.
func (a *revertAPI) handleChallenge(w http.ResponseWriter, r *http.Request) {
	id, err := actionID(r)
	p, perr := a.whoAsks(r)
	if err == nil {
		err = perr
	}
	if err == nil && a.newChampion == nil {
		err = refusal(http.StatusServiceUnavailable, "the executor is off")
	}
	var spec champion.RevertSpec
	if err == nil {
		spec, err = a.specOf(r.Context(), id)
	}
	if err != nil {
		a.fail(w, r, id, p, nil, err)
		return
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		a.fail(w, r, id, p, nil, err)
		return
	}
	chal, err := revertChallenge(spec, nonce)
	if err != nil {
		a.fail(w, r, id, p, nil, err)
		return
	}
	key, err := a.putNonce(revertNonce{action: id, spec: spec, front: p.front, user: p.user, chal: chal, expires: a.now().Add(revertNonceTTL)})
	if err != nil {
		a.fail(w, r, id, p, chal, err)
		return
	}
	pk, err := a.keys.Begin(r.Context(), p.user, p.authTime, chal)
	if err != nil {
		a.takeNonce(key, id, p)
		a.fail(w, r, id, p, chal, refusal(http.StatusBadGateway, "issuer: "+err.Error()))
		return
	}
	out := map[string]any{"nonce": key, "path": strings.TrimPrefix(spec.Path, a.root+"/"),
		"challenge": base64.RawURLEncoding.EncodeToString(chal), "public_key": pk}
	if spec.Absent {
		out["absent"] = true
	} else {
		out["expect_sha256"] = spec.ExpectSHA
	}
	writeRevertJSON(w, http.StatusOK, out)
}

type revertRequest struct {
	Nonce     string          `json:"nonce"`
	Assertion json.RawMessage `json:"assertion"`
}

// handleRevert is POST .../{id}/revert {nonce, assertion}.
func (a *revertAPI) handleRevert(w http.ResponseWriter, r *http.Request) {
	id, err := actionID(r)
	p, perr := a.whoAsks(r)
	if err == nil {
		err = perr
	}
	if err == nil && a.newChampion == nil {
		err = refusal(http.StatusServiceUnavailable, "the executor is off")
	}
	var req revertRequest
	if err == nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRevertBody))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || req.Nonce == "" || len(req.Assertion) == 0 {
			err = refusal(http.StatusBadRequest, "want {nonce, assertion}")
		} else if _, tail := dec.Token(); !errors.Is(tail, io.EOF) {
			err = refusal(http.StatusBadRequest, "trailing data")
		}
	}
	if err != nil {
		a.fail(w, r, id, p, nil, err)
		return
	}
	n, ok := a.takeNonce(req.Nonce, id, p)
	if !ok {
		a.fail(w, r, id, p, nil, refusal(http.StatusUnauthorized, "no open revert for this nonce, action and person"))
		return
	}
	cred, err := a.keys.Verify(context.WithoutCancel(r.Context()), p.user, n.chal, req.Assertion)
	if err != nil {
		a.fail(w, r, id, p, n.chal, refusal(http.StatusUnauthorized, "the security key check failed: "+err.Error()))
		return
	}
	c, err := a.newChampion("api-" + strconv.FormatInt(id, 10))
	if err == nil {
		err = c.RevertAction(context.WithoutCancel(r.Context()), n.spec)
	}
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, champion.ErrRevertStale) || errors.Is(err, champion.ErrRevertMismatch) || errors.Is(err, champion.ErrRevertAmbiguous) {
			code = http.StatusConflict
		}
		a.record(r.Context(), "api_revert_failed", id, p, n.chal, err.Error(), cred)
		writeRevertJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	a.record(r.Context(), "api_revert_executed", id, p, n.chal, "", cred)
	writeRevertJSON(w, http.StatusOK, map[string]any{"reverted": id, "path": strings.TrimPrefix(n.spec.Path, a.root+"/"), "credential": cred})
}

// register adds the two routes; only called when the executor is on.
func (a *revertAPI) register(mux *http.ServeMux, instrument func(string, http.Handler) http.Handler) {
	if a.nonces == nil {
		a.nonces = map[string]revertNonce{}
	}
	ch := "GET " + revertCallPrefix + "{id}/revert-challenge"
	rv := "POST " + revertCallPrefix + "{id}/revert"
	mux.Handle(ch, instrument(revertCallPrefix+"{id}/revert-challenge", http.HandlerFunc(a.handleChallenge)))
	mux.Handle(rv, instrument(revertCallPrefix+"{id}/revert", http.HandlerFunc(a.handleRevert)))
}

// buildRevertAPI is the API revert beside a running executor. With no front
// named in ZHEN_REVERT_FRONTS every call is 403 and nothing else is needed;
// with one, the issuer (AUTH_OIDC_ISSUER_URL) and this daemon's own key
// (AUTH_KEY_FILE) must be there, or it refuses to start.
func buildRevertAPI(x *executor, snaps champion.SnapshotStore) (*revertAPI, error) {
	lister, ok := snaps.(snapshotLister)
	if !ok {
		return nil, errors.New("the API revert needs the Well's snapshot store")
	}
	a := &revertAPI{root: x.root, snaps: lister, newChampion: x.newChampion, audit: x.audit, now: time.Now,
		fronts: splitFronts(os.Getenv(envRevertFronts))}
	if len(a.fronts) == 0 {
		a.keys = issuerKeys{}
		return a, nil
	}
	iss := strings.TrimRight(os.Getenv("AUTH_OIDC_ISSUER_URL"), "/")
	if !strings.HasPrefix(iss, "https://") {
		return nil, fmt.Errorf("%s names fronts, so AUTH_OIDC_ISSUER_URL must be the issuer's https URL", envRevertFronts)
	}
	m, err := auth.LoadServiceTokenMinter("zhen-agentd", auth.LoadServiceAuthConfig("zhen-agentd").KeyFile)
	if err != nil {
		return nil, fmt.Errorf("%s names fronts, so zhen-agentd needs its own key to ask the issuer: %w", envRevertFronts, err)
	}
	tr, err := pqtls.TransportTrustingDeploymentCA()
	if err != nil {
		return nil, err
	}
	a.keys = issuerKeys{url: iss, client: &http.Client{Timeout: 20 * time.Second, Transport: tr}, minter: m}
	return a, nil
}

// issuerKeys calls the issuer with this daemon's service token.
type issuerKeys struct {
	url    string
	client *http.Client
	minter *auth.ServiceTokenMinter
}

func (k issuerKeys) post(ctx context.Context, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.url+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	h, err := k.minter.AuthorizationHeader(issuerAudience)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", h)
	req.Header.Set("Content-Type", "application/json")
	resp, err := k.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("issuer answered %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(out)
}

func (k issuerKeys) Begin(ctx context.Context, user string, authTime int64, chal []byte) (json.RawMessage, error) {
	var out struct {
		PublicKey json.RawMessage `json:"public_key"`
	}
	err := k.post(ctx, "/mfa/assert/begin", map[string]any{"user": user, "auth_time": authTime, "challenge": base64.RawURLEncoding.EncodeToString(chal)}, &out)
	return out.PublicKey, err
}

func (k issuerKeys) Verify(ctx context.Context, user string, chal []byte, assertion json.RawMessage) (string, error) {
	var out struct {
		Credential string `json:"credential"`
	}
	err := k.post(ctx, "/mfa/assert/verify", map[string]any{"user": user, "challenge": base64.RawURLEncoding.EncodeToString(chal), "assertion": assertion}, &out)
	if err == nil && out.Credential == "" {
		err = errors.New("issuer named no credential")
	}
	return out.Credential, err
}

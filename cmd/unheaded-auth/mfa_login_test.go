// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/webauthn"
	wt "unheaded/pkg/webauthn/webauthntest"
)

const mfaRPID, mfaOrigin = "demo.unheaded.org", "https://demo.unheaded.org"

// mfaRig: "boss" (admin) with two software keys, "nokey" (admin, no key),
// "dev" (operator), all with the fixture's password.
type mfaRig struct {
	ts    *httptest.Server
	iss   *issuer
	clock *fakeClock
	k1    *wt.Authenticator
	k2    *wt.Authenticator
	f     *fixture
	state string
}

const mfaPassword = "correct horse battery"

func keyRecordFor(a *wt.Authenticator, name string) keyRecord {
	return keyRecord{ID: base64.RawURLEncoding.EncodeToString(a.CredID), COSEKey: base64.RawURLEncoding.EncodeToString(a.COSEKey()),
		Alg: a.Alg, Name: name, Added: "2026-12-10T23:00:00Z"}
}

func newMFARig(t *testing.T, mod func(*issuerConfig)) *mfaRig {
	t.Helper()
	f := newFixture(t)
	k1 := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	k2 := wt.New(wt.EdDSA, mfaRPID, mfaOrigin)
	h, err := hashPassword(mfaPassword, testParams)
	if err != nil {
		t.Fatal(err)
	}
	uf := usersFile{Users: []userRecord{
		{Username: "boss", Hash: h, Roles: []string{"admin"}, WebAuthn: []keyRecord{keyRecordFor(k1, "k1"), keyRecordFor(k2, "k2")}},
		{Username: "nokey", Hash: h, Roles: []string{"admin"}},
		{Username: "dev", Hash: h, Roles: []string{"operator"}},
	}}
	raw, _ := json.Marshal(uf)
	if err := os.WriteFile(f.usersFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{now: time.Now()}
	state := t.TempDir()
	ts, iss := serve(t, f, func(c *issuerConfig) {
		c.Clock = clock.Now
		c.StateDir = state
		if mod != nil {
			mod(c)
		}
	})
	setChangedBack(t, iss)
	return &mfaRig{ts: ts, iss: iss, clock: clock, k1: k1, k2: k2, f: f, state: state}
}

func (r *mfaRig) first(t *testing.T, user string) (int, map[string]any) {
	t.Helper()
	resp, out := login(t, r.ts, `{"username":"`+user+`","password":"`+mfaPassword+`"}`)
	return resp.StatusCode, out
}

// challengeOf reads the options' challenge.
func challengeOf(t *testing.T, out map[string]any) []byte {
	t.Helper()
	pk, _ := out["public_key"].(map[string]any)
	c, _ := pk["challenge"].(string)
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || len(b) != 32 {
		t.Fatalf("challenge %q", c)
	}
	return b
}

func assertionOf(a *wt.Authenticator, chal []byte) assertionJSON {
	cd, ad, sig := a.Assert(chal)
	e := base64.RawURLEncoding.EncodeToString
	return assertionJSON{ID: e(a.CredID), ClientDataJSON: e(cd), AuthenticatorData: e(ad), Signature: e(sig)}
}

func (r *mfaRig) second(t *testing.T, ticket string, as ...assertionJSON) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(mfaRequest{Ticket: ticket, Assertions: as})
	resp, err := http.Post(r.ts.URL+"/login/mfa", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (r *mfaRig) claims(t *testing.T, tok string) *auth.Identity {
	t.Helper()
	v := verifier(t, r.ts, "unheaded")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	id, err := v.Authenticate(req.Context(), req)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	return id
}

func TestMFALogin(t *testing.T) {
	r := newMFARig(t, nil)
	// A user who needs no key: a token as before, amr pwd.
	code, out := r.first(t, "dev")
	tok, _ := out["access_token"].(string)
	if code != 200 || tok == "" {
		t.Fatalf("dev: %d %v", code, out)
	}
	if id := r.claims(t, tok); id.Extra["amr"] != "pwd" || id.Extra["auth_time"] == "" {
		t.Fatalf("dev identity %+v", id.Extra)
	}
	// An admin with keys: no token, a ticket and the options.
	code, out = r.first(t, "boss")
	if code != 200 || out["mfa_required"] != true || out["access_token"] != nil || out["keys_needed"] != float64(1) {
		t.Fatalf("boss first step: %d %v", code, out)
	}
	pk := out["public_key"].(map[string]any)
	if pk["rpId"] != mfaRPID || pk["userVerification"] != "preferred" || len(pk["allowCredentials"].([]any)) != 2 {
		t.Fatalf("options %v", pk)
	}
	ticket := out["ticket"].(string)
	chal := challengeOf(t, out)
	code, out = r.second(t, ticket, assertionOf(r.k1, chal))
	tok, _ = out["access_token"].(string)
	if code != 200 || tok == "" {
		t.Fatalf("second step: %d %v", code, out)
	}
	id := r.claims(t, tok)
	if !id.HasRole("admin") || id.Extra["amr"] != "pwd,hwk" || id.Extra["auth_time"] == "" {
		t.Fatalf("boss identity %+v %+v", id.Roles, id.Extra)
	}
	// The same ticket again, with a good assertion for its own challenge:
	// refused, a ticket is good once.
	if code, _ := r.second(t, ticket, assertionOf(r.k2, chal)); code != 401 {
		t.Fatalf("a ticket used twice: %d", code)
	}
}

// Step 78: an admin without a key gets a token with no role, good only for
// enrolling one.
func TestMFAEnrolOnly(t *testing.T) {
	r := newMFARig(t, nil)
	code, out := r.first(t, "nokey")
	tok, _ := out["access_token"].(string)
	if code != 200 || tok == "" {
		t.Fatalf("%d %v", code, out)
	}
	id := r.claims(t, tok)
	if len(id.Roles) != 0 || id.Extra["mfa"] != "enrol" || id.Extra["amr"] != "pwd" {
		t.Fatalf("identity %+v %+v", id.Roles, id.Extra)
	}
	// With AUTH_MFA_MIN_KEYS=3, boss's two keys are too few too.
	r2 := newMFARig(t, func(c *issuerConfig) { c.MFAMinKeys = 3 })
	_, out = r2.first(t, "boss")
	if out["access_token"] == nil || out["mfa_required"] != nil {
		t.Fatalf("too few keys: %v", out)
	}
	if id := r2.claims(t, out["access_token"].(string)); len(id.Roles) != 0 {
		t.Fatal("admin power without enough keys")
	}
}

func TestMFATwoKeys(t *testing.T) {
	r := newMFARig(t, func(c *issuerConfig) { c.MFAMinKeys = 2 })
	_, out := r.first(t, "boss")
	if out["keys_needed"] != float64(2) {
		t.Fatalf("%v", out)
	}
	chal := challengeOf(t, out)
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, chal), assertionOf(r.k1, chal)); code != 401 {
		t.Fatalf("the same key twice: %d", code)
	}
	_, out = r.first(t, "boss")
	chal = challengeOf(t, out)
	if code, out := r.second(t, out["ticket"].(string), assertionOf(r.k1, chal), assertionOf(r.k2, chal)); code != 200 || out["access_token"] == nil {
		t.Fatalf("two keys: %d %v", code, out)
	}
}

func TestMFARefuses(t *testing.T) {
	r := newMFARig(t, nil)
	other := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	// An expired ticket.
	_, out := r.first(t, "boss")
	chal := challengeOf(t, out)
	r.clock.Add(ticketTTL + time.Second)
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, chal)); code != 401 {
		t.Fatalf("expired ticket: %d", code)
	}
	// An assertion for another challenge.
	_, out = r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, []byte("another challenge, not this one"))); code != 401 {
		t.Fatalf("other challenge: %d", code)
	}
	// A key that is not the user's.
	_, out = r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(other, challengeOf(t, out))); code != 401 {
		t.Fatalf("someone else's key: %d", code)
	}
	// An unknown ticket.
	if code, _ := r.second(t, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", assertionOf(r.k1, chal)); code != 401 {
		t.Fatal("unknown ticket")
	}
	// A counter that went back: refused, counted. A good login stores the
	// key's counter first.
	_, out = r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out))); code != 200 {
		t.Fatal("a good login")
	}
	_, out = r.first(t, "boss")
	before := counterValue(t, "unheaded_auth_mfa_counter_regressed_total")
	r.k1.Count = 0 // the next assertion says 1, below what was stored
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out))); code != 401 {
		t.Fatal("a counter that went back was accepted")
	}
	if counterValue(t, "unheaded_auth_mfa_counter_regressed_total") != before+1 {
		t.Fatal("the regression was not counted")
	}
}

// A ticket for one user cannot carry another's assertion.
func TestMFATicketBoundToUser(t *testing.T) {
	r := newMFARig(t, nil)
	h, _ := hashPassword(mfaPassword, testParams)
	k3 := wt.New(wt.EdDSA, mfaRPID, mfaOrigin)
	uf, err := readUsersFile(r.f.usersFile)
	if err != nil {
		t.Fatal(err)
	}
	uf.Users = append(uf.Users, userRecord{Username: "boss2", Hash: h, Roles: []string{"admin"}, WebAuthn: []keyRecord{keyRecordFor(k3, "k3")}})
	if err := writeUsersFile(r.f.usersFile, uf); err != nil {
		t.Fatal(err)
	}
	if err := r.iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	_, out := r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(k3, challengeOf(t, out))); code != 401 {
		t.Fatal("boss's ticket took boss2's key")
	}
}

// Each failed second step counts against the pair once; a good password
// does not wipe that count.
func TestMFALockout(t *testing.T) {
	r := newMFARig(t, func(c *issuerConfig) { c.Lockout = lockoutLimits{PerPair: 3, PerSource: 100, Window: time.Hour} })
	for i := 0; i < 3; i++ {
		code, out := r.first(t, "boss")
		if code != 200 {
			t.Fatalf("attempt %d: first step %d %v", i, code, out)
		}
		if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, []byte("wrong challenge"))); code != 401 {
			t.Fatalf("attempt %d: %d", i, code)
		}
	}
	if code, _ := r.first(t, "boss"); code != http.StatusTooManyRequests {
		t.Fatalf("after three failed key steps the pair is not locked: %d", code)
	}
}

// The first step tells nothing new: an unknown user and a wrong password
// answer alike, and only a right password reveals mfa_required.
func TestMFANoOracle(t *testing.T) {
	r := newMFARig(t, nil)
	c1, o1 := login(t, r.ts, `{"username":"boss","password":"wrong password here"}`)
	c2, o2 := login(t, r.ts, `{"username":"nobody-at-all","password":"wrong password here"}`)
	if c1.StatusCode != c2.StatusCode || len(o1) != len(o2) || o1["error"] != o2["error"] || o1["mfa_required"] != nil {
		t.Fatalf("%d %v / %d %v", c1.StatusCode, o1, c2.StatusCode, o2)
	}
}

func counterValue(t *testing.T, name string) float64 {
	t.Helper()
	switch name {
	case "unheaded_auth_mfa_counter_regressed_total":
		return mfaCounterRegressed.Value()
	}
	t.Fatalf("no counter %s", name)
	return 0
}

var _ = webauthn.AlgES256

// The "Add a security key" window names the enrolled keys (Stevie,
// 2026-12-17). /login says them only with a right password and only for a
// user who needs a key: with the key step's options, and with the
// enrol-only token. Nobody else's answer holds them.
func TestLoginNamesEnrolledKeysOnlyAfterThePassword(t *testing.T) {
	r := newMFARig(t, nil)
	names := func(out map[string]any) []string {
		t.Helper()
		raw, ok := out["key_names"].([]any)
		if !ok {
			t.Fatalf("key_names is %T (%v), want a list", out["key_names"], out["key_names"])
		}
		var s []string
		for _, n := range raw {
			s = append(s, n.(string))
		}
		return s
	}
	_, out := r.first(t, "boss")
	if got := names(out); len(got) != 2 || got[0] != "k1" || got[1] != "k2" {
		t.Fatalf("boss: key_names %v, want k1 k2", got)
	}
	// No key yet: the enrol-only token, and an empty list, not null.
	_, out = r.first(t, "nokey")
	if out["access_token"] == nil || len(names(out)) != 0 {
		t.Fatalf("nokey: %v", out)
	}
	// A user who needs no key: no such field.
	_, out = r.first(t, "dev")
	if _, has := out["key_names"]; has || out["access_token"] == nil {
		t.Fatalf("dev: %v", out)
	}
	// A wrong password, and a user who does not exist: the same answer,
	// and no names.
	for _, body := range []string{`{"username":"boss","password":"not the password"}`, `{"username":"nobody","password":"not the password"}`} {
		resp, out := login(t, r.ts, body)
		if resp.StatusCode != http.StatusUnauthorized || len(out) != 1 || out["error"] != "invalid_credentials" {
			t.Fatalf("%s: %d %v", body, resp.StatusCode, out)
		}
	}
}

// setChangedBack makes a rig's users ones whose factors last changed a
// minute ago. A rig writes its users file in the second its tests log in,
// and a login in the second of a change is not after it.
func setChangedBack(t *testing.T, iss *issuer) {
	t.Helper()
	iss.reloadMu.Lock()
	defer iss.reloadMu.Unlock()
	iss.changedMu.Lock()
	defer iss.changedMu.Unlock()
	for name, u := range iss.seen.m {
		u.Changed = u.Changed.Add(-time.Minute)
		iss.seen.m[name] = u
		iss.changedAt[name] = u.Changed
	}
	raw, err := json.Marshal(iss.seen.m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(iss.seen.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	wt "unheaded/pkg/webauthn/webauthntest"
)

func (r *mfaRig) post(t *testing.T, path, bearer string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, r.ts.URL+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	b, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out
}

// tokenOf logs user in with the password alone and returns the token
// (users who need no key, or the enrol-only token).
func (r *mfaRig) tokenOf(t *testing.T, user string) string {
	t.Helper()
	_, out := r.first(t, user)
	tok, _ := out["access_token"].(string)
	if tok == "" {
		t.Fatalf("no token for %s: %v", user, out)
	}
	return tok
}

// touchToken logs boss in with a key: a fresh hwk token.
func (r *mfaRig) touchToken(t *testing.T) string {
	t.Helper()
	_, out := r.first(t, "boss")
	_, out2 := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out)))
	tok, _ := out2["access_token"].(string)
	if tok == "" {
		t.Fatalf("no touch token: %v", out2)
	}
	return tok
}

// laterTouch is touchToken a moment later: a login made before a key was
// added begins no further enrolment.
func (r *mfaRig) laterTouch(t *testing.T) string {
	t.Helper()
	r.clock.Add(2 * time.Second)
	return r.touchToken(t)
}

// hostCode runs `user key enrol-code` for user and returns the code.
func (r *mfaRig) hostCode(t *testing.T, user string) string {
	t.Helper()
	code, out, errs := runKey(t, "key", "enrol-code", user, "--users-file", r.f.usersFile, "--state-dir", r.state)
	if code != 0 {
		t.Fatalf("enrol-code: %s", errs)
	}
	for _, line := range strings.Split(out, "\n") {
		if l := strings.TrimSpace(line); codeShape.MatchString(l) {
			return l
		}
	}
	t.Fatal("no code printed")
	return ""
}

// enrol runs begin then finish with key a, named name.
func (r *mfaRig) enrol(t *testing.T, tok string, begin map[string]any, a *wt.Authenticator, name string) (int, map[string]any) {
	t.Helper()
	code, out := r.post(t, "/mfa/enrol/begin", tok, begin)
	if code != 200 {
		return code, out
	}
	pk := out["public_key"].(map[string]any)
	chal, _ := base64.RawURLEncoding.DecodeString(pk["challenge"].(string))
	cd, att := a.Register(chal)
	e := base64.RawURLEncoding.EncodeToString
	return r.post(t, "/mfa/enrol/finish", tok, map[string]any{"enrol_ticket": out["enrol_ticket"], "name": name, "client_data_json": e(cd), "attestation_object": e(att)})
}

func TestEnrolFirstKey(t *testing.T) {
	r := newMFARig(t, nil)
	tok := r.tokenOf(t, "nokey")
	k := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	code := r.hostCode(t, "nokey")
	if c, out := r.enrol(t, tok, map[string]any{"password": mfaPassword, "code": strings.ToLower(code)}, k, "first"); c != 200 || out["enrolled"] != "first" {
		t.Fatalf("enrol: %d %v", c, out)
	}
	// Usable at the next login: now the key is asked for.
	_, out := r.first(t, "nokey")
	if out["mfa_required"] != true {
		t.Fatalf("after enrolling: %v", out)
	}
	if c, out := r.second(t, out["ticket"].(string), assertionOf(k, challengeOf(t, out))); c != 200 || out["access_token"] == nil {
		t.Fatalf("login with the new key: %d %v", c, out)
	}
	// The code was used.
	tok = r.tokenOf(t, "dev")
	if c, _ := r.post(t, "/mfa/enrol/begin", tok, map[string]any{"password": mfaPassword, "code": code}); c == 200 {
		t.Fatal("a used code (for another user) was taken")
	}
}

func TestEnrolRefuses(t *testing.T) {
	r := newMFARig(t, nil)
	tok := r.tokenOf(t, "nokey")
	k := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	code := r.hostCode(t, "nokey")
	for name, body := range map[string]map[string]any{
		"wrong password": {"password": "not the password at all", "code": code},
		"no code":        {"password": mfaPassword},
		"wrong code":     {"password": mfaPassword, "code": "AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA"},
	} {
		if c, _ := r.post(t, "/mfa/enrol/begin", tok, body); c == 200 {
			t.Errorf("%s: begun", name)
		}
	}
	if c, _ := r.post(t, "/mfa/enrol/begin", "", map[string]any{"password": mfaPassword, "code": code}); c != 401 {
		t.Errorf("no token: %d", c)
	}
	// An expired code.
	r.clock.Add(enrolCodeTTL + time.Second)
	tok = r.tokenOf(t, "nokey")
	if c, _ := r.post(t, "/mfa/enrol/begin", tok, map[string]any{"password": mfaPassword, "code": code}); c == 200 {
		t.Error("an expired code was taken")
	}
	// A later key needs a fresh touch: boss's password token is not one.
	r2 := newMFARig(t, func(c *issuerConfig) { c.MFARoles = []string{"operator"} }) // boss (admin) logs in with the password alone
	if c, _ := r2.enrol(t, r2.tokenOf(t, "boss"), map[string]any{"password": mfaPassword}, k, "third"); c == 200 {
		t.Error("a later key without a touch")
	}
}

func TestEnrolLaterKey(t *testing.T) {
	r := newMFARig(t, nil)
	touch := r.touchToken(t)
	k3 := wt.New(wt.EdDSA, mfaRPID, mfaOrigin)
	if c, out := r.enrol(t, touch, map[string]any{"password": mfaPassword}, k3, "k3"); c != 200 {
		t.Fatalf("later key: %d %v", c, out)
	}
	// The touch grows stale.
	touch = r.laterTouch(t)
	r.clock.Add(freshTouch + time.Second)
	if c, _ := r.enrol(t, touch, map[string]any{"password": mfaPassword}, wt.New(wt.EdDSA, mfaRPID, mfaOrigin), "k4"); c == 200 {
		t.Fatal("a stale touch")
	}
	// A name used twice; a credential already enrolled (anyone's).
	if c, _ := r.enrol(t, r.laterTouch(t), map[string]any{"password": mfaPassword}, wt.New(wt.EdDSA, mfaRPID, mfaOrigin), "k3"); c == 200 {
		t.Fatal("a key name twice")
	}
	if c, _ := r.enrol(t, r.laterTouch(t), map[string]any{"password": mfaPassword}, k3, "k3-again"); c == 200 {
		t.Fatal("a credential enrolled twice")
	}
	// A ninth key.
	for i := 0; i < 5; i++ {
		if c, out := r.enrol(t, r.laterTouch(t), map[string]any{"password": mfaPassword}, wt.New(wt.EdDSA, mfaRPID, mfaOrigin), "x"+string(rune('a'+i))); c != 200 {
			t.Fatalf("key %d: %d %v", 4+i, c, out)
		}
	}
	if c, _ := r.enrol(t, r.laterTouch(t), map[string]any{"password": mfaPassword}, wt.New(wt.EdDSA, mfaRPID, mfaOrigin), "ninth"); c == 200 {
		t.Fatal("a ninth key")
	}
}

func TestEnrolFinishOnce(t *testing.T) {
	r := newMFARig(t, nil)
	touch := r.touchToken(t)
	_, out := r.post(t, "/mfa/enrol/begin", touch, map[string]any{"password": mfaPassword})
	pk := out["public_key"].(map[string]any)
	chal, _ := base64.RawURLEncoding.DecodeString(pk["challenge"].(string))
	k := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	cd, att := k.Register(chal)
	e := base64.RawURLEncoding.EncodeToString
	body := map[string]any{"enrol_ticket": out["enrol_ticket"], "name": "once", "client_data_json": e(cd), "attestation_object": e(att)}
	if c, _ := r.post(t, "/mfa/enrol/finish", touch, body); c != 200 {
		t.Fatal("finish")
	}
	body["name"] = "twice"
	if c, _ := r.post(t, "/mfa/enrol/finish", touch, body); c == 200 {
		t.Fatal("a begin finished twice")
	}
	// Another user's token cannot finish boss's enrolment.
	touch = r.laterTouch(t)
	_, out = r.post(t, "/mfa/enrol/begin", touch, map[string]any{"password": mfaPassword})
	chal, _ = base64.RawURLEncoding.DecodeString(out["public_key"].(map[string]any)["challenge"].(string))
	cd, att = wt.New(wt.ES256, mfaRPID, mfaOrigin).Register(chal)
	body = map[string]any{"enrol_ticket": out["enrol_ticket"], "name": "stolen", "client_data_json": e(cd), "attestation_object": e(att)}
	if c, _ := r.post(t, "/mfa/enrol/finish", r.tokenOf(t, "dev"), body); c == 200 {
		t.Fatal("dev finished boss's enrolment")
	}
}

// Step 99: a reset at the host is noticed at the next reload.
func TestMFAResetNoticed(t *testing.T) {
	r := newMFARig(t, nil)
	before := mfaResets.Value()
	prev := readConfirmWord
	readConfirmWord = func() (string, error) { return "reset", nil }
	t.Cleanup(func() { readConfirmWord = prev })
	if code, _, errs := runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile, "--state-dir", r.state); code != 0 {
		t.Fatal(errs)
	}
	if err := r.iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	if mfaResets.Value() != before+1 {
		t.Fatal("the reset was not counted")
	}
	if err := r.iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	if mfaResets.Value() != before+1 {
		t.Fatal("one reset counted twice")
	}
	// boss now gets the enrol-only token.
	if _, out := r.first(t, "boss"); out["mfa_required"] != nil {
		t.Fatal("still asked for a key after the reset")
	}
}

// Step 105: enrolments racing for one user keep the file whole.
func TestEnrolRace(t *testing.T) {
	r := newMFARig(t, nil)
	touch := r.touchToken(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			r.enrol(t, touch, map[string]any{"password": mfaPassword}, wt.New(wt.EdDSA, mfaRPID, mfaOrigin), "race"+string(rune('a'+i)))
		})
	}
	wg.Wait()
	users, err := loadUsers(r.f.usersFile)
	if err != nil {
		t.Fatalf("the file after the race: %v", err)
	}
	if n := len(users["boss"].keys); n < 3 || n > maxKeysPerUser {
		t.Fatalf("%d keys after the race", n)
	}
}

// Below AUTH_MFA_MIN_KEYS no key step can be passed, so no hwk token
// exists: each key up to the floor needs a host code, as the first does
// (S-KEY-GATE Step 128 [DECIDE]). At the floor, logins need the keys.
func TestEnrolUpToTheFloor(t *testing.T) {
	r := newMFARig(t, func(c *issuerConfig) { c.MFAMinKeys = 2 })
	tok := r.tokenOf(t, "nokey")
	ka := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	ka.UV = true
	if code, out := r.enrol(t, tok, map[string]any{"password": mfaPassword, "code": r.hostCode(t, "nokey")}, ka, "a"); code != 200 {
		t.Fatalf("first key: %d %v", code, out)
	}
	if err := r.iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	// One key of two: still the enrol-only token, and no key step.
	r.clock.Add(2 * time.Second)
	tok = r.tokenOf(t, "nokey")
	kb := wt.New(wt.EdDSA, mfaRPID, mfaOrigin)
	if code, _ := r.enrol(t, tok, map[string]any{"password": mfaPassword}, kb, "b"); code != 401 {
		t.Fatalf("second key below the floor without a code: %d", code)
	}
	if code, out := r.enrol(t, tok, map[string]any{"password": mfaPassword, "code": r.hostCode(t, "nokey")}, kb, "b"); code != 200 {
		t.Fatalf("second key with a code: %d %v", code, out)
	}
	if err := r.iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	// At the floor: the password alone gives no token, and a third key
	// needs a touch, not a code.
	_, out := r.first(t, "nokey")
	if out["mfa_required"] != true || out["access_token"] != nil {
		t.Fatalf("at the floor: %v", out)
	}
	kc := wt.New(wt.EdDSA, mfaRPID, mfaOrigin)
	if code, _ := r.enrol(t, tok, map[string]any{"password": mfaPassword, "code": r.hostCode(t, "nokey")}, kc, "c"); code != 401 {
		t.Fatalf("a key past the floor with a code and no touch: %d", code)
	}
}

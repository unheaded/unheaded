// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"unheaded/pkg/auth/authtest"
	wt "unheaded/pkg/webauthn/webauthntest"
)

// S-KEY-GATE Step 138: a service named in AUTH_MFA_VERIFIERS asks for one
// key touch over a challenge of its own.
func newAssertRig(t *testing.T, verifiers ...string) (*mfaRig, *authtest.Fixture) {
	t.Helper()
	f := authtest.New(t, serviceName, "zhen-agentd", "dashboard-backend")
	r := newMFARig(t, func(c *issuerConfig) {
		c.MFAVerifiers = verifiers
		c.TrustDir = f.Trust
	})
	return r, f
}

func (r *mfaRig) postAuth(t *testing.T, path, authz string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, r.ts.URL+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if authz != "" {
		req.Header.Set("Authorization", authz)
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

func newChallenge(t *testing.T) ([]byte, string) {
	t.Helper()
	c := make([]byte, 32)
	if _, err := rand.Read(c); err != nil {
		t.Fatal(err)
	}
	return c, base64.RawURLEncoding.EncodeToString(c)
}

func TestAssertForAService(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd")
	agentd := f.Bearer("zhen-agentd", serviceName)
	chal, c64 := newChallenge(t)

	code, out := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": c64, "auth_time": r.clock.Now().Unix()})
	if code != 200 {
		t.Fatalf("begin: %d %v", code, out)
	}
	pk := out["public_key"].(map[string]any)
	if pk["challenge"] != c64 || len(pk["allowCredentials"].([]any)) != 2 {
		t.Fatalf("options %v", pk)
	}
	// The same challenge twice: refused (one open check per challenge).
	if code, _ := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": c64, "auth_time": r.clock.Now().Unix()}); code != 409 {
		t.Fatalf("begin twice: %d", code)
	}
	code, out = r.postAuth(t, "/mfa/assert/verify", agentd, map[string]any{"user": "boss", "challenge": c64, "assertion": assertionOf(r.k1, chal)})
	if code != 200 || out["credential"] != "k1" {
		t.Fatalf("verify: %d %v", code, out)
	}
	// A second verify of the same challenge: refused.
	if code, _ := r.postAuth(t, "/mfa/assert/verify", agentd, map[string]any{"user": "boss", "challenge": c64, "assertion": assertionOf(r.k1, chal)}); code != 401 {
		t.Fatalf("verify twice: %d", code)
	}
}

func TestAssertRefuses(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd")
	agentd := f.Bearer("zhen-agentd", serviceName)
	_, c64 := newChallenge(t)
	begin := map[string]any{"user": "boss", "challenge": c64, "auth_time": r.clock.Now().Unix()}

	for name, authz := range map[string]string{
		"no token":                     "",
		"a user's token":               "Bearer " + r.tokenOf(t, "dev"),
		"a service key not trusted":    f.StrangerBearer("zhen-agentd", serviceName),
		"a token for another audience": f.Bearer("zhen-agentd", "wotan"),
	} {
		if code, _ := r.postAuth(t, "/mfa/assert/begin", authz, begin); code != 401 {
			t.Errorf("%s: %d, want 401", name, code)
		}
	}
	if code, _ := r.postAuth(t, "/mfa/assert/begin", f.Bearer("dashboard-backend", serviceName), begin); code != 403 {
		t.Errorf("a caller not in AUTH_MFA_VERIFIERS: %d, want 403", code)
	}
	for _, bad := range []string{"", "AAAA", base64.RawURLEncoding.EncodeToString(make([]byte, 33)), "not base64!"} {
		if code, _ := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": bad, "auth_time": r.clock.Now().Unix()}); code != 400 {
			t.Errorf("challenge %q: %d, want 400", bad, code)
		}
	}
	if code, _ := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "nokey", "challenge": c64, "auth_time": r.clock.Now().Unix()}); code != 404 {
		t.Errorf("a user without keys: %d, want 404", code)
	}

	// Verify without a begin; with an assertion over another challenge;
	// for another user than the one begun; with an unenrolled key.
	other, _ := newChallenge(t)
	chal, c64b := newChallenge(t)
	if code, _ := r.postAuth(t, "/mfa/assert/verify", agentd, map[string]any{"user": "boss", "challenge": c64b, "assertion": assertionOf(r.k1, chal)}); code != 401 {
		t.Errorf("verify without begin: %d", code)
	}
	for name, tc := range map[string]struct {
		user string
		a    assertionJSON
	}{
		"signed over another challenge": {"boss", assertionOf(r.k1, other)},
		"another user than begun":       {"dev", assertionOf(r.k1, chal)},
		"an unenrolled key":             {"boss", assertionOf(wt.New(wt.ES256, mfaRPID, mfaOrigin), chal)},
	} {
		chal2, c := newChallenge(t)
		if tc.user == "boss" && name != "signed over another challenge" {
			tc.a = assertionOf(wt.New(wt.ES256, mfaRPID, mfaOrigin), chal2)
		} else if name == "another user than begun" {
			tc.a = assertionOf(r.k1, chal2)
		}
		if code, _ := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": c, "auth_time": r.clock.Now().Unix()}); code != 200 {
			t.Fatalf("%s: begin %d", name, code)
		}
		if code, _ := r.postAuth(t, "/mfa/assert/verify", agentd, map[string]any{"user": tc.user, "challenge": c, "assertion": tc.a}); code != 401 {
			t.Errorf("%s: %d, want 401", name, code)
		}
	}

	// Not configured: every call is 403.
	r2, f2 := newAssertRig(t)
	if code, _ := r2.postAuth(t, "/mfa/assert/begin", f2.Bearer("zhen-agentd", serviceName), begin); code != 403 {
		t.Errorf("no AUTH_MFA_VERIFIERS: %d, want 403", code)
	}
}

// A key's counter that went back is refused here as at login.
func TestAssertCounterRegressed(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd")
	agentd := f.Bearer("zhen-agentd", serviceName)
	check := func() int {
		chal, c := newChallenge(t)
		r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": c, "auth_time": r.clock.Now().Unix()})
		code, _ := r.postAuth(t, "/mfa/assert/verify", agentd, map[string]any{"user": "boss", "challenge": c, "assertion": assertionOf(r.k1, chal)})
		return code
	}
	if check() != 200 {
		t.Fatal("first check")
	}
	before := mfaCounterRegressed.Value()
	r.k1.Count = 0
	if check() != 401 || mfaCounterRegressed.Value() != before+1 {
		t.Fatal("a counter that went back was accepted or not counted")
	}
}

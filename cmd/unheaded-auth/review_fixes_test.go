// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	wt "unheaded/pkg/webauthn/webauthntest"
)

// The S-KEY-GATE review of 2026-12-11 found these unguarded (F1, F4).

// F1 (ADR-157 Q4): a key that can verify its user is asked to, at enrolment
// and at every login, and one enrolled that way must verify at every login.
// "discouraged" never asked for the YubiKey 5's PIN, and a key enrolled with
// UV could then never log in.
func TestUserVerificationIsAskedAndHeld(t *testing.T) {
	r := newMFARig(t, nil)
	tok := r.tokenOf(t, "nokey")
	code := r.hostCode(t, "nokey")
	c, out := r.post(t, "/mfa/enrol/begin", tok, map[string]any{"password": mfaPassword, "code": code})
	if c != 200 {
		t.Fatalf("begin: %d %v", c, out)
	}
	pk := out["public_key"].(map[string]any)
	sel := pk["authenticatorSelection"].(map[string]any)
	if sel["userVerification"] != "preferred" {
		t.Fatalf("enrolment asks userVerification %v, want preferred", sel["userVerification"])
	}
	// The key verifies its user at enrolment: its entry requires it after.
	k := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	k.UV = true
	chal, _ := base64.RawURLEncoding.DecodeString(pk["challenge"].(string))
	cd, att := k.Register(chal)
	e := base64.RawURLEncoding.EncodeToString
	if c, out := r.post(t, "/mfa/enrol/finish", tok, map[string]any{"enrol_ticket": out["enrol_ticket"], "name": "pin", "client_data_json": e(cd), "attestation_object": e(att)}); c != 200 {
		t.Fatalf("finish: %d %v", c, out)
	}
	_, out = r.first(t, "nokey")
	if lpk := out["public_key"].(map[string]any); lpk["userVerification"] != "preferred" {
		t.Fatalf("login asks userVerification %v, want preferred", lpk["userVerification"])
	}
	k.UV = false // the PIN was not given
	if c, out := r.second(t, out["ticket"].(string), assertionOf(k, challengeOf(t, out))); c == 200 {
		t.Fatalf("a UV key answered without UV was taken: %v", out)
	}
	k.UV = true
	_, out = r.first(t, "nokey")
	if c, out := r.second(t, out["ticket"].(string), assertionOf(k, challengeOf(t, out))); c != 200 || out["access_token"] == nil {
		t.Fatalf("the UV key with its PIN: %d %v", c, out)
	}
}

// F4, E04: a host code opens one enrolment, then it is spent, for the same
// user too.
func TestEnrolHostCodeIsUsedOnce(t *testing.T) {
	r := newMFARig(t, nil)
	tok := r.tokenOf(t, "nokey")
	code := r.hostCode(t, "nokey")
	if c, out := r.post(t, "/mfa/enrol/begin", tok, map[string]any{"password": mfaPassword, "code": code}); c != 200 {
		t.Fatalf("first use: %d %v", c, out)
	}
	if c, out := r.post(t, "/mfa/enrol/begin", tok, map[string]any{"password": mfaPassword, "code": strings.ToLower(code)}); c == 200 {
		t.Fatalf("the same code opened a second enrolment: %v", out)
	}
}

// F4, E07: an enrolment ticket ends with enrolTTL.
func TestEnrolTicketExpires(t *testing.T) {
	r := newMFARig(t, nil)
	tok := r.tokenOf(t, "nokey")
	code := r.hostCode(t, "nokey")
	c, out := r.post(t, "/mfa/enrol/begin", tok, map[string]any{"password": mfaPassword, "code": code})
	if c != 200 {
		t.Fatalf("begin: %d %v", c, out)
	}
	pk := out["public_key"].(map[string]any)
	chal, _ := base64.RawURLEncoding.DecodeString(pk["challenge"].(string))
	k := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	cd, att := k.Register(chal)
	r.clock.Add(enrolTTL + 1)
	tok = r.tokenOf(t, "nokey") // the caller's own token is fresh; only the ticket is old
	e := base64.RawURLEncoding.EncodeToString
	if c, out := r.post(t, "/mfa/enrol/finish", tok, map[string]any{"enrol_ticket": out["enrol_ticket"], "name": "late", "client_data_json": e(cd), "attestation_object": e(att)}); c == 200 {
		t.Fatalf("an expired enrolment ticket was taken: %v", out)
	}
}

// F5: the documented off switch is AUTH_MFA_ROLES=none. Unset or empty stays
// the default (admin), so an empty value passed through by compose never
// switches the key step off.
func TestMFARolesOffSwitch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		roles   []string
		bossKey bool // does boss (admin, two keys) get mfa_required?
	}{
		{"unset", nil, true},
		{"empty", splitList(""), true},
		{"none", splitList("none"), false},
		{"operator", splitList("operator"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMFARig(t, func(c *issuerConfig) { c.MFARoles = tc.roles })
			code, out := r.first(t, "boss")
			if code != 200 {
				t.Fatalf("%d %v", code, out)
			}
			if got := out["mfa_required"] == true; got != tc.bossKey {
				t.Fatalf("mfa_required %v, want %v (%v)", got, tc.bossKey, out)
			}
			if !tc.bossKey && out["access_token"] == nil {
				t.Fatalf("no token with the key step off: %v", out)
			}
		})
	}
}

// Second review N3: "none" is the off switch only alone; with a role beside
// it, or in another case, the issuer refuses to start.
func TestMFARolesNoneOnlyAlone(t *testing.T) {
	f := newFixture(t)
	for _, v := range []string{"none,admin", "admin,none", "NONE", "none,none"} {
		_, err := newIssuer(issuerConfig{IssuerURL: "https://auth.test", KeyFile: f.keyFile, UsersFile: f.usersFile, DevPlaintext: true, MFARoles: splitList(v), StateDir: t.TempDir()})
		if err == nil {
			t.Fatalf("AUTH_MFA_ROLES=%s started", v)
		}
	}
}

// Second review N2: an issuer whose key step leaves admins out says so at
// start, so the lockout recovery leaves a line in the log.
func TestMFARolesWithoutAdminIsLogged(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	for _, tc := range []struct {
		roles []string
		warn  bool
	}{{nil, false}, {splitList("admin,operator"), false}, {splitList("none"), true}, {splitList("operator"), true}} {
		buf.Reset()
		newMFARig(t, func(c *issuerConfig) { c.MFARoles = tc.roles })
		if got := strings.Contains(buf.String(), "admins log in without a security key"); got != tc.warn {
			t.Fatalf("roles %v: warning %v, want %v (%s)", tc.roles, got, tc.warn, buf.String())
		}
	}
}

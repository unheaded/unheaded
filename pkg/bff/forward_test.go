// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/bff"
)

const frontName = "zhen-ui-front"

func forwardFixture(t *testing.T) (*auth.ServiceTokenMinter, *auth.EdDSAVerifier) {
	t.Helper()
	f := authtest.New(t, "zhen-agentd", frontName)
	td, err := auth.NewTrustDir(f.Trust)
	if err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewEdDSAVerifier(auth.EdDSAVerifierConfig{Trust: td, Issuer: auth.EdDSAServiceIssuer, Audience: "zhen-agentd", AllowCallers: []string{frontName}})
	if err != nil {
		t.Fatal(err)
	}
	return f.Minter(frontName), v
}

func sessionIdentity(sub string, amr string, roles ...string) *auth.Identity {
	extra := map[string]string{"auth_method": "session"}
	if amr != "" {
		extra["amr"] = amr
	}
	return &auth.Identity{Subject: sub, Roles: roles, Extra: extra}
}

func withAuthTime(id *auth.Identity, at string) *auth.Identity {
	id.Extra["auth_time"] = at
	return id
}

// The app behind a login front learns who is logged in from four headers,
// and gets a token of the front's that says so to the service the app calls.
func TestForwardIdentity(t *testing.T) {
	m, v := forwardFixture(t)
	out := httptest.NewRequest(http.MethodPost, "http://app.invalid/api/v1/query", nil)
	if err := bff.ForwardIdentity(out, withAuthTime(sessionIdentity("dev", "pwd,hwk", "admin", "operator"), "1800000000"), m, "zhen-agentd"); err != nil {
		t.Fatal(err)
	}
	for h, want := range map[string]string{
		bff.HeaderForwardedUser:  "dev",
		bff.HeaderForwardedRoles: "admin,operator",
		bff.HeaderForwardedAMR:   "pwd,hwk",
	} {
		if got := out.Header.Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
	tok := out.Header.Get(bff.HeaderForwardedAct)
	if tok == "" || strings.Contains(tok, " ") {
		t.Fatalf("%s = %q, want a bare token", bff.HeaderForwardedAct, tok)
	}
	// What the app presents is the front's own service token: the service
	// it calls sees the front as the caller and the person in act.
	call := httptest.NewRequest(http.MethodGet, "http://zhen-agentd.invalid/api/v1/whoami", nil)
	call.Header.Set("Authorization", "Bearer "+tok)
	id, err := v.Authenticate(context.Background(), call)
	if err != nil {
		t.Fatalf("the forwarded token is refused at its target: %v", err)
	}
	if id.Subject != frontName || id.Extra["act"] != "dev" || id.Extra["act_roles"] != "admin,operator" || id.Extra["act_amr"] != "pwd,hwk" || id.Extra["act_auth_time"] != "1800000000" {
		t.Fatalf("forwarded token: %+v", id)
	}
}

// The app spends the token later in the request it came with, so each
// request gets one with its whole life ahead of it, never a cached one near
// its end.
func TestForwardIdentity_TokenIsFresh(t *testing.T) {
	f := authtest.New(t, "zhen-agentd", frontName)
	priv, kid, err := auth.LoadPrivateKey(filepath.Join(f.Keys, frontName+".key"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	m, err := auth.NewServiceTokenMinter(frontName, priv, kid, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	left := func() time.Duration {
		t.Helper()
		out := httptest.NewRequest(http.MethodPost, "http://app.invalid/api/v1/query", nil)
		if err := bff.ForwardIdentity(out, sessionIdentity("dev", "pwd", "operator"), m, "zhen-agentd"); err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(out.Header.Get(bff.HeaderForwardedAct), ".")
		if len(parts) != 3 {
			t.Fatalf("token %q", out.Header.Get(bff.HeaderForwardedAct))
		}
		raw, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Exp int64 `json:"exp"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		return time.Unix(c.Exp, 0).Sub(now)
	}
	if got := left(); got != auth.EdDSAServiceTokenTTL {
		t.Fatalf("the first token has %v left, want %v", got, auth.EdDSAServiceTokenTTL)
	}
	now = now.Add(auth.EdDSAServiceTokenTTL - time.Minute)
	if got := left(); got != auth.EdDSAServiceTokenTTL {
		t.Fatalf("a token forwarded four minutes later has %v left, want the whole %v", got, auth.EdDSAServiceTokenTTL)
	}
}

// Nobody logged in: whatever the request carried under these names goes, and
// nothing is put in its place.
func TestForwardIdentity_NobodyClearsTheHeaders(t *testing.T) {
	m, _ := forwardFixture(t)
	out := httptest.NewRequest(http.MethodGet, "http://app.invalid/", nil)
	for _, h := range bff.ForwardedHeaders() {
		out.Header.Set(h, "planted")
	}
	if err := bff.ForwardIdentity(out, nil, m, "zhen-agentd"); err != nil {
		t.Fatal(err)
	}
	for _, h := range bff.ForwardedHeaders() {
		if got := out.Header.Values(h); len(got) != 0 {
			t.Errorf("%s survived with nobody logged in: %q", h, got)
		}
	}
	if len(bff.ForwardedHeaders()) != 4 {
		t.Fatalf("ForwardedHeaders() = %v: this test must clear every one", bff.ForwardedHeaders())
	}
}

// A planted header never rides along with a real identity either.
func TestForwardIdentity_ReplacesPlantedValues(t *testing.T) {
	m, _ := forwardFixture(t)
	out := httptest.NewRequest(http.MethodGet, "http://app.invalid/", nil)
	out.Header.Add(bff.HeaderForwardedUser, "root")
	out.Header.Add(bff.HeaderForwardedRoles, "admin")
	out.Header.Add(bff.HeaderForwardedAMR, "hwk")
	if err := bff.ForwardIdentity(out, sessionIdentity("dev", "", "viewer"), m, "zhen-agentd"); err != nil {
		t.Fatal(err)
	}
	if got := out.Header.Values(bff.HeaderForwardedUser); len(got) != 1 || got[0] != "dev" {
		t.Errorf("user %q", got)
	}
	if got := out.Header.Values(bff.HeaderForwardedRoles); len(got) != 1 || got[0] != "viewer" {
		t.Errorf("roles %q", got)
	}
	// A session with no recorded factor says so with no header, never with
	// the planted one.
	if got := out.Header.Values(bff.HeaderForwardedAMR); len(got) != 0 {
		t.Errorf("amr %q", got)
	}
}

// The name travels percent-encoded: a header holds no raw byte of it that
// could end the line or read as another header.
func TestForwardIdentity_EscapesTheName(t *testing.T) {
	m, v := forwardFixture(t)
	out := httptest.NewRequest(http.MethodGet, "http://app.invalid/", nil)
	if err := bff.ForwardIdentity(out, sessionIdentity("dév%2F,x@example.org", "pwd", "operator"), m, "zhen-agentd"); err != nil {
		t.Fatal(err)
	}
	if got := out.Header.Get(bff.HeaderForwardedUser); got != "d%C3%A9v%252F%2Cx@example.org" {
		t.Fatalf("%s = %q", bff.HeaderForwardedUser, got)
	}
	call := httptest.NewRequest(http.MethodGet, "http://zhen-agentd.invalid/", nil)
	call.Header.Set("Authorization", "Bearer "+out.Header.Get(bff.HeaderForwardedAct))
	if id, err := v.Authenticate(context.Background(), call); err != nil || id.Extra["act"] != "dév%2F,x@example.org" {
		t.Fatalf("act: %v %+v", err, id)
	}
}

// A person the token cannot name is not forwarded by halves: an error, and
// no header left that an app could take for a login.
func TestForwardIdentity_FailsWhole(t *testing.T) {
	m, _ := forwardFixture(t)
	for name, id := range map[string]*auth.Identity{
		"a name longer than a token's act holds": sessionIdentity(strings.Repeat("a", 129), "pwd", "operator"),
		"no name":                                sessionIdentity("", "pwd", "operator"),
		"a role with a comma":                    sessionIdentity("dev", "pwd", "operator,admin"),
	} {
		out := httptest.NewRequest(http.MethodGet, "http://app.invalid/", nil)
		out.Header.Set(bff.HeaderForwardedUser, "planted")
		if err := bff.ForwardIdentity(out, id, m, "zhen-agentd"); err == nil {
			t.Errorf("%s: forwarded", name)
		}
		for _, h := range bff.ForwardedHeaders() {
			if got := out.Header.Values(h); len(got) != 0 {
				t.Errorf("%s: %s left behind: %q", name, h, got)
			}
		}
	}
	out := httptest.NewRequest(http.MethodGet, "http://app.invalid/", nil)
	if err := bff.ForwardIdentity(out, sessionIdentity("dev", "pwd", "operator"), nil, "zhen-agentd"); err == nil {
		t.Error("forwarded with no minter")
	}
}

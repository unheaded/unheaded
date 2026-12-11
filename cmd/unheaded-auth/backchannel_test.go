// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Steps 159 and 163: back-channel logout. A logout token from
// the provider ends the person's sessions; anything that fails a check
// ends nothing.

func newBCLRig(t *testing.T) (*fedRig, *fakeRevoker) {
	t.Helper()
	rev := &fakeRevoker{}
	r := newFedRigWithConfig(t, nil, func(c *issuerConfig) { c.Revoker = rev }, "fake")
	return r, rev
}

func (r *fedRig) logoutClaims(sub, jti string) map[string]any {
	f := r.idps["fake"]
	return map[string]any{
		"iss": f.URL, "aud": f.ClientID, "iat": r.clock.Now().Unix(), "jti": jti, "sub": sub,
		"events": map[string]any{"http://schemas.openid.net/event/backchannel-logout": map[string]any{}},
	}
}

func (r *fedRig) postLogout(t *testing.T, token string) page {
	t.Helper()
	r.clock.Add(200 * time.Millisecond)
	return postFormWith(t, &http.Client{}, r.ts.URL+"/federation/fake/backchannel-logout", "", url.Values{"logout_token": {token}})
}

func TestBackChannelLogout(t *testing.T) {
	r, rev := newBCLRig(t)
	f := r.idps["fake"]
	tok := f.Mint(t, "RS256", fakeidp.Switches{}, r.logoutClaims("00u1", "jti-1"))
	pg := r.postLogout(t, tok)
	if pg.status != http.StatusOK || pg.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("logout = %d %s", pg.status, pg.body)
	}
	if len(rev.calls) != 1 || rev.calls[0] != (revokeCall{"fake:00u1", "fed:fake"}) {
		t.Fatalf("revoke calls %v", rev.calls)
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventLogout || e.Subject != "00u1" {
		t.Fatalf("event %+v", e)
	}
	// The same jti again: a replay, nothing more ended.
	if pg := r.postLogout(t, tok); pg.status != http.StatusBadRequest || len(rev.calls) != 1 {
		t.Fatalf("a replayed jti = %d, %d calls", pg.status, len(rev.calls))
	}
}

func TestBackChannelLogoutRefusals(t *testing.T) {
	r, rev := newBCLRig(t)
	f := r.idps["fake"]
	mint := func(mod func(map[string]any), sw fakeidp.Switches) string {
		c := r.logoutClaims("00u1", "j-"+time.Now().Format("150405.000000000"))
		mod(c)
		alg := sw.Alg
		if alg == "" {
			alg = "RS256"
		}
		return f.Mint(t, alg, sw, c)
	}
	cases := map[string]string{
		"a nonce":        mint(func(c map[string]any) { c["nonce"] = "n" }, fakeidp.Switches{}),
		"an empty nonce": mint(func(c map[string]any) { c["nonce"] = "" }, fakeidp.Switches{}),
		"no events":      mint(func(c map[string]any) { delete(c, "events") }, fakeidp.Switches{}),
		"another event":  mint(func(c map[string]any) { c["events"] = map[string]any{"urn:other": map[string]any{}} }, fakeidp.Switches{}),
		"an event string": mint(func(c map[string]any) {
			c["events"] = map[string]any{"http://schemas.openid.net/event/backchannel-logout": "x"}
		}, fakeidp.Switches{}),
		"no sub or sid":   mint(func(c map[string]any) { delete(c, "sub") }, fakeidp.Switches{}),
		"a sid only":      mint(func(c map[string]any) { delete(c, "sub"); c["sid"] = "s-1" }, fakeidp.Switches{}),
		"no jti":          mint(func(c map[string]any) { delete(c, "jti") }, fakeidp.Switches{}),
		"another iss":     mint(func(c map[string]any) { c["iss"] = "https://evil.example" }, fakeidp.Switches{}),
		"another aud":     mint(func(c map[string]any) { c["aud"] = "someone-else" }, fakeidp.Switches{}),
		"iat an hour ago": mint(func(c map[string]any) { c["iat"] = r.clock.Now().Add(-time.Hour).Unix() }, fakeidp.Switches{}),
		"iat in an hour":  mint(func(c map[string]any) { c["iat"] = r.clock.Now().Add(time.Hour).Unix() }, fakeidp.Switches{}),
		"no iat":          mint(func(c map[string]any) { delete(c, "iat") }, fakeidp.Switches{}),
		"alg none":        mint(func(map[string]any) {}, fakeidp.Switches{Alg: "none"}),
		"an unknown kid":  mint(func(map[string]any) {}, fakeidp.Switches{UnknownKid: true}),
		"not a token":     "not.a.token",
		"empty":           "",
		"an ID token":     f.Mint(t, "RS256", fakeidp.Switches{}, map[string]any{"iss": f.URL, "aud": f.ClientID, "iat": r.clock.Now().Unix(), "exp": r.clock.Now().Add(time.Minute).Unix(), "sub": "00u1", "nonce": "n"}),
		"a different alg": mint(func(map[string]any) {}, fakeidp.Switches{Alg: "HS256"}),
	}
	for name, tok := range cases {
		if pg := r.postLogout(t, tok); pg.status != http.StatusBadRequest {
			t.Errorf("%s = %d", name, pg.status)
		}
	}
	if len(rev.calls) != 0 {
		t.Fatalf("a refused token ended sessions: %v", rev.calls)
	}
	big := strings.Repeat("a", 17<<10)
	if pg := r.postLogout(t, big); pg.status != http.StatusRequestEntityTooLarge && pg.status != http.StatusBadRequest {
		t.Fatalf("a body over 16 KiB = %d", pg.status)
	}
}

func TestBackChannelLogoutRate(t *testing.T) {
	r, _ := newBCLRig(t)
	limited := false
	for i := 0; i < 15; i++ {
		pg := postFormWith(t, &http.Client{}, r.ts.URL+"/federation/fake/backchannel-logout", "", url.Values{"logout_token": {"x"}})
		if pg.status == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("15 logouts in the same second: never 429")
	}
}

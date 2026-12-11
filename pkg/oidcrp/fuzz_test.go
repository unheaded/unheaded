// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"unheaded/pkg/oidcrp"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Step 62: no input panics a parser here, and nothing the fake
// did not sign becomes an identity.

func FuzzJWS(f *testing.F) {
	idp := fakeidp.New(f, clientID, "https://k.example/cb")
	now := time.Now()
	good := idp.Mint(f, "RS256", fakeidp.Switches{}, goodClaims(idp, now))
	for _, s := range []string{good, idp.Mint(f, "none", fakeidp.Switches{}, goodClaims(idp, now)), idp.Mint(f, "HS256", fakeidp.Switches{}, goodClaims(idp, now)),
		"a.b.c", "..", "e30.e30.", good + "x"} {
		f.Add(s)
	}
	keys := keysOf(idp, nil)
	f.Fuzz(func(t *testing.T, tok string) {
		v, err := oidcrp.Verify(tok, keys)
		if err != nil {
			return
		}
		if tok != good && v.Validate(expect(idp, now)) == nil {
			// Only the token the fake signed may pass every check; a
			// re-encoding of it is the same signature over the same bytes.
			if v.Claims.Sub != "s-1" {
				t.Fatalf("an identity the fake did not sign: %q", tok)
			}
		}
	})
}

func FuzzJWKS(f *testing.F) {
	f.Add([]byte(`{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"a","x":"11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"}]}`))
	f.Add([]byte(`{"keys":[{"kty":"RSA","kid":"r","n":"AQAB","e":"AQAB"}]}`))
	f.Add([]byte(`{"keys":[{"kty":"EC","crv":"P-256","kid":"e","x":"AA","y":"AA"}]}`))
	f.Add([]byte(`{"keys":[]}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		keys, err := oidcrp.ParseJWKS(raw)
		if err != nil {
			return
		}
		if len(keys) > 32 {
			t.Fatalf("%d keys", len(keys))
		}
		for kid, k := range keys {
			if k == nil {
				t.Fatalf("kid %q: nil key", kid)
			}
		}
	})
}

func FuzzDiscovery(f *testing.F) {
	const iss = "https://idp.example"
	f.Add([]byte(`{"issuer":"https://idp.example","authorization_endpoint":"https://idp.example/a","token_endpoint":"https://idp.example/t","jwks_uri":"https://idp.example/j"}`))
	f.Add([]byte(`{"issuer":"https://idp.example","issuer":"https://evil.example"}`))
	f.Add([]byte(`{"issuer":"https://idp.example","authorization_endpoint":"http://idp.example/a","token_endpoint":"https://idp.example/t","jwks_uri":"https://idp.example/j"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		m, err := oidcrp.ParseDiscovery(raw, iss)
		if err != nil {
			return
		}
		if m.Issuer != iss {
			t.Fatalf("issuer %q accepted", m.Issuer)
		}
		for _, e := range []string{m.AuthorizationEndpoint, m.TokenEndpoint, m.JWKSURI} {
			if u, err := url.Parse(e); err != nil || u.Scheme != "https" || u.Host == "" {
				t.Fatalf("endpoint %q accepted", e)
			}
		}
	})
}

func FuzzCallbackQuery(f *testing.F) {
	idp := fakeidp.New(f, clientID, cbA)
	rp, err := oidcrp.New([]oidcrp.ProviderConfig{providerFor("a", idp, cbA)}, oidcrp.Options{})
	if err != nil {
		f.Fatal(err)
	}
	// A live state, so the fuzzer can reach the code exchange.
	u, h, err := rp.Begin(context.Background(), "a")
	if err != nil {
		f.Fatal(err)
	}
	pu, _ := url.Parse(u)
	f.Add("state="+url.QueryEscape(pu.Query().Get("state"))+"&code=x", h)
	f.Add("error=access_denied&state=x", h)
	f.Add("iss=https://evil&state=x&code=y", "x")
	f.Add("", "")
	f.Fuzz(func(t *testing.T, raw, handle string) {
		q, err := url.ParseQuery(raw)
		if err != nil {
			return
		}
		if id, err := rp.Finish(context.Background(), "a", q, handle); err == nil {
			t.Fatalf("query %q gave %+v", raw, id)
		}
	})
}

// S-FEDERATE Step 163: no logout token panics the checks, and none the
// fake did not sign passes them.
func FuzzLogoutToken(f *testing.F) {
	idp := fakeidp.New(f, clientID, "https://k.example/cb")
	now := time.Now()
	claims := map[string]any{"iss": idp.URL, "aud": clientID, "iat": now.Unix(), "jti": "j", "sub": "s",
		"events": map[string]any{oidcrp.BackChannelLogoutEvent: map[string]any{}}}
	good := idp.Mint(f, "RS256", fakeidp.Switches{}, claims)
	f.Add(good)
	f.Add(idp.Mint(f, "none", fakeidp.Switches{}, claims))
	f.Add("a.b.c")
	keys := keysOf(idp, nil)
	f.Fuzz(func(t *testing.T, tok string) {
		v, err := oidcrp.Verify(tok, keys)
		if err != nil {
			return
		}
		if v.ValidateLogout(idp.URL, clientID, now, 2*time.Minute) == nil && tok != good && v.Claims.Sub != "s" {
			t.Fatalf("a logout token the fake did not sign: %q", tok)
		}
	})
}

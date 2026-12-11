// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/oidcrp"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Step 54: tokens of the four allowed algorithms verify with
// the right key; every forgery and every wrong claim is refused; the
// algorithm is checked before any key is looked up.

const clientID = "kingdom-client"

func keysOf(f *fakeidp.IDP, calls *int) oidcrp.KeyFunc {
	return func(kid string) (crypto.PublicKey, error) {
		if calls != nil {
			*calls++
		}
		switch kid {
		case "rsa-1":
			return f.RSAPublic(), nil
		case "ec-1":
			return f.ECPublic(), nil
		case "ed-1":
			return f.EdPublic(), nil
		}
		return nil, oidcrp.ErrKey
	}
}

func goodClaims(f *fakeidp.IDP, now time.Time) map[string]any {
	return map[string]any{"iss": f.URL, "sub": "s-1", "aud": clientID, "exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(), "nonce": "n-1"}
}

func expect(f *fakeidp.IDP, now time.Time) oidcrp.Expect {
	return oidcrp.Expect{Issuer: f.URL, ClientID: clientID, Nonce: "n-1", Now: now}
}

func check(f *fakeidp.IDP, tok string, e oidcrp.Expect) error {
	v, err := oidcrp.Verify(tok, keysOf(f, nil))
	if err != nil {
		return err
	}
	return v.Validate(e)
}

func TestAllowedAlgorithmsVerify(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	now := time.Now()
	for _, alg := range []string{"RS256", "PS256", "ES256", "EdDSA"} {
		tok := f.Mint(t, alg, fakeidp.Switches{}, goodClaims(f, now))
		if err := check(f, tok, expect(f, now)); err != nil {
			t.Fatalf("%s: %v", alg, err)
		}
	}
}

func TestForgeriesRefusedBeforeKeyLookup(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	now := time.Now()
	for _, alg := range []string{"none", "HS256"} {
		calls := 0
		tok := f.Mint(t, alg, fakeidp.Switches{}, goodClaims(f, now))
		if _, err := oidcrp.Verify(tok, keysOf(f, &calls)); !errors.Is(err, oidcrp.ErrAlg) {
			t.Fatalf("%s: %v, want ErrAlg", alg, err)
		}
		if calls != 0 {
			t.Fatalf("%s: the key was looked up %d times before the algorithm was refused", alg, calls)
		}
	}
	// Other names a forger might try.
	for _, alg := range []string{"None", "NONE", "HS384", "HS512", "RS384", "ES384", "ES256K", "RSA-OAEP", ""} {
		h := `{"alg":"` + alg + `","kid":"rsa-1"}`
		tok := b64s(h) + "." + b64s(`{"iss":"x"}`) + ".AA"
		calls := 0
		if _, err := oidcrp.Verify(tok, keysOf(f, &calls)); !errors.Is(err, oidcrp.ErrAlg) || calls != 0 {
			t.Fatalf("alg %q: %v after %d lookups", alg, err, calls)
		}
	}
}

func TestKeyMustMatchTheAlgorithm(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	now := time.Now()
	tok := f.Mint(t, "ES256", fakeidp.Switches{KeyTypeMismatch: true}, goodClaims(f, now))
	if _, err := oidcrp.Verify(tok, keysOf(f, nil)); !errors.Is(err, oidcrp.ErrKey) {
		t.Fatalf("ES256 header with an RSA kid: %v", err)
	}
	// An RS256 token presented with the Ed25519 key's kid, and so on.
	for _, alg := range []string{"RS256", "PS256", "ES256", "EdDSA"} {
		tok := f.Mint(t, alg, fakeidp.Switches{}, goodClaims(f, now))
		wrong := map[string]crypto.PublicKey{"RS256": f.EdPublic(), "PS256": f.ECPublic(), "ES256": f.RSAPublic(), "EdDSA": f.RSAPublic()}[alg]
		if _, err := oidcrp.Verify(tok, func(string) (crypto.PublicKey, error) { return wrong, nil }); !errors.Is(err, oidcrp.ErrKey) {
			t.Fatalf("%s with a key of another type: %v", alg, err)
		}
	}
}

func TestShortRSAKeyRefused(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	small, err := rsa.GenerateKey(rand.Reader, 1024) // #nosec G403 -- the short key the test must see refused
	if err != nil {
		t.Fatal(err)
	}
	tok := f.Mint(t, "RS256", fakeidp.Switches{}, goodClaims(f, time.Now()))
	if _, err := oidcrp.Verify(tok, func(string) (crypto.PublicKey, error) { return &small.PublicKey, nil }); !errors.Is(err, oidcrp.ErrKey) {
		t.Fatalf("a 1024-bit key: %v", err)
	}
}

func TestBadSignatureAndShape(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	now := time.Now()
	for _, alg := range []string{"RS256", "PS256", "ES256", "EdDSA"} {
		tok := f.Mint(t, alg, fakeidp.Switches{}, goodClaims(f, now))
		parts := strings.Split(tok, ".")
		other := f.Mint(t, alg, fakeidp.Switches{}, map[string]any{"iss": f.URL, "sub": "someone-else", "aud": clientID})
		swapped := parts[0] + "." + strings.Split(other, ".")[1] + "." + parts[2]
		if _, err := oidcrp.Verify(swapped, keysOf(f, nil)); !errors.Is(err, oidcrp.ErrSignature) {
			t.Fatalf("%s with another payload: %v", alg, err)
		}
	}
	tok := f.Mint(t, "RS256", fakeidp.Switches{}, goodClaims(f, now))
	for name, bad := range map[string]string{
		"two parts":    strings.Join(strings.Split(tok, ".")[:2], "."),
		"four parts":   tok + ".x",
		"padded":       tok + "=",
		"empty":        "",
		"dup header":   b64s(`{"alg":"RS256","alg":"RS256","kid":"rsa-1"}`) + "." + strings.Split(tok, ".")[1] + "." + strings.Split(tok, ".")[2],
		"header array": b64s(`["RS256"]`) + ".e30.AA",
	} {
		if _, err := oidcrp.Verify(bad, keysOf(f, nil)); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestTokenSizeCap(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	c := goodClaims(f, time.Now())
	c["pad"] = strings.Repeat("p", 9<<10)
	calls := 0
	if _, err := oidcrp.Verify(f.Mint(t, "RS256", fakeidp.Switches{}, c), keysOf(f, &calls)); !errors.Is(err, oidcrp.ErrTooLarge) || calls != 0 {
		t.Fatalf("a 9 KiB token: %v (%d lookups)", err, calls)
	}
}

func TestClaimsRefused(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	now := time.Now()
	cases := map[string]func(map[string]any){
		"wrong iss":           func(c map[string]any) { c["iss"] = "https://other.example" },
		"look-alike iss":      func(c map[string]any) { c["iss"] = f.URL + ".evil" },
		"iss with a slash":    func(c map[string]any) { c["iss"] = f.URL + "/" },
		"iss in other case":   func(c map[string]any) { c["iss"] = strings.ToUpper(f.URL) },
		"iss prefix":          func(c map[string]any) { c["iss"] = f.URL[:len(f.URL)-1] },
		"no iss":              func(c map[string]any) { delete(c, "iss") },
		"wrong aud":           func(c map[string]any) { c["aud"] = "another-client" },
		"aud list without us": func(c map[string]any) { c["aud"] = []string{"a", "b"} },
		"several aud no azp":  func(c map[string]any) { c["aud"] = []string{clientID, "other"} },
		"several aud bad azp": func(c map[string]any) { c["aud"] = []string{clientID, "other"}; c["azp"] = "other" },
		"azp of another":      func(c map[string]any) { c["azp"] = "other" },
		"expired":             func(c map[string]any) { c["exp"] = now.Add(-3 * time.Minute).Unix() },
		"no exp":              func(c map[string]any) { delete(c, "exp") },
		"not yet valid":       func(c map[string]any) { c["nbf"] = now.Add(3 * time.Minute).Unix() },
		"iat in the future":   func(c map[string]any) { c["iat"] = now.Add(3 * time.Minute).Unix() },
		"no iat":              func(c map[string]any) { delete(c, "iat") },
		"no nonce":            func(c map[string]any) { delete(c, "nonce") },
		"wrong nonce":         func(c map[string]any) { c["nonce"] = "n-2" },
		"no sub":              func(c map[string]any) { delete(c, "sub") },
		"long sub":            func(c map[string]any) { c["sub"] = strings.Repeat("s", 256) },
	}
	for name, mod := range cases {
		c := goodClaims(f, now)
		mod(c)
		tok := f.Mint(t, "RS256", fakeidp.Switches{}, c)
		if err := check(f, tok, expect(f, now)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Within the two minutes of skew: accepted.
	c := goodClaims(f, now)
	c["exp"] = now.Add(-90 * time.Second).Unix()
	c["iat"] = now.Add(90 * time.Second).Unix()
	c["nbf"] = now.Add(90 * time.Second).Unix()
	if err := check(f, f.Mint(t, "RS256", fakeidp.Switches{}, c), expect(f, now)); err != nil {
		t.Fatalf("within the skew: %v", err)
	}
	// Several aud with azp us: accepted.
	c = goodClaims(f, now)
	c["aud"] = []string{"other", clientID}
	c["azp"] = clientID
	if err := check(f, f.Mint(t, "RS256", fakeidp.Switches{}, c), expect(f, now)); err != nil {
		t.Fatalf("several aud, azp us: %v", err)
	}
}

func TestAtHash(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	now := time.Now()
	for _, alg := range []string{"RS256", "EdDSA"} {
		access := "an-access-token"
		c := goodClaims(f, now)
		c["at_hash"] = oidcrp.AtHashFor(alg, access)
		e := expect(f, now)
		e.AccessToken = access
		if err := check(f, f.Mint(t, alg, fakeidp.Switches{}, c), e); err != nil {
			t.Fatalf("%s right at_hash: %v", alg, err)
		}
		e.AccessToken = "another-access-token"
		if err := check(f, f.Mint(t, alg, fakeidp.Switches{}, c), e); err == nil {
			t.Fatalf("%s wrong at_hash accepted", alg)
		}
	}
}

func TestNothingToCompareAgainstRefused(t *testing.T) {
	f := fakeidp.New(t, clientID, "https://k.example/cb")
	now := time.Now()
	tok := f.Mint(t, "RS256", fakeidp.Switches{}, goodClaims(f, now))
	for name, e := range map[string]oidcrp.Expect{
		"no issuer": {ClientID: clientID, Nonce: "n-1", Now: now},
		"no client": {Issuer: f.URL, Nonce: "n-1", Now: now},
		"no nonce":  {Issuer: f.URL, ClientID: clientID, Now: now},
	} {
		if err := check(f, tok, e); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func b64s(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

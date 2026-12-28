// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// Review F13: each check of jwt.go held by a test of its own, so that
// weakening it alone turns a test red (the reviewer found 14 that other
// layers masked).

func edKeys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, KeyFunc) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv, func(string) (crypto.PublicKey, error) { return pub, nil }
}

func enc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// signRaw signs the given encoded header and claims as they are.
func signRaw(priv ed25519.PrivateKey, h64, c64 string) string {
	return h64 + "." + c64 + "." + enc(ed25519.Sign(priv, []byte(h64+"."+c64)))
}

func claimsJSON(t *testing.T, c map[string]any) string {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return enc(b)
}

func noPanic(t *testing.T, name string, f func() error) error {
	t.Helper()
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("%s: panic %v", name, r)
			}
		}()
		err = f()
	}()
	return err
}

func TestJWSShapeChecksEachHold(t *testing.T) {
	_, priv, keys := edKeys(t)
	c64 := claimsJSON(t, map[string]any{"sub": "s"})
	h64 := enc([]byte(`{"alg":"EdDSA","kid":"k"}`))
	if _, err := Verify(signRaw(priv, h64, c64), keys); err != nil {
		t.Fatalf("the honest token: %v", err)
	}
	cases := map[string]string{
		"an empty signature":    h64 + "." + c64 + ".",
		"a header member twice": signRaw(priv, enc([]byte(`{"alg":"EdDSA","alg":"EdDSA","kid":"k"}`)), c64),
		"a claim twice":         signRaw(priv, h64, enc([]byte(`{"sub":"s","sub":"admin"}`))),
		"a header in capitals":  signRaw(priv, enc([]byte(`{"alg":"EdDSA","kid":"k","KID":"other"}`)), c64),
		"a claim in capitals":   signRaw(priv, h64, enc([]byte(`{"sub":"s","SUB":"admin"}`))),
		"in capitals alone":     signRaw(priv, h64, enc([]byte(`{"Email":"a"}`))),
		"a letter Go folds":     signRaw(priv, h64, enc([]byte(`{"sub":"s","\u017fub":"admin"}`))),
		"text after the header": signRaw(priv, enc([]byte(`{"alg":"EdDSA","kid":"k"} {}`)), c64),
	}
	for name, tok := range cases {
		if _, err := Verify(tok, keys); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v, want ErrMalformed", name, err)
		}
	}
	// Claims this package does not read may be spelled as the provider likes.
	if _, err := Verify(signRaw(priv, h64, enc([]byte(`{"sub":"s","Dept":"a","dept":"b"}`))), keys); err != nil {
		t.Errorf("a provider's own claims: %v", err)
	}
	// Non-canonical base64: the same bytes with the unused low bits of the
	// last character set. Signed as written, so only Strict() refuses it.
	hb := []byte(`{"alg":"EdDSA","kid":"kk"}`) // 26 bytes: 26 mod 3 = 2, the last character has 2 unused bits
	canon := enc(hb)
	alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := canon[len(canon)-1]
	var loose string
	for i := 0; i < len(alphabet); i++ {
		alt := canon[:len(canon)-1] + string(alphabet[i])
		if alphabet[i] != last {
			if d, err := base64.RawURLEncoding.DecodeString(alt); err == nil && string(d) == string(hb) {
				loose = alt
				break
			}
		}
	}
	if loose == "" {
		t.Fatal("no non-canonical spelling found")
	}
	if _, err := Verify(signRaw(priv, loose, c64), keys); !errors.Is(err, ErrMalformed) {
		t.Errorf("non-canonical base64: %v, want ErrMalformed", err)
	}
}

func TestKeyChecksEachHold(t *testing.T) {
	// ES256 on a P-384 key: refused as the wrong key, not merely a bad
	// signature.
	k384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	k256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tok, err := SignJWS(k256, map[string]string{"alg": "ES256", "kid": "k"}, map[string]string{"sub": "s"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(tok, func(string) (crypto.PublicKey, error) { return &k384.PublicKey, nil }); !errors.Is(err, ErrKey) {
		t.Errorf("ES256 with a P-384 key: %v, want ErrKey", err)
	}
	// ES256: a 65-byte signature r || 0x00 || s is the same numbers; only
	// the length check refuses it.
	h64 := enc([]byte(`{"alg":"ES256","kid":"k"}`))
	c64 := enc([]byte(`{"sub":"s"}`))
	sum := sha256.Sum256([]byte(h64 + "." + c64))
	r, s, _ := ecdsa.Sign(rand.Reader, k256, sum[:])
	sig := make([]byte, 65)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[33:])
	if _, err := Verify(h64+"."+c64+"."+enc(sig), func(string) (crypto.PublicKey, error) { return &k256.PublicKey, nil }); !errors.Is(err, ErrSignature) {
		t.Errorf("a 65-byte ES256 signature: %v, want ErrSignature", err)
	}
	// Ed25519: a 31-byte key is refused, never handed to ed25519.Verify
	// (which would panic).
	_, priv, _ := edKeys(t)
	tok2 := signRaw(priv, enc([]byte(`{"alg":"EdDSA","kid":"k"}`)), c64)
	err = noPanic(t, "a short Ed25519 key", func() error {
		_, e := Verify(tok2, func(string) (crypto.PublicKey, error) { return ed25519.PublicKey(make([]byte, 31)), nil })
		return e
	})
	if !errors.Is(err, ErrKey) {
		t.Errorf("a 31-byte Ed25519 key: %v, want ErrKey", err)
	}
}

func TestClaimChecksEachHold(t *testing.T) {
	now := time.Now()
	v := &Verified{Header: Header{Alg: AlgEdDSA}}
	exp := func(d time.Duration) *int64 { x := now.Add(d).Unix(); return &x }
	// Nothing to compare against: an empty expected issuer and nonce would
	// match a token that has neither.
	v.Claims = Claims{Sub: "s", Aud: Audience{"c"}, Exp: exp(time.Minute), Iat: exp(0)}
	if err := v.Validate(Expect{ClientID: "c", Now: now}); err == nil {
		t.Error("an empty Expect accepted a token without iss or nonce")
	}
	// The skew is two minutes, not three.
	v.Claims = Claims{Iss: "i", Sub: "s", Aud: Audience{"c"}, Exp: exp(-150 * time.Second), Iat: exp(-time.Hour), Nonce: "n"}
	if err := v.Validate(Expect{Issuer: "i", ClientID: "c", Nonce: "n", Now: now}); err == nil {
		t.Error("expired 2m30s ago: accepted")
	}
}

func TestLogoutChecksEachHold(t *testing.T) {
	now := time.Now()
	iat := now.Unix()
	ev := map[string]json.RawMessage{BackChannelLogoutEvent: json.RawMessage(`{}`)}
	good := Claims{Iss: "i", Aud: Audience{"c"}, Iat: &iat, Jti: "j", Sub: "s", Events: ev}
	v := &Verified{Claims: good}
	if err := v.ValidateLogout("i", "c", now, 2*time.Minute); err != nil {
		t.Fatalf("the honest logout token: %v", err)
	}
	old := now.Add(-5 * time.Minute).Unix()
	for name, mod := range map[string]func(*Claims){
		"several aud, no azp": func(c *Claims) { c.Aud = Audience{"c", "other"} },
		"expired":             func(c *Claims) { c.Exp = &old },
		"neither sub nor sid": func(c *Claims) { c.Sub = "" },
	} {
		c := good
		mod(&c)
		v := &Verified{Claims: c}
		if err := v.ValidateLogout("i", "c", now, 2*time.Minute); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A sid alone is a valid logout token here (the issuer refuses it
	// later, for its own reason).
	c := good
	c.Sub, c.Sid = "", "sid-1"
	if err := (&Verified{Claims: c}).ValidateLogout("i", "c", now, 2*time.Minute); err != nil {
		t.Errorf("sid alone: %v", err)
	}
}

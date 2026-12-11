// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"

	wt "unheaded/pkg/webauthn/webauthntest"
)

// The S-KEY-GATE review of 2026-12-11 found these checks with no test that
// needed them (F2, F3).

// F2: an ES256 credential (both YubiKeys) refuses a well-formed signature that
// does not verify: one by another P-256 key, and one over other data. Every
// bad-signature case before this one used EdDSA.
func TestES256BadSignatureRefused(t *testing.T) {
	a, cred := enrolled(t, wt.ES256, false)
	cd, ad, sig := a.Assert(testChallenge())
	other := wt.New(wt.ES256, testRPID, testOrigin)
	if _, _, err := VerifyAssertion(testRP, cred, testChallenge(), cd, ad, other.Sign(ad, cd)); !errors.Is(err, ErrSignature) {
		t.Fatalf("ES256 signature by another key: %v, want ErrSignature", err)
	}
	cd2, ad2, _ := a.Assert(testChallenge())
	if _, _, err := VerifyAssertion(testRP, cred, testChallenge(), cd2, ad2, a.Sign(ad, cd)); err == nil {
		t.Fatal("ES256 signature over other data accepted")
	}
	if _, _, err := VerifyAssertion(testRP, cred, testChallenge(), cd, ad, sig); err != nil {
		t.Fatalf("the key's own signature: %v", err)
	}
}

// F3: the attested-data flag with fewer than 18 bytes after the counter is
// refused, never a slice panic.
func TestAuthDataATTooShortRefused(t *testing.T) {
	h := sha256.Sum256([]byte(testRPID))
	ad := append(append(h[:], byte(FlagUP|FlagAT), 0, 0, 0, 1), make([]byte, 10)...)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic: %v", r)
		}
	}()
	if _, err := parseAuthData(testRP, ad); !errors.Is(err, ErrAuthData) {
		t.Fatalf("%v, want ErrAuthData", err)
	}
}

// F3: an attested credential id of zero bytes is refused.
func TestAuthDataEmptyCredentialIDRefused(t *testing.T) {
	h := sha256.Sum256([]byte(testRPID))
	ad := append(append(h[:], byte(FlagUP|FlagAT), 0, 0, 0, 1), make([]byte, 16)...) // AAGUID
	ad = append(ad, 0, 0)                                                            // id length 0
	ad = append(ad, wt.Map()...)
	if _, err := parseAuthData(testRP, ad); !errors.Is(err, ErrAuthData) {
		t.Fatalf("%v, want ErrAuthData", err)
	}
}

// F3: client data missing a field is refused, never a nil dereference.
func TestClientDataMissingFieldRefused(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic: %v", r)
		}
	}()
	ch := base64.RawURLEncoding.EncodeToString(testChallenge())
	for _, cd := range []string{
		`{"type":"webauthn.get","origin":"https://demo.unheaded.org"}`,
		`{"challenge":"` + ch + `","origin":"https://demo.unheaded.org"}`,
		`{"type":"webauthn.get","challenge":"` + ch + `"}`,
	} {
		if err := checkClientData(testRP, "webauthn.get", testChallenge(), []byte(cd)); !errors.Is(err, ErrClientData) {
			t.Fatalf("%s: %v, want ErrClientData", cd, err)
		}
	}
}

// F3: an empty expected challenge matches nothing, an empty one sent included;
// a challenge whose last base64 character carries non-zero padding bits is not
// the same challenge.
func TestClientDataChallengeEdges(t *testing.T) {
	empty := `{"type":"webauthn.get","challenge":"","origin":"https://demo.unheaded.org"}`
	if err := checkClientData(testRP, "webauthn.get", nil, []byte(empty)); !errors.Is(err, ErrChallenge) {
		t.Fatalf("empty against empty: %v, want ErrChallenge", err)
	}
	// 32 bytes encode to 43 characters; the last carries two padding bits.
	ch := []byte(base64.RawURLEncoding.EncodeToString(testChallenge()))
	last := ch[len(ch)-1]
	idx := -1
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	for i := range alphabet {
		if alphabet[i] == last {
			idx = i
		}
	}
	if idx < 0 || idx&3 != 0 {
		t.Fatalf("test setup: last character %q", last)
	}
	ch[len(ch)-1] = alphabet[idx|1] // same 6-bit group's data bits, a padding bit set
	cd := `{"type":"webauthn.get","challenge":"` + string(ch) + `","origin":"https://demo.unheaded.org"}`
	if err := checkClientData(testRP, "webauthn.get", testChallenge(), []byte(cd)); !errors.Is(err, ErrChallenge) {
		t.Fatalf("non-zero padding bits: %v, want ErrChallenge", err)
	}
}

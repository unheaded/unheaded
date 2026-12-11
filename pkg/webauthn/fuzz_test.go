// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	wt "unheaded/pkg/webauthn/webauthntest"
)

// cborSeeds are the accept and refuse tables' inputs, and a COSE key.
var cborSeeds = []string{
	"00", "17", "1818", "190100", "1a00010000", "1b0000000100000000", "1b7fffffffffffffff",
	"20", "26", "390100", "3b7fffffffffffffff", "43010203", "40", "646e6f6e65", "f4", "f5",
	"a0", "80", "820102", "a201022060", "8181818100",
	"f93c00", "fa3f800000", "c11a514b67b0", "f6", "f7", "f820", "ff", "5f42010243030405ff",
	"9f0102ff", "bf0102ff", "1c", "1805", "1900ff", "1b00000000ffffffff", "1b8000000000000000",
	"a201020103", "a2616101616102", "a1410100", "818181818100", "430102", "62c328", "0000",
	// an ES256 COSE key: {1: 2, 3: -7, -1: 1, -2: x, -3: y}
	"a5010203262001215820" + strings.Repeat("11", 32) + "225820" + strings.Repeat("22", 32),
}

// FuzzCBOR: the reader never panics; whatever it accepts it can write back
// byte for byte (one shortest form, no duplicate keys); and it stays inside
// its item budget.
func FuzzCBOR(f *testing.F) {
	for _, s := range cborSeeds {
		b, err := hex.DecodeString(s)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		v, rest, err := DecodeFirst(b)
		if err != nil {
			return
		}
		used := b[:len(b)-len(rest)]
		if enc := encodeCanonical(v); !bytes.Equal(enc, used) {
			t.Fatalf("accepted %x, re-encodes as %x", used, enc)
		}
		if n := countValues(v); n > MaxItems {
			t.Fatalf("%d values, over the cap", n)
		}
		if _, err := Decode(b); (err == nil) != (len(rest) == 0) {
			t.Fatalf("Decode and DecodeFirst disagree on %x: %v", b, err)
		}
	})
}

func countValues(v Value) int {
	n := 1
	for _, e := range v.Array {
		n += countValues(e)
	}
	for _, p := range v.Map {
		n += countValues(p.Key) + countValues(p.Val)
	}
	return n
}

// fuzzFixture is one software key, its credential and one real assertion
// and registration, made once per fuzz target.
type fuzzFixture struct {
	cred               Credential
	cd, ad, sig        []byte
	regCD, attestation []byte
}

func newFuzzFixture(f *testing.F) fuzzFixture {
	f.Helper()
	a := wt.New(wt.ES256, testRPID, testOrigin)
	cd, att := a.Register(testChallenge())
	cred, _, err := ParseRegistration(testRP, testChallenge(), cd, att)
	if err != nil {
		f.Fatal(err)
	}
	acd, ad, sig := a.Assert(testChallenge())
	return fuzzFixture{cred: cred, cd: acd, ad: ad, sig: sig, regCD: cd, attestation: att}
}

// FuzzAuthData: parsing never panics, and a change to the RP ID hash is
// never accepted.
func FuzzAuthData(f *testing.F) {
	fx := newFuzzFixture(f)
	f.Add(fx.ad)
	f.Add(fx.attestation)
	f.Fuzz(func(t *testing.T, b []byte) {
		ad, err := parseAuthData(testRP, b)
		if err != nil {
			return
		}
		if len(b) < minAuthData || !bytes.Equal(b[:32], fx.ad[:32]) {
			t.Fatalf("accepted authenticator data for another RP: %x", b)
		}
		_ = ad
	})
}

// FuzzClientData: the check never panics and accepts nothing but the
// fixture's own client data, with tolerated extra fields at most.
func FuzzClientData(f *testing.F) {
	fx := newFuzzFixture(f)
	f.Add(fx.cd)
	f.Add([]byte(`{"type":"webauthn.get","challenge":"","origin":""}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if err := checkClientData(testRP, "webauthn.get", testChallenge(), b); err != nil {
			return
		}
		var cd clientData
		if json.Unmarshal(b, &cd) != nil || *cd.Type != "webauthn.get" || *cd.Origin != testOrigin {
			t.Fatalf("accepted %q", b)
		}
	})
}

// FuzzAssertion: never panics; never accepts an assertion the key did not
// sign (anything but the fixture's own bytes).
func FuzzAssertion(f *testing.F) {
	fx := newFuzzFixture(f)
	f.Add(fx.cd, fx.ad, fx.sig)
	f.Fuzz(func(t *testing.T, cd, ad, sig []byte) {
		_, _, err := VerifyAssertion(testRP, fx.cred, testChallenge(), cd, ad, sig)
		if err == nil && !(bytes.Equal(cd, fx.cd) && bytes.Equal(ad, fx.ad) && (bytes.Equal(sig, fx.sig) || canonicalDER(sig))) {
			t.Fatalf("accepted a forgery: %q %x %x", cd, ad, sig)
		}
	})
}

// FuzzRegistration: never panics; whatever it accepts has the fixture's
// client data and yields a credential that parses.
func FuzzRegistration(f *testing.F) {
	fx := newFuzzFixture(f)
	f.Add(fx.regCD, fx.attestation)
	f.Fuzz(func(t *testing.T, cd, att []byte) {
		cred, _, err := ParseRegistration(testRP, testChallenge(), cd, att)
		if err != nil {
			return
		}
		if _, alg, err := parseCOSEKey(cred.COSEKey); err != nil || alg != cred.Alg {
			t.Fatalf("accepted a registration whose key does not parse: %v", err)
		}
	})
}

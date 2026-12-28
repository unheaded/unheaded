// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"errors"
	"testing"

	wt "unheaded/pkg/webauthn/webauthntest"
)

func TestCOSEKeys(t *testing.T) {
	es := wt.New(wt.ES256, "demo.unheaded.org", "https://demo.unheaded.org")
	ed := wt.New(wt.EdDSA, "demo.unheaded.org", "https://demo.unheaded.org")
	if k, alg, err := parseCOSEKey(es.COSEKey()); err != nil || alg != AlgES256 {
		t.Fatalf("ES256: %v %d", err, alg)
	} else if _, ok := k.(*ecdsa.PublicKey); !ok {
		t.Fatalf("ES256 key is %T", k)
	}
	if k, alg, err := parseCOSEKey(ed.COSEKey()); err != nil || alg != AlgEdDSA {
		t.Fatalf("EdDSA: %v %d", err, alg)
	} else if _, ok := k.(ed25519.PublicKey); !ok {
		t.Fatalf("EdDSA key is %T", k)
	}

	x := bytes.Repeat([]byte{1}, 32)
	y := bytes.Repeat([]byte{2}, 32)
	onP256, err := Decode(es.COSEKey())
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range onP256.Map {
		if p.Key.Int == -1 {
			onP256.Map[i].Val.Int = 2
		}
	}
	for name, key := range map[string][]byte{
		"a P-256 point as P-384":  encodeCanonical(onP256),
		"RS256":                   wt.Map(wt.Int(1), wt.Int(3), wt.Int(3), wt.Int(-257), wt.Int(-1), wt.Bytes(x), wt.Int(-2), wt.Int(65537)),
		"P-384":                   wt.Map(wt.Int(1), wt.Int(2), wt.Int(3), wt.Int(-35), wt.Int(-1), wt.Int(2), wt.Int(-2), wt.Bytes(bytes.Repeat(x, 2)[:48]), wt.Int(-3), wt.Bytes(bytes.Repeat(y, 2)[:48])),
		"a point not on P-256":    wt.Map(wt.Int(1), wt.Int(2), wt.Int(3), wt.Int(-7), wt.Int(-1), wt.Int(1), wt.Int(-2), wt.Bytes(x), wt.Int(-3), wt.Bytes(y)),
		"ES256 without y":         wt.Map(wt.Int(1), wt.Int(2), wt.Int(3), wt.Int(-7), wt.Int(-1), wt.Int(1), wt.Int(-2), wt.Bytes(x)),
		"an extra label":          wt.Map(wt.Int(1), wt.Int(1), wt.Int(3), wt.Int(-8), wt.Int(-1), wt.Int(6), wt.Int(-2), wt.Bytes(x), wt.Int(9), wt.Int(0)),
		"alg and kty disagree":    wt.Map(wt.Int(1), wt.Int(1), wt.Int(3), wt.Int(-7), wt.Int(-1), wt.Int(6), wt.Int(-2), wt.Bytes(x)),
		"Ed448 curve":             wt.Map(wt.Int(1), wt.Int(1), wt.Int(3), wt.Int(-8), wt.Int(-1), wt.Int(7), wt.Int(-2), wt.Bytes(x)),
		"Ed25519 key of 31 bytes": wt.Map(wt.Int(1), wt.Int(1), wt.Int(3), wt.Int(-8), wt.Int(-1), wt.Int(6), wt.Int(-2), wt.Bytes(x[:31])),
		"a text label":            wt.Map(wt.Text("kty"), wt.Int(1)),
		"not a map":               wt.Bytes(x),
		"kty as bytes":            wt.Map(wt.Int(1), wt.Bytes([]byte{1}), wt.Int(3), wt.Int(-8), wt.Int(-1), wt.Int(6), wt.Int(-2), wt.Bytes(x)),
	} {
		if _, _, err := parseCOSEKey(key); !errors.Is(err, ErrKey) {
			t.Errorf("%s: %v, want ErrKey", name, err)
		}
	}
}

// A stored credential is taken only when its key parses, in the algorithm the
// row says, under an id a key can have.
func TestCheckCredential(t *testing.T) {
	es := wt.New(wt.ES256, "demo.unheaded.org", "https://demo.unheaded.org")
	good := Credential{ID: es.CredID, COSEKey: es.COSEKey(), Alg: AlgES256}
	if err := CheckCredential(good); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		edit func(*Credential)
		want error
	}{
		"no id":             {func(c *Credential) { c.ID = nil }, ErrKey},
		"an id of 1024":     {func(c *Credential) { c.ID = make([]byte, MaxCredentialID+1) }, ErrKey},
		"no key":            {func(c *Credential) { c.COSEKey = nil }, ErrKey},
		"another algorithm": {func(c *Credential) { c.Alg = AlgEdDSA }, ErrAlgorithm},
	} {
		bad := good
		c.edit(&bad)
		if err := CheckCredential(bad); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

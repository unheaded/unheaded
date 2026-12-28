// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"bytes"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"math/big"
	"reflect"
	"strings"
	"testing"

	wt "unheaded/pkg/webauthn/webauthntest"
)

const testRPID, testOrigin = "demo.unheaded.org", "https://demo.unheaded.org"

var testRP = RelyingParty{ID: testRPID, Origins: []string{testOrigin}}

func testChallenge() []byte { return bytes.Repeat([]byte{0x5a}, 32) }

// enrolled registers a key and returns it with its credential.
func enrolled(t *testing.T, alg int, uv bool) (*wt.Authenticator, Credential) {
	t.Helper()
	a := wt.New(alg, testRPID, testOrigin)
	a.UV = uv
	cd, att := a.Register(testChallenge())
	cred, _, err := ParseRegistration(testRP, testChallenge(), cd, att)
	if err != nil {
		t.Fatalf("registration: %v", err)
	}
	return a, cred
}

func TestAssertionAccepts(t *testing.T) {
	for _, alg := range []int{wt.ES256, wt.EdDSA} {
		a, cred := enrolled(t, alg, false)
		cd, ad, sig := a.Assert(testChallenge())
		n, flags, err := VerifyAssertion(testRP, cred, testChallenge(), cd, ad, sig)
		if err != nil || n != 1 || flags&FlagUP == 0 {
			t.Fatalf("alg %d: %d %v %v", alg, n, flags, err)
		}
		cd, ad, sig = a.Assert(testChallenge())
		if n, _, err := VerifyAssertion(testRP, cred, testChallenge(), cd, ad, sig); err != nil || n != 2 {
			t.Fatalf("alg %d, second: %d %v", alg, n, err)
		}
	}
}

// reDER writes an ECDSA signature with its S replaced by N-S (high S when it
// was low, and the other way round): both verify.
func flipS(t *testing.T, sig []byte) []byte {
	t.Helper()
	var rs struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(sig, &rs); err != nil {
		t.Fatal(err)
	}
	n, _ := new(big.Int).SetString("ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632551", 16)
	rs.S = new(big.Int).Sub(n, rs.S)
	out, err := asn1.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAssertionRefuses(t *testing.T) {
	type parts struct {
		a                 *wt.Authenticator
		cred              Credential
		chal, cd, ad, sig []byte
	}
	resign := func(p *parts) { p.sig = p.a.Sign(p.ad, p.cd) }
	cases := []struct {
		name string
		alg  int
		uv   bool // enrol with user verification
		edit func(t *testing.T, p *parts)
		want error
	}{
		{"wrong type", wt.ES256, false, func(t *testing.T, p *parts) {
			p.cd = p.a.ClientData("webauthn.create", p.chal)
			resign(p)
		}, ErrType},
		{"wrong challenge", wt.ES256, false, func(t *testing.T, p *parts) { p.chal = bytes.Repeat([]byte{1}, 32) }, ErrChallenge},
		{"challenge with padding", wt.ES256, false, func(t *testing.T, p *parts) {
			p.cd = bytes.Replace(p.cd, []byte(base64.RawURLEncoding.EncodeToString(p.chal)), []byte(base64.URLEncoding.EncodeToString(p.chal)), 1)
			resign(p)
		}, ErrChallenge},
		{"origin with a trailing slash", wt.ES256, false, func(t *testing.T, p *parts) {
			p.a.Origin = testOrigin + "/"
			p.cd = p.a.ClientData("webauthn.get", p.chal)
			resign(p)
		}, ErrOrigin},
		{"origin with another scheme", wt.ES256, false, func(t *testing.T, p *parts) {
			p.a.Origin = "http://demo.unheaded.org"
			p.cd = p.a.ClientData("webauthn.get", p.chal)
			resign(p)
		}, ErrOrigin},
		{"origin of a sibling host", wt.ES256, false, func(t *testing.T, p *parts) {
			p.a.Origin = "https://evil.unheaded.org"
			p.cd = p.a.ClientData("webauthn.get", p.chal)
			resign(p)
		}, ErrOrigin},
		{"crossOrigin true", wt.ES256, false, func(t *testing.T, p *parts) {
			yes := true
			p.a.CrossOrigin = &yes
			p.cd = p.a.ClientData("webauthn.get", p.chal)
			resign(p)
		}, ErrCrossOrigin},
		{"oversized client data", wt.ES256, false, func(t *testing.T, p *parts) {
			p.a.ExtraClient = map[string]any{"pad": strings.Repeat("x", MaxClientData)}
			p.cd = p.a.ClientData("webauthn.get", p.chal)
			resign(p)
		}, ErrClientData},
		{"client data with a duplicate key", wt.ES256, false, func(t *testing.T, p *parts) {
			p.cd = append(p.cd[:len(p.cd)-1], []byte(`,"origin":"https://evil.example"}`)...)
			resign(p)
		}, ErrClientData},
		{"client data with a field in capitals", wt.ES256, false, func(t *testing.T, p *parts) {
			p.cd = append([]byte(`{"ORIGIN":"https://evil.example",`), p.cd[1:]...)
			resign(p)
		}, ErrClientData},
		{"short authData", wt.ES256, false, func(t *testing.T, p *parts) {
			p.ad = p.ad[:36]
			resign(p)
		}, ErrAuthData},
		{"wrong rpIdHash", wt.ES256, false, func(t *testing.T, p *parts) {
			h := sha256.Sum256([]byte("evil.example"))
			p.ad = append(h[:], p.ad[32:]...)
			resign(p)
		}, ErrRPID},
		{"user presence off", wt.ES256, false, func(t *testing.T, p *parts) {
			p.a.UP = false
			p.ad = p.a.AuthData(false)
			resign(p)
		}, ErrNoUP},
		{"UV required and off", wt.EdDSA, true, func(t *testing.T, p *parts) {
			p.a.UV = false
			p.ad = p.a.AuthData(false)
			resign(p)
		}, ErrNoUV},
		{"bad signature", wt.EdDSA, false, func(t *testing.T, p *parts) { p.sig[3] ^= 1 }, ErrSignature},
		{"signature by another key", wt.EdDSA, false, func(t *testing.T, p *parts) {
			other := wt.New(wt.EdDSA, testRPID, testOrigin)
			p.sig = other.Sign(p.ad, p.cd)
		}, ErrSignature},
		{"ES256 signature for an EdDSA credential", wt.EdDSA, false, func(t *testing.T, p *parts) {
			es := wt.New(wt.ES256, testRPID, testOrigin)
			p.sig = es.Sign(p.ad, p.cd)
		}, ErrSignature},
		{"credential's alg not its key's", wt.EdDSA, false, func(t *testing.T, p *parts) { p.cred.Alg = AlgES256 }, ErrAlgorithm},
		{"a non-DER signature", wt.ES256, false, func(t *testing.T, p *parts) {
			p.sig = append(p.sig, 0) // a trailing byte after the SEQUENCE
		}, ErrSignature},
		{"a BER long-form length", wt.ES256, false, func(t *testing.T, p *parts) {
			p.sig = append([]byte{0x30, 0x81, p.sig[1]}, p.sig[2:]...)
		}, ErrSignature},
		{"trailing bytes after the extensions", wt.ES256, false, func(t *testing.T, p *parts) {
			p.a.Extensions = wt.Map(wt.Text("credProtect"), wt.Int(1))
			p.a.Trailing = []byte{0}
			p.ad = p.a.AuthData(false)
			resign(p)
		}, ErrAuthData},
		{"extensions flagged but not a map", wt.ES256, false, func(t *testing.T, p *parts) {
			p.a.Extensions = wt.Int(1)
			p.ad = p.a.AuthData(false)
			resign(p)
		}, ErrAuthData},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, cred := enrolled(t, c.alg, c.uv)
			p := &parts{a: a, cred: cred, chal: testChallenge()}
			p.cd, p.ad, p.sig = a.Assert(p.chal)
			c.edit(t, p)
			if _, _, err := VerifyAssertion(testRP, p.cred, p.chal, p.cd, p.ad, p.sig); !errors.Is(err, c.want) {
				t.Fatalf("VerifyAssertion = %v, want %v", err, c.want)
			}
		})
	}
}

// A high S is accepted (security keys do not normalise it; the challenge is
// fresh): the decision of S-KEY-GATE Step 38.
func TestAssertionAcceptsHighS(t *testing.T) {
	a, cred := enrolled(t, wt.ES256, false)
	cd, ad, sig := a.Assert(testChallenge())
	if _, _, err := VerifyAssertion(testRP, cred, testChallenge(), cd, ad, flipS(t, sig)); err != nil {
		t.Fatalf("the other S: %v", err)
	}
}

// Extensions a browser's key adds are read and tolerated.
func TestAssertionWithExtensions(t *testing.T) {
	a, cred := enrolled(t, wt.EdDSA, false)
	a.Extensions = wt.Map(wt.Text("credProtect"), wt.Int(2))
	cd, ad, sig := a.Assert(testChallenge())
	if _, flags, err := VerifyAssertion(testRP, cred, testChallenge(), cd, ad, sig); err != nil || flags&FlagED == 0 {
		t.Fatalf("%v %v", flags, err)
	}
	// A browser's extra client data fields are tolerated too.
	a.ExtraClient = map[string]any{"other_keys_can_be_added_here": "do not compare clientDataJSON against a template"}
	cd, ad, sig = a.Assert(testChallenge())
	if _, _, err := VerifyAssertion(testRP, cred, testChallenge(), cd, ad, sig); err != nil {
		t.Fatal(err)
	}
}

func TestRegistrationRefuses(t *testing.T) {
	chal := testChallenge()
	type reg struct {
		a       *wt.Authenticator
		cd, att []byte
	}
	cases := []struct {
		name string
		edit func(r *reg)
		want error
	}{
		{"type webauthn.get", func(r *reg) { r.cd = r.a.ClientData("webauthn.get", chal) }, ErrType},
		{"wrong challenge", func(r *reg) { r.cd = r.a.ClientData("webauthn.create", bytes.Repeat([]byte{9}, 32)) }, ErrChallenge},
		{"wrong origin", func(r *reg) {
			r.a.Origin = "https://evil.example"
			r.cd = r.a.ClientData("webauthn.create", chal)
		}, ErrOrigin},
		{"fmt packed", func(r *reg) {
			r.att = wt.Map(wt.Text("fmt"), wt.Text("packed"), wt.Text("attStmt"), wt.Map(), wt.Text("authData"), wt.Bytes(r.a.AuthData(true)))
		}, ErrAttestation},
		{"a statement", func(r *reg) {
			r.att = wt.Map(wt.Text("fmt"), wt.Text("none"), wt.Text("attStmt"), wt.Map(wt.Text("sig"), wt.Bytes([]byte{1})), wt.Text("authData"), wt.Bytes(r.a.AuthData(true)))
		}, ErrAttestation},
		{"no attested credential data", func(r *reg) {
			r.att = wt.Map(wt.Text("fmt"), wt.Text("none"), wt.Text("attStmt"), wt.Map(), wt.Text("authData"), wt.Bytes(r.a.AuthData(false)))
		}, ErrAttestation},
		{"a credential id of 1024 bytes", func(r *reg) {
			r.a.CredID = bytes.Repeat([]byte{1}, 1024)
			_, r.att = r.a.Register(chal)
		}, ErrAuthData},
		{"an unsupported algorithm", func(r *reg) {
			ad := r.a.AuthData(true)
			key := r.a.COSEKey()
			bad := wt.Map(wt.Int(1), wt.Int(3), wt.Int(3), wt.Int(-257), wt.Int(-1), wt.Bytes([]byte{1}), wt.Int(-2), wt.Int(3))
			ad = append(ad[:len(ad)-len(key)], bad...)
			r.att = wt.Map(wt.Text("fmt"), wt.Text("none"), wt.Text("attStmt"), wt.Map(), wt.Text("authData"), wt.Bytes(ad))
		}, ErrKey},
		{"an attestation object over 4 KiB", func(r *reg) { r.att = append(r.att, make([]byte, MaxAttestationObject)...) }, ErrAttestation},
		{"a well-formed one over 4 KiB", func(r *reg) {
			ad := r.a.AuthData(true)
			ad[32] |= byte(FlagED)
			ad = append(ad, wt.Map(wt.Text("x"), wt.Bytes(make([]byte, MaxAttestationObject)))...)
			r.att = wt.Map(wt.Text("fmt"), wt.Text("none"), wt.Text("attStmt"), wt.Map(), wt.Text("authData"), wt.Bytes(ad))
		}, ErrAttestation},
		{"a fourth member", func(r *reg) {
			r.att = wt.Map(wt.Text("fmt"), wt.Text("none"), wt.Text("attStmt"), wt.Map(), wt.Text("authData"), wt.Bytes(r.a.AuthData(true)), wt.Text("x"), wt.Int(1))
		}, ErrAttestation},
		{"a statement that is no map", func(r *reg) {
			r.att = wt.Map(wt.Text("fmt"), wt.Text("none"), wt.Text("attStmt"), wt.Text("x"), wt.Text("authData"), wt.Bytes(r.a.AuthData(true)))
		}, ErrAttestation},
		{"a credential id longer than the data", func(r *reg) {
			ad := r.a.AuthData(true)[:60]
			ad[53], ad[54] = 0, 200
			r.att = wt.Map(wt.Text("fmt"), wt.Text("none"), wt.Text("attStmt"), wt.Map(), wt.Text("authData"), wt.Bytes(ad))
		}, ErrAuthData},
		{"client data nested too deep", func(r *reg) {
			deep := `,"x":` + strings.Repeat("[", 20) + strings.Repeat("]", 20) + `}`
			r.cd = append(r.cd[:len(r.cd)-1:len(r.cd)-1], deep...)
		}, ErrClientData},
		{"extensions that are no map", func(r *reg) {
			ad := r.a.AuthData(true)
			ad[32] |= byte(FlagED)
			ad = append(ad, wt.Int(1)...)
			r.att = wt.Map(wt.Text("fmt"), wt.Text("none"), wt.Text("attStmt"), wt.Map(), wt.Text("authData"), wt.Bytes(ad))
		}, ErrAuthData},
		{"user presence off", func(r *reg) {
			r.a.UP = false
			_, r.att = r.a.Register(chal)
		}, ErrNoUP},
		{"authData for another RP", func(r *reg) {
			r.a.RPID = "evil.example"
			_, r.att = r.a.Register(chal)
		}, ErrRPID},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := wt.New(wt.ES256, testRPID, testOrigin)
			r := &reg{a: a}
			r.cd, r.att = a.Register(chal)
			c.edit(r)
			if _, _, err := ParseRegistration(testRP, chal, r.cd, r.att); !errors.Is(err, c.want) {
				t.Fatalf("ParseRegistration = %v, want %v", err, c.want)
			}
		})
	}
}

// What a registration records: the credential that then verifies its own
// assertions, with UV required exactly when the key verified its user.
func TestRegistrationRecords(t *testing.T) {
	for _, uv := range []bool{false, true} {
		a, cred := enrolled(t, wt.EdDSA, uv)
		if cred.UVRequired != uv || !bytes.Equal(cred.ID, a.CredID) || cred.Alg != AlgEdDSA {
			t.Fatalf("uv=%v: %+v", uv, cred)
		}
	}
}

// Every field of the client data is refused in other letters; a browser's own
// field is not looked at.
func TestClientDataFieldsInOtherLetters(t *testing.T) {
	ct := reflect.TypeFor[clientData]()
	for i := range ct.NumField() {
		name := ct.Field(i).Tag.Get("json")
		if noDuplicateKeys([]byte(`{"`+strings.ToUpper(name)+`":1}`)) == nil {
			t.Errorf("%s in capitals is taken", name)
		}
		if err := noDuplicateKeys([]byte(`{"` + name + `":1,"Other":{"TYPE":1},"other":2}`)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

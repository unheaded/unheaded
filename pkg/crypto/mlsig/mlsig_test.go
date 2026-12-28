// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build go1.27

package mlsig_test

import (
	"bytes"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa44"
	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cloudflare/circl/sign/mldsa/mldsa87"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/cryptopolicy"
)

// S-CNSA-NOW Step 74 (ADR-159): one package signs and verifies state, on
// the standard library's ML-DSA. New keys are ML-DSA-87; ML-DSA-65 keeps
// verifying until the policy's date; ML-DSA-44 never.

const ctx = "unheaded/gungnir/seal/v2"

var (
	before = time.Date(2027, 6, 30, 12, 0, 0, 0, time.UTC) // the last day ML-DSA-65 is accepted
	after  = time.Date(2027, 7, 1, 0, 0, 1, 0, time.UTC)
)

func seed(b byte) []byte { return bytes.Repeat([]byte{b}, mlsig.SeedSize) }

func TestParamSets(t *testing.T) {
	for _, tc := range []struct {
		set      mlsig.ParamSet
		name     string
		pub, sig int
	}{{mlsig.MLDSA65, "ml-dsa-65", 1952, 3309}, {mlsig.MLDSA87, "ml-dsa-87", 2592, 4627}} {
		if tc.set.Name() != tc.name || tc.set.PublicKeySize() != tc.pub || tc.set.SignatureSize() != tc.sig {
			t.Errorf("%v: name %q, public key %d, signature %d", tc.set, tc.set.Name(), tc.set.PublicKeySize(), tc.set.SignatureSize())
		}
		if got, ok := mlsig.ByName(tc.name); !ok || got != tc.set {
			t.Errorf("ByName(%q) = %v %v", tc.name, got, ok)
		}
	}
	for _, name := range []string{"ml-dsa-44", "ML-DSA-87", "", "ed25519"} {
		if _, ok := mlsig.ByName(name); ok {
			t.Errorf("ByName(%q) found a parameter set", name)
		}
	}
	if mlsig.SeedSize != 32 {
		t.Fatalf("SeedSize = %d", mlsig.SeedSize)
	}
}

func TestSignAndVerify(t *testing.T) {
	p := cryptopolicy.Default()
	msg := []byte("the sealed payload")
	for _, set := range []mlsig.ParamSet{mlsig.MLDSA65, mlsig.MLDSA87} {
		priv, err := mlsig.NewPrivateKey(set, seed(7))
		if err != nil {
			t.Fatal(err)
		}
		if priv.Set() != set || priv.Public().Set() != set || len(priv.Public().Bytes()) != set.PublicKeySize() || !bytes.Equal(priv.Seed(), seed(7)) {
			t.Fatalf("%s key: set %v, public key %d bytes", set.Name(), priv.Set(), len(priv.Public().Bytes()))
		}
		sig, err := mlsig.Sign(priv, mlsig.PurposeOther, msg, ctx)
		if err != nil || len(sig) != set.SignatureSize() {
			t.Fatalf("%s: Sign: %d bytes, %v", set.Name(), len(sig), err)
		}
		if err := mlsig.Verify(priv.Public(), mlsig.PurposeOther, msg, ctx, sig, p, before); err != nil {
			t.Fatalf("%s: a good signature is refused: %v", set.Name(), err)
		}
		// Hedged, as FIPS 204 recommends: the same message signs differently.
		again, _ := mlsig.Sign(priv, mlsig.PurposeOther, msg, ctx)
		if bytes.Equal(sig, again) {
			t.Errorf("%s: two signatures of one message are identical: signing is not hedged", set.Name())
		}
		if err := mlsig.Verify(priv.Public(), mlsig.PurposeOther, msg, ctx, again, p, before); err != nil {
			t.Errorf("%s: the second signature: %v", set.Name(), err)
		}
		for name, bad := range map[string]func() error{
			"another context": func() error {
				return mlsig.Verify(priv.Public(), mlsig.PurposeOther, msg, "unheaded/gungnir/evidence/v1", sig, p, before)
			},
			"another message": func() error {
				return mlsig.Verify(priv.Public(), mlsig.PurposeOther, []byte("another payload"), ctx, sig, p, before)
			},
			"a flipped bit": func() error {
				s := bytes.Clone(sig)
				s[len(s)/2] ^= 1
				return mlsig.Verify(priv.Public(), mlsig.PurposeOther, msg, ctx, s, p, before)
			},
			"a truncated signature": func() error {
				return mlsig.Verify(priv.Public(), mlsig.PurposeOther, msg, ctx, sig[:len(sig)-1], p, before)
			},
			"an empty signature": func() error { return mlsig.Verify(priv.Public(), mlsig.PurposeOther, msg, ctx, nil, p, before) },
			"another key": func() error {
				other, _ := mlsig.NewPrivateKey(set, seed(8))
				return mlsig.Verify(other.Public(), mlsig.PurposeOther, msg, ctx, sig, p, before)
			},
			"a nil key": func() error { return mlsig.Verify(nil, mlsig.PurposeOther, msg, ctx, sig, p, before) },
		} {
			if bad() == nil {
				t.Errorf("%s: %s was accepted", set.Name(), name)
			}
		}
		// A public key read back from its bytes is the same key.
		pub, err := mlsig.ParsePublicKey(priv.Public().Bytes())
		if err != nil || pub.Set() != set || !bytes.Equal(pub.Bytes(), priv.Public().Bytes()) {
			t.Fatalf("%s: ParsePublicKey: %v", set.Name(), err)
		}
		if err := mlsig.Verify(pub, mlsig.PurposeOther, msg, ctx, sig, p, before); err != nil {
			t.Errorf("%s: a parsed public key refuses a good signature: %v", set.Name(), err)
		}
	}
	if _, err := mlsig.NewPrivateKey(mlsig.MLDSA87, seed(1)[:31]); err == nil {
		t.Error("a 31-byte seed made a key")
	}
	if k, err := mlsig.GenerateKey(mlsig.MLDSA87); err != nil || k.Set() != mlsig.MLDSA87 {
		t.Errorf("GenerateKey: %v", err)
	}
	if _, err := mlsig.Sign(nil, mlsig.PurposeOther, msg, ctx); err == nil {
		t.Error("Sign with no key")
	}
	if _, err := mlsig.Sign(mustKey(t, mlsig.MLDSA87), mlsig.PurposeOther, msg, strings.Repeat("c", 256)); err == nil {
		t.Error("a 256-byte context was accepted")
	}
}

func mustKey(t *testing.T, set mlsig.ParamSet) *mlsig.PrivateKey {
	t.Helper()
	k, err := mlsig.NewPrivateKey(set, seed(3))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// ML-DSA-65 leaves on a date: keys live on hosts and roll when their owner
// is ready, and the policy makes "later" finite.
func TestMLDSA65IsAcceptedUntilThePolicysDate(t *testing.T) {
	p := cryptopolicy.Default()
	msg := []byte("m")
	k65, k87 := mustKey(t, mlsig.MLDSA65), mustKey(t, mlsig.MLDSA87)
	s65, _ := mlsig.Sign(k65, mlsig.PurposeOther, msg, ctx)
	s87, _ := mlsig.Sign(k87, mlsig.PurposeOther, msg, ctx)
	if err := mlsig.Verify(k65.Public(), mlsig.PurposeOther, msg, ctx, s65, p, before); err != nil {
		t.Fatalf("ML-DSA-65 on its last day: %v", err)
	}
	err := mlsig.Verify(k65.Public(), mlsig.PurposeOther, msg, ctx, s65, p, after)
	if err == nil || !strings.Contains(err.Error(), "ML-DSA-65") || !strings.Contains(err.Error(), "2027-06-30") {
		t.Fatalf("ML-DSA-65 the day after: %v", err)
	}
	if err := mlsig.Verify(k87.Public(), mlsig.PurposeOther, msg, ctx, s87, p, after); err != nil {
		t.Fatalf("ML-DSA-87 after the date: %v", err)
	}
	// A nil policy is the shipped one, never "anything goes".
	if err := mlsig.Verify(k65.Public(), mlsig.PurposeOther, msg, ctx, s65, nil, after); err == nil {
		t.Fatal("with no policy ML-DSA-65 was accepted after the shipped date")
	}
	if err := mlsig.Verify(k87.Public(), mlsig.PurposeOther, msg, ctx, s87, nil, after); err != nil {
		t.Fatalf("with no policy ML-DSA-87: %v", err)
	}
}

// A signature must be the size of its key's parameter set, and ML-DSA-44
// has no way in.
func TestSizesAndML44(t *testing.T) {
	p := cryptopolicy.Default()
	msg := []byte("m")
	k65, k87 := mustKey(t, mlsig.MLDSA65), mustKey(t, mlsig.MLDSA87)
	s65, _ := mlsig.Sign(k65, mlsig.PurposeOther, msg, ctx)
	s87, _ := mlsig.Sign(k87, mlsig.PurposeOther, msg, ctx)
	if err := mlsig.Verify(k87.Public(), mlsig.PurposeOther, msg, ctx, s65, p, before); err == nil || !strings.Contains(err.Error(), "4627") {
		t.Fatalf("a 65-length signature under an 87 key: %v", err)
	}
	if err := mlsig.Verify(k65.Public(), mlsig.PurposeOther, msg, ctx, s87, p, before); err == nil {
		t.Fatal("an 87-length signature under a 65 key")
	}
	var s44 [32]byte
	pub44, priv44 := mldsa44.NewKeyFromSeed(&s44)
	sig44 := make([]byte, mldsa44.SignatureSize)
	if err := mldsa44.SignTo(priv44, msg, []byte(ctx), false, sig44); err != nil {
		t.Fatal(err)
	}
	raw44, _ := pub44.MarshalBinary()
	if _, err := mlsig.ParsePublicKey(raw44); err == nil {
		t.Fatal("an ML-DSA-44 public key was parsed")
	}
	for _, k := range []*mlsig.PublicKey{k65.Public(), k87.Public()} {
		if err := mlsig.Verify(k, mlsig.PurposeOther, msg, ctx, sig44, p, before); err == nil {
			t.Fatal("an ML-DSA-44 signature was accepted")
		}
	}
	for _, n := range []int{0, 1, 1311, 1953, 2591, 4627} {
		if _, err := mlsig.ParsePublicKey(make([]byte, n)); err == nil {
			t.Errorf("%d bytes parsed as a public key", n)
		}
	}
}

// The standard library and circl (which signed everything until now) agree,
// in the tree and not only in the sprint's proof: one seed, the same public
// key, each verifies the other's signature.
func TestAgreesWithCircl(t *testing.T) {
	p := cryptopolicy.Default()
	msg := []byte("signed by the old library, verified by the new, and back")
	var s [32]byte
	if _, err := rand.Read(s[:]); err != nil {
		t.Fatal(err)
	}
	// ML-DSA-65: what every key on a host is today.
	cpub, cpriv := mldsa65.NewKeyFromSeed(&s)
	craw, _ := cpub.MarshalBinary()
	k, err := mlsig.NewPrivateKey(mlsig.MLDSA65, s[:])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(craw, k.Public().Bytes()) {
		t.Fatal("ML-DSA-65: the two libraries derive different public keys from one seed")
	}
	csig := make([]byte, mldsa65.SignatureSize)
	if err := mldsa65.SignTo(cpriv, msg, []byte(ctx), false, csig); err != nil {
		t.Fatal(err)
	}
	if err := mlsig.Verify(k.Public(), mlsig.PurposeOther, msg, ctx, csig, p, before); err != nil {
		t.Fatalf("ML-DSA-65: a circl signature is refused: %v", err)
	}
	ours, _ := mlsig.Sign(k, mlsig.PurposeOther, msg, ctx)
	if !mldsa65.Verify(cpub, msg, []byte(ctx), ours) {
		t.Fatal("ML-DSA-65: circl refuses our signature")
	}
	// ML-DSA-87.
	cpub87, cpriv87 := mldsa87.NewKeyFromSeed(&s)
	craw87, _ := cpub87.MarshalBinary()
	k87, _ := mlsig.NewPrivateKey(mlsig.MLDSA87, s[:])
	if !bytes.Equal(craw87, k87.Public().Bytes()) {
		t.Fatal("ML-DSA-87: different public keys from one seed")
	}
	csig87 := make([]byte, mldsa87.SignatureSize)
	if err := mldsa87.SignTo(cpriv87, msg, []byte(ctx), true, csig87); err != nil {
		t.Fatal(err)
	}
	if err := mlsig.Verify(k87.Public(), mlsig.PurposeOther, msg, ctx, csig87, p, after); err != nil {
		t.Fatalf("ML-DSA-87: a circl signature is refused: %v", err)
	}
	ours87, _ := mlsig.Sign(k87, mlsig.PurposeOther, msg, ctx)
	if !mldsa87.Verify(cpub87, msg, []byte(ctx), ours87) {
		t.Fatal("ML-DSA-87: circl refuses our signature")
	}
}

// Key files. A raw 32-byte seed is what unheaded-keygen has written until
// now, always ML-DSA-65: it keeps meaning that. A new key is PKCS #8 PEM,
// which names its own parameter set.
func TestKeyFiles(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "old.key")
	if err := os.WriteFile(raw, seed(9), 0o400); err != nil {
		t.Fatal(err)
	}
	k, err := mlsig.LoadPrivateKeyFile(raw)
	if err != nil || k.Set() != mlsig.MLDSA65 {
		t.Fatalf("a raw seed file: %v", err)
	}
	want, _ := mlsig.NewPrivateKey(mlsig.MLDSA65, seed(9))
	if !bytes.Equal(k.Public().Bytes(), want.Public().Bytes()) {
		t.Fatal("a raw seed file loaded as another key")
	}
	for _, set := range []mlsig.ParamSet{mlsig.MLDSA87, mlsig.MLDSA65} {
		priv := mustKey(t, set)
		pemBytes, err := mlsig.MarshalPrivateKeyPEM(priv)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := pem.Decode(pemBytes); b == nil || b.Type != "PRIVATE KEY" {
			t.Fatalf("%s: not PKCS #8 PEM", set.Name())
		}
		path := filepath.Join(dir, set.Name()+".key")
		if err := os.WriteFile(path, pemBytes, 0o400); err != nil {
			t.Fatal(err)
		}
		got, err := mlsig.LoadPrivateKeyFile(path)
		if err != nil || got.Set() != set || !bytes.Equal(got.Public().Bytes(), priv.Public().Bytes()) {
			t.Fatalf("%s: a PKCS #8 key file: %v", set.Name(), err)
		}
		pubPath := filepath.Join(dir, set.Name()+".pub")
		if err := os.WriteFile(pubPath, priv.Public().Bytes(), 0o444); err != nil {
			t.Fatal(err)
		}
		pub, err := mlsig.LoadPublicKeyFile(pubPath)
		if err != nil || pub.Set() != set {
			t.Fatalf("%s: a public key file: %v", set.Name(), err)
		}
	}
	good, err := mlsig.MarshalPrivateKeyPEM(mustKey(t, mlsig.MLDSA87))
	if err != nil {
		t.Fatal(err)
	}
	k44, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	der44, err := x509.MarshalPKCS8PrivateKey(k44)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		"31 bytes":             seed(1)[:31],
		"33 bytes":             append(seed(1), 0),
		"empty":                {},
		"a PEM of another key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not a key")}),
		"a huge file":          bytes.Repeat([]byte{1}, 1<<20),
		"two keys":             append(bytes.Clone(good), good...),
		"text after the key":   append(bytes.Clone(good), "more"...),
		"another PEM type":     bytes.ReplaceAll(good, []byte("PRIVATE KEY"), []byte("OTHER KEY")),
		"spaces past the cap":  append(bytes.Clone(good), bytes.Repeat([]byte("\n"), mlsig.MaxKeyFile)...),
		"ML-DSA-44":            pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der44}),
	} {
		path := filepath.Join(dir, "bad")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := mlsig.LoadPrivateKeyFile(path); err == nil {
			t.Errorf("%s loaded as a private key", name)
		}
	}
	if _, err := mlsig.LoadPrivateKeyFile(filepath.Join(dir, "absent")); err == nil {
		t.Error("an absent key file loaded")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(raw, link); err != nil {
		t.Fatal(err)
	}
	if _, err := mlsig.LoadPrivateKeyFile(link); err == nil {
		t.Error("a key loaded through a link out of its directory")
	}
	if _, err := mlsig.LoadPublicKeyFile(raw); err == nil {
		t.Error("a 32-byte file loaded as a public key")
	}
}

func FuzzVerify(f *testing.F) {
	p := cryptopolicy.Default()
	k65, _ := mlsig.NewPrivateKey(mlsig.MLDSA65, seed(5))
	k87, _ := mlsig.NewPrivateKey(mlsig.MLDSA87, seed(5))
	msg := []byte("fuzzed")
	// Deterministic signatures, straight from the standard library: the
	// fuzzer's worker processes must all hold the same two, and mlsig.Sign
	// is hedged.
	det := func(params mldsa.Parameters) []byte {
		k, err := mldsa.NewPrivateKey(params, seed(5))
		if err != nil {
			f.Fatal(err)
		}
		sig, err := k.SignDeterministic(msg, &mldsa.Options{Context: ctx})
		if err != nil {
			f.Fatal(err)
		}
		return sig
	}
	s65, s87 := det(mldsa.MLDSA65()), det(mldsa.MLDSA87())
	for _, pair := range []struct {
		k *mlsig.PrivateKey
		s []byte
	}{{k65, s65}, {k87, s87}} {
		if err := mlsig.Verify(pair.k.Public(), mlsig.PurposeOther, msg, ctx, pair.s, p, before); err != nil {
			f.Fatalf("the fuzz target's own signature does not verify: %v", err)
		}
	}
	f.Add(s65, uint16(0), byte(1), true)
	f.Add(s87, uint16(4000), byte(0x80), false)
	f.Add([]byte{}, uint16(0), byte(0), false)
	f.Fuzz(func(t *testing.T, sig []byte, at uint16, flip byte, use65 bool) {
		key, good := k87, s87
		if use65 {
			key, good = k65, s65
		}
		// Anything that is not byte for byte a signature we made is refused.
		if !bytes.Equal(sig, good) {
			if mlsig.Verify(key.Public(), mlsig.PurposeOther, msg, ctx, sig, p, before) == nil {
				t.Fatalf("an arbitrary %d-byte signature was accepted", len(sig))
			}
		}
		// And so is a real one with any bit changed.
		if flip != 0 {
			m := bytes.Clone(good)
			m[int(at)%len(m)] ^= flip
			if mlsig.Verify(key.Public(), mlsig.PurposeOther, msg, ctx, m, p, before) == nil {
				t.Fatalf("a signature changed at byte %d was accepted", int(at)%len(m))
			}
		}
	})
}

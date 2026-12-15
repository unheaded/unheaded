// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gungnir

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/cryptopolicy"
)

// S-CNSA-NOW Step 79 (ADR-159): new keys are ML-DSA-87 and write their own
// seal shape (payload_sha384, sig); ML-DSA-65 keys keep writing the shape
// every deployed verifier reads; a seal is only ever judged as the algorithm
// its key is.

var (
	day65   = time.Date(2027, 6, 30, 12, 0, 0, 0, time.UTC) // the last day ML-DSA-65 is accepted
	after65 = time.Date(2027, 7, 1, 0, 0, 1, 0, time.UTC)
)

func signerOf(t *testing.T, set mlsig.ParamSet) *Signer {
	t.Helper()
	priv, err := mlsig.GenerateKey(set)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNewKeysAreMLDSA87(t *testing.T) {
	if set := GenerateDevKey().Set(); set != mlsig.MLDSA87 {
		t.Fatalf("GenerateDevKey made an %s key", set.Name())
	}
}

func TestSealShapePerParamSet(t *testing.T) {
	payload := []byte("a config delta")
	for _, tc := range []struct {
		set    mlsig.ParamSet
		fields []string
		sig    func(*GungnirSeal) []byte
		digest func(*GungnirSeal) []byte
		dlen   int
	}{
		{mlsig.MLDSA65, []string{"PayloadSha256", "Mldsa65Sig"},
			func(g *GungnirSeal) []byte { return g.Mldsa65Sig }, func(g *GungnirSeal) []byte { return g.PayloadSha256 }, 32},
		{mlsig.MLDSA87, []string{"PayloadSha384", "Sig"},
			func(g *GungnirSeal) []byte { return g.Sig }, func(g *GungnirSeal) []byte { return g.PayloadSha384 }, 48},
	} {
		s := signerOf(t, tc.set)
		seal, err := s.SignFor(payload, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if seal.Algorithm != tc.set.Name() || len(tc.sig(seal)) != tc.set.SignatureSize() || len(tc.digest(seal)) != tc.dlen {
			t.Errorf("%s: algorithm %q, signature %d bytes, digest %d", tc.set.Name(), seal.Algorithm, len(tc.sig(seal)), len(tc.digest(seal)))
		}
		raw, err := json.Marshal(seal)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		// Exactly the six fields: a verifier built before ML-DSA-87 sees a 65
		// seal as it always was.
		if len(m) != 6 {
			t.Errorf("%s: %d JSON fields in %v", tc.set.Name(), len(m), keysOf(m))
		}
		for _, f := range tc.fields {
			if _, ok := m[f]; !ok {
				t.Errorf("%s: no %s in %v", tc.set.Name(), f, keysOf(m))
			}
		}
		var back GungnirSeal
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if err := verifyAt(payload, &back, s.pub, nil, seal65Now(seal)); err != nil {
			t.Errorf("%s: round trip: %v", tc.set.Name(), err)
		}
	}
}

// seal65Now is a moment inside the seal's hour; the policy's date is tested
// on its own below, so these tests do not start failing the day it passes.
func seal65Now(*GungnirSeal) time.Time { return time.Now().Add(time.Minute) }

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A seal is refused when its algorithm is not its key's, however the rest of
// it is dressed: neither set can be presented as the other.
func TestSealAlgorithmMustBeTheKeys(t *testing.T) {
	payload := []byte("payload")
	now := time.Now()
	s65, s87 := signerOf(t, mlsig.MLDSA65), signerOf(t, mlsig.MLDSA87)
	seal65, _ := s65.Sign(payload)
	seal87, _ := s87.Sign(payload)
	if err := verifyAt(payload, seal65, s87.pub, nil, now); !errors.Is(err, ErrWrongAlgo) {
		t.Errorf("a 65 seal against an 87 key: %v", err)
	}
	if err := verifyAt(payload, seal87, s65.pub, nil, now); !errors.Is(err, ErrWrongAlgo) {
		t.Errorf("an 87 seal against a 65 key: %v", err)
	}
	relabelled := *seal87
	relabelled.Algorithm = mlsig.MLDSA65.Name()
	if err := verifyAt(payload, &relabelled, s87.pub, nil, now); !errors.Is(err, ErrWrongAlgo) {
		t.Errorf("an 87 seal relabelled 65: %v", err)
	}
	relabelled.PayloadSha256, relabelled.Mldsa65Sig = digest(mlsig.MLDSA65, payload), relabelled.Sig
	relabelled.PayloadSha384, relabelled.Sig = nil, nil
	if err := verifyAt(payload, &relabelled, s65.pub, nil, now); err == nil {
		t.Error("an 87 signature in a 65 envelope verified")
	}
}

// The fields of the other shape are outside the signature, so a seal that
// carries both is refused instead of being read two ways.
func TestSealWithBothShapesIsRefused(t *testing.T) {
	payload := []byte("payload")
	now := time.Now()
	for _, set := range []mlsig.ParamSet{mlsig.MLDSA65, mlsig.MLDSA87} {
		s := signerOf(t, set)
		edits := map[string]func(*GungnirSeal){
			"a second digest": func(g *GungnirSeal) {
				g.PayloadSha384, g.PayloadSha256 = digest(mlsig.MLDSA87, payload), digest(mlsig.MLDSA65, payload)
			},
			"a second signature": func(g *GungnirSeal) {
				both := append(bytes.Clone(g.Sig), g.Mldsa65Sig...)
				g.Sig, g.Mldsa65Sig = both, both
			},
		}
		for name, edit := range edits {
			seal, err := s.Sign(payload)
			if err != nil {
				t.Fatal(err)
			}
			edit(seal)
			if err := verifyAt(payload, seal, s.pub, nil, now); !errors.Is(err, ErrMixedSeal) {
				t.Errorf("%s with %s: %v", set.Name(), name, err)
			}
		}
		ev, err := s.SignEvidence(payload, "manifest")
		if err != nil {
			t.Fatal(err)
		}
		ev.PayloadSha384, ev.PayloadSha256 = digest(mlsig.MLDSA87, payload), digest(mlsig.MLDSA65, payload)
		if err := verifyEvidenceAt(payload, ev, s.pub, "manifest", nil, now); !errors.Is(err, ErrMixedSeal) {
			t.Errorf("%s evidence with both digests: %v", set.Name(), err)
		}
	}
}

func TestEvidencePerParamSet(t *testing.T) {
	payload := []byte("manifest bytes")
	now := time.Now()
	for set, want := range map[mlsig.ParamSet][]string{
		mlsig.MLDSA65: {"payload_sha256", "mldsa65_sig"},
		mlsig.MLDSA87: {"payload_sha384", "sig"},
	} {
		s := signerOf(t, set)
		ev, err := s.SignEvidence(payload, "manifest")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > MaxEvidenceSealBytes {
			t.Errorf("%s: an encoded seal is %d bytes, over MaxEvidenceSealBytes", set.Name(), len(raw))
		}
		for _, f := range want {
			if !bytes.Contains(raw, []byte(`"`+f+`":`)) {
				t.Errorf("%s: no %s in the evidence seal", set.Name(), f)
			}
		}
		back, err := ParseEvidenceSeal(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyEvidenceAt(payload, back, s.pub, "manifest", nil, now); err != nil {
			t.Errorf("%s: round trip: %v", set.Name(), err)
		}
		// Detached: the signature alone, its set told by the key.
		sig, err := s.SignEvidenceDetached(payload, "custody-entry")
		if err != nil || len(sig) != set.SignatureSize() {
			t.Fatalf("%s: detached: %d bytes, %v", set.Name(), len(sig), err)
		}
		if err := verifyEvidenceDetachedAt(payload, sig, s.pub, "custody-entry", nil, now); err != nil {
			t.Errorf("%s: detached: %v", set.Name(), err)
		}
		// A config seal never verifies as evidence, nor the reverse.
		cfg, _ := s.Sign(payload)
		asEvidence := *ev
		asEvidence.PayloadSha256, asEvidence.PayloadSha384 = cfg.PayloadSha256, cfg.PayloadSha384
		asEvidence.Mldsa65Sig, asEvidence.Sig = cfg.Mldsa65Sig, cfg.Sig
		if verifyEvidenceAt(payload, &asEvidence, s.pub, "manifest", nil, now) == nil {
			t.Errorf("%s: a config seal verified as evidence", set.Name())
		}
		asConfig := *cfg
		asConfig.Mldsa65Sig, asConfig.Sig = ev.Mldsa65Sig, ev.Sig
		if verifyAt(payload, &asConfig, s.pub, nil, now) == nil {
			t.Errorf("%s: evidence verified as a config seal", set.Name())
		}
	}
}

// After the policy's date nothing made with a 65 key verifies, evidence
// included: a seal's issue time is the signer's own claim (a detached one
// makes none), so once 65 is not trusted an old date on it proves nothing.
func TestMLDSA65EndsOnThePolicysDate(t *testing.T) {
	policy := cryptopolicy.Default()
	payload := golden(t, "payload.txt")
	pub, err := LoadPublicKeyFile(filepath.Join("testdata", "mldsa65-public.pub"))
	if err != nil {
		t.Fatal(err)
	}
	var seal GungnirSeal
	if err := json.Unmarshal(golden(t, "mldsa65-seal.json"), &seal); err != nil {
		t.Fatal(err)
	}
	ev, err := ParseEvidenceSeal(golden(t, "mldsa65-evidence-seal.json"))
	if err != nil {
		t.Fatal(err)
	}
	det := golden(t, "mldsa65-evidence-detached.sig")
	check := func(now time.Time) map[string]error {
		return map[string]error{
			"seal":     verifyAt(payload, &seal, pub, policy, now),
			"evidence": verifyEvidenceAt(payload, ev, pub, "golden", policy, now),
			"detached": verifyEvidenceDetachedAt(payload, det, pub, "golden", policy, now),
		}
	}
	for what, err := range check(day65) {
		if err != nil {
			t.Errorf("%s on the last day: %v", what, err)
		}
	}
	for what, err := range check(after65) {
		if !errors.Is(err, mlsig.ErrPolicy) || !strings.Contains(err.Error(), "2027-06-30") {
			t.Errorf("%s after the date: %v (want ErrPolicy naming the date)", what, err)
		}
		if errors.Is(err, ErrBadSignature) {
			t.Errorf("%s after the date reads as a bad signature", what)
		}
	}
	s87 := signerOf(t, mlsig.MLDSA87)
	ev87, err := s87.SignEvidence(payload, "golden")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyEvidenceAt(payload, ev87, s87.pub, "golden", policy, after65); err != nil {
		t.Errorf("ML-DSA-87 evidence after the date: %v", err)
	}
}

func TestVerifyWithoutAKey(t *testing.T) {
	s := signerOf(t, mlsig.MLDSA87)
	seal, _ := s.Sign([]byte("p"))
	if err := Verify([]byte("p"), seal, nil); err == nil {
		t.Error("a seal verified with no key")
	}
	ev, _ := s.SignEvidence([]byte("p"), "manifest")
	if err := VerifyEvidence([]byte("p"), ev, nil, "manifest"); err == nil {
		t.Error("evidence verified with no key")
	}
}

// A key file says which set it is: PKCS #8 PEM names it; a bare 32-byte seed
// is what unheaded-keygen wrote before ADR-159 and stays ML-DSA-65.
func TestLoadSeedFileTellsTheSet(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	k87, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	pem87, err := mlsig.MarshalPrivateKeyPEM(k87)
	if err != nil {
		t.Fatal(err)
	}
	got, err := LoadSeedFile(write("new.key", pem87, 0o400))
	if err != nil || got.Set() != mlsig.MLDSA87 || !bytes.Equal(got.Public().Bytes(), k87.Public().Bytes()) {
		t.Fatalf("a PEM key: %v", err)
	}
	if _, err := LoadSeedFile(write("open.key", pem87, 0o644)); !errors.Is(err, ErrKeyFilePerms) {
		t.Errorf("a PEM key others can read: %v", err)
	}
	old, err := LoadSeedFile(write("old.key", bytes.Repeat([]byte{0x42}, mlsig.SeedSize), 0o600))
	if err != nil || old.Set() != mlsig.MLDSA65 {
		t.Fatalf("a bare seed: %v", err)
	}
	if !bytes.Equal(old.Public().Bytes(), golden(t, "mldsa65-public.pub")) {
		t.Error("the golden seed no longer makes the golden key")
	}
	pub, err := PublicKeyFromSeed(filepath.Join(dir, "new.key"))
	if err != nil || pub.Set() != mlsig.MLDSA87 {
		t.Errorf("PublicKeyFromSeed on a PEM key: %v", err)
	}
	p := write("new.pub", k87.Public().Bytes(), 0o644)
	if pub, err := LoadPublicKeyFile(p); err != nil || pub.Set() != mlsig.MLDSA87 || KeyID(pub) != KeyID(k87.Public()) {
		t.Errorf("an 87 public key file: %v", err)
	}
	if _, err := LoadPublicKeyFile(write("44.pub", make([]byte, 1312), 0o644)); err == nil {
		t.Error("an ML-DSA-44 sized public key was accepted")
	}
}

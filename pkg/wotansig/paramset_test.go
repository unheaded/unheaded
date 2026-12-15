// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wotansig

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/crypto/mlsig/mlsigtest"
	"unheaded/pkg/cryptopolicy"
)

// S-CNSA-NOW Step 81 (ADR-159): new topic keys are ML-DSA-87, and a Wotan
// that trusts an old ML-DSA-65 key and a new one takes both while the key is
// rolled, until the policy's date.

var (
	day65   = time.Date(2027, 6, 30, 12, 0, 0, 0, time.UTC)
	after65 = time.Date(2027, 7, 1, 0, 0, 1, 0, time.UTC)
)

// goldenSigned was signed by develop dbd1e4565 with cloudflare/circl (key
// seed: the byte 0x42 thirty-two times), before this package moved to Go's
// crypto/mldsa. Do not regenerate it with newer code.
func goldenSigned(t *testing.T) Signed {
	t.Helper()
	b, err := os.ReadFile("testdata/mldsa65-signed.json")
	if err != nil {
		t.Fatal(err)
	}
	var sg Signed
	if err := json.Unmarshal(b, &sg); err != nil {
		t.Fatal(err)
	}
	return sg
}

func verifyGolden(sg Signed, payload string, policy *cryptopolicy.Policy, now time.Time) error {
	return verifySignatureAt("drift.detected.golden", "heimdall", []byte(payload), sg, policy, now)
}

func TestMessageSignedBeforeTheMoveVerifies(t *testing.T) {
	sg := goldenSigned(t)
	policy := cryptopolicy.Default()
	if sg.Algorithm != "ml-dsa-65" {
		t.Fatalf("golden algorithm %q", sg.Algorithm)
	}
	if err := CheckKey(sg, [][]byte{sg.PublicKey}); err != nil {
		t.Fatal(err)
	}
	if err := verifyGolden(sg, "golden payload", policy, day65); err != nil {
		t.Fatalf("a message circl signed is refused: %v", err)
	}
	if err := verifyGolden(sg, "another payload", policy, day65); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("another payload: %v", err)
	}
	// After the date it is refused, and the reason is not "bad signature".
	if err := verifyGolden(sg, "golden payload", policy, after65); !errors.Is(err, mlsig.ErrPolicy) || errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("after the policy's date: %v, want ErrPolicy", err)
	}
}

// A trusted-keys list holds old and new keys side by side.
func TestBothKindsTrustedWhileAKeyIsRolled(t *testing.T) {
	old, err := mlsig.GenerateKey(mlsig.MLDSA65)
	if err != nil {
		t.Fatal(err)
	}
	signers := map[string]*TopicSigner{"ml-dsa-65": NewTopicSigner(old), "ml-dsa-87": NewTopicSigner(mlsigtest.NewKey(t))}
	trusted := [][]byte{signers["ml-dsa-65"].PublicKey(), signers["ml-dsa-87"].PublicKey()}
	for name, ts := range signers {
		sg, err := ts.SignAt("drift.x", "s", []byte("p"), day65)
		if err != nil {
			t.Fatal(err)
		}
		if sg.Algorithm != name {
			t.Errorf("algorithm %q, want %q", sg.Algorithm, name)
		}
		if err := CheckKey(sg, trusted); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := verifySignatureAt("drift.x", "s", []byte("p"), sg, nil, day65); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		// Each is refused when only the other is trusted.
		for other, o := range signers {
			if other != name && !errors.Is(CheckKey(sg, [][]byte{o.PublicKey()}), ErrUntrustedKey) {
				t.Errorf("%s accepted against the %s key", name, other)
			}
		}
	}
}

// The algorithm a message names is its key's, or the message is refused,
// by the cheap check and by the signature check each on its own.
func TestAlgorithmMustBeTheKeys(t *testing.T) {
	ts := newSigner(t)
	sg, err := ts.Sign("drift.x", "s", []byte("p"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ml-dsa-65", "ml-dsa-44", "ML-DSA-87", ""} {
		bad := sg
		bad.Algorithm = name
		if err := CheckKey(bad, [][]byte{ts.PublicKey()}); !errors.Is(err, ErrWrongAlgorithm) {
			t.Errorf("CheckKey with algorithm %q: %v", name, err)
		}
		if err := VerifySignature("drift.x", "s", []byte("p"), bad); !errors.Is(err, ErrWrongAlgorithm) {
			t.Errorf("VerifySignature with algorithm %q: %v", name, err)
		}
	}
}

func TestValidPublicKeySizes(t *testing.T) {
	old, err := mlsig.GenerateKey(mlsig.MLDSA65)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidPublicKey(old.Public().Bytes()) || !ValidPublicKey(mlsigtest.NewKey(t).Public().Bytes()) {
		t.Error("a real public key is refused")
	}
	for _, n := range []int{0, 32, 1312, 1951, 2591, 2593} {
		if ValidPublicKey(make([]byte, n)) {
			t.Errorf("%d bytes accepted as a public key", n)
		}
	}
}

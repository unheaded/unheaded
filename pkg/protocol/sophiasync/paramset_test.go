// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package sophiasync

import (
	"errors"
	"os"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/cryptopolicy"
)

// S-CNSA-NOW Step 84 (ADR-159). testdata/mldsa65-delta.bin is an encoded
// delta signed by develop dbd1e4565 with cloudflare/circl (key seed: the byte
// 0x42 thirty-two times). Do not regenerate it with newer code.
func TestDeltaSignedBeforeTheMoveVerifies(t *testing.T) {
	b, err := os.ReadFile("testdata/mldsa65-delta.bin")
	if err != nil {
		t.Fatal(err)
	}
	d, err := DecodeDelta(b)
	if err != nil {
		t.Fatal(err)
	}
	policy := cryptopolicy.Default()
	trusted := [][]byte{d.PublicKey}
	day := time.Date(2027, 6, 30, 12, 0, 0, 0, time.UTC)
	if err := verifyAt(d, trusted, policy, day); err != nil {
		t.Fatalf("a delta circl signed is refused: %v", err)
	}
	if err := verifyAt(d, trusted, policy, day.AddDate(0, 0, 1)); !errors.Is(err, mlsig.ErrPolicy) {
		t.Fatalf("after the policy's date: %v, want ErrPolicy", err)
	}
	d.Version++
	if err := verifyAt(d, trusted, policy, day); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("a changed delta: %v", err)
	}
}

// An ML-DSA-87 delta names its own algorithm and is refused under another.
func TestDeltaAlgorithmMustBeTheKeys(t *testing.T) {
	ds := newDeltaSigner(t)
	d := testDelta(1)
	if err := ds.Sign(d); err != nil {
		t.Fatal(err)
	}
	if d.Algorithm != mlsig.MLDSA87.Name() {
		t.Fatalf("algorithm %q", d.Algorithm)
	}
	d.Algorithm = mlsig.MLDSA65.Name()
	if err := Verify(d, [][]byte{ds.PublicKey()}); !errors.Is(err, ErrWrongAlgorithm) {
		t.Fatalf("an 87 delta named ml-dsa-65: %v", err)
	}
}

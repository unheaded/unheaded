// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build go1.27

package gungnir

import (
	"encoding/json"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"
)

// The move itself, ahead of time: Go's crypto/mldsa (through pkg/crypto/mlsig)
// verifies the seal circl made, over the same signed message and context.
// So Step 79 changes which library is called, not what a signature is.
func TestGoldenSealVerifiesOnTheStandardLibrary(t *testing.T) {
	payload := golden(t, "payload.txt")
	pub, err := mlsig.ParsePublicKey(golden(t, "mldsa65-public.pub"))
	if err != nil || pub.Set() != mlsig.MLDSA65 {
		t.Fatalf("the golden public key: %v", err)
	}
	var seal GungnirSeal
	if err := json.Unmarshal(golden(t, "mldsa65-seal.json"), &seal); err != nil {
		t.Fatal(err)
	}
	// Any day before the policy stops accepting ML-DSA-65.
	day := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	if err := mlsig.Verify(pub, mlsig.PurposeOther, signedMessage(&seal), sealContext, seal.Mldsa65Sig, nil, day); err != nil {
		t.Fatalf("crypto/mldsa refuses the seal circl made: %v", err)
	}
	ev, err := ParseEvidenceSeal(golden(t, "mldsa65-evidence-seal.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mlsig.Verify(pub, mlsig.PurposeOther, evidenceMessage(ev), evidenceContext, ev.Mldsa65Sig, nil, day); err != nil {
		t.Fatalf("crypto/mldsa refuses the evidence seal circl made: %v", err)
	}
	if mlsig.Verify(pub, mlsig.PurposeOther, signedMessage(&seal), evidenceContext, seal.Mldsa65Sig, nil, day) == nil {
		t.Fatal("a seal verified as evidence")
	}
	_ = payload
}

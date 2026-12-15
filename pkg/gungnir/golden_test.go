// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gungnir

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// S-CNSA-NOW Step 79 (ADR-159): artefacts signed before pkg/gungnir moved
// to crypto/mldsa keep verifying. testdata/ holds a seal, an evidence seal
// and a detached signature made by develop 78c8948a3 (testdata/README.md).
// This test is the anchor: it passes on the code that made them and must
// keep passing through the move.

// goldenDay is before the policy stops accepting ML-DSA-65: the anchor must
// not start failing the day it does (paramset_test.go tests that day).
var goldenDay = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

func golden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGoldenMLDSA65StillVerifies(t *testing.T) {
	payload := golden(t, "payload.txt")
	pub, err := LoadPublicKeyFile(filepath.Join("testdata", "mldsa65-public.pub"))
	if err != nil {
		t.Fatal(err)
	}
	var seal GungnirSeal
	if err := json.Unmarshal(golden(t, "mldsa65-seal.json"), &seal); err != nil {
		t.Fatal(err)
	}
	if seal.Algorithm != "ml-dsa-65" || len(seal.Mldsa65Sig) != 3309 {
		t.Fatalf("the golden seal: algorithm %q, %d signature bytes", seal.Algorithm, len(seal.Mldsa65Sig))
	}
	if err := verifyAt(payload, &seal, pub, nil, goldenDay); err != nil {
		t.Fatalf("a seal made before the move no longer verifies: %v", err)
	}
	tampered := seal
	tampered.ExpiresAtUnix++
	if verifyAt(payload, &tampered, pub, nil, goldenDay) == nil {
		t.Fatal("the golden seal verifies with its expiry changed")
	}
	ev, err := ParseEvidenceSeal(golden(t, "mldsa65-evidence-seal.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyEvidenceAt(payload, ev, pub, "golden", nil, goldenDay); err != nil {
		t.Fatalf("an evidence seal made before the move no longer verifies: %v", err)
	}
	if verifyEvidenceAt(payload, ev, pub, "another-purpose", nil, goldenDay) == nil {
		t.Fatal("the golden evidence seal verifies for another purpose")
	}
	if err := verifyEvidenceDetachedAt(payload, golden(t, "mldsa65-evidence-detached.sig"), pub, "golden", nil, goldenDay); err != nil {
		t.Fatalf("a detached evidence signature made before the move no longer verifies: %v", err)
	}
}

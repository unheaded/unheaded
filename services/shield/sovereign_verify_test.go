// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package shield

import (
	"crypto/sha256"
	"strings"
	"testing"

	"unheaded/pkg/sophia"
)

func TestAlgoFamily(t *testing.T) {
	tests := []struct {
		algoID uint8
		want   string
	}{
		{0x01, FamilyHashBased},
		{0x02, FamilyLattice},
		{0x03, FamilyLattice},
		{0x05, FamilyCodeBased},
		{0xFF, "unknown"},
	}

	for _, tt := range tests {
		got := AlgoFamily(tt.algoID)
		if got != tt.want {
			t.Errorf("AlgoFamily(%#x) = %q, want %q", tt.algoID, got, tt.want)
		}
	}
}

// Two valid signatures from two families are refused too, in words that say
// why, and the packet's sequence number is not used up.
func TestVerifySovereign_SaysItIsNotImplemented(t *testing.T) {
	v := newTestVerifier()
	sig, _ := loadTestData(v)
	pkt := makePacket(sig)
	for name, sov := range map[string]*SovereignSig{
		"none":        nil,
		"empty slots": {},
		"two slots":   {Sigs: [3]SovereignSigSlot{{SigRef: 1, AlgoID: 0x02}, {SigRef: 2, AlgoID: 0x01}}},
	} {
		res := NewSovereignVerifier(v).VerifySovereign(pkt, sov)
		if res.Passed || !strings.Contains(res.FailReason, "not implemented") {
			t.Errorf("%s: %+v", name, res)
		}
	}
	if res := v.Verify(pkt); !res.Passed {
		t.Errorf("the packet afterwards: %+v", res)
	}
}

func TestPrecomputeSovereignSigs_FamilyDiversity(t *testing.T) {
	v := NewPQCVerifier()
	sv := NewSovereignVerifier(v)
	mgr := sophia.NewPQCMapManager("/tmp/test-sovereign-precompute")
	if err := mgr.CreatePQCMaps(); err != nil {
		t.Fatalf("CreatePQCMaps: %v", err)
	}

	// Two signers from same family (lattice) should fail.
	signers := []SovereignSigner{
		{AlgoID: 0x02, ParamSet: 0x01, Sign: func(msg []byte) ([]byte, error) { return []byte("sig1"), nil }},
		{AlgoID: 0x03, ParamSet: 0x01, Sign: func(msg []byte) ([]byte, error) { return []byte("sig2"), nil }},
	}
	_, err := sv.PrecomputeSovereignSigs([]byte("test-pseudo-header"), signers, mgr)
	if err == nil {
		t.Fatal("expected error: both signers from same family (lattice)")
	}
}

func TestPrecomputeSovereignSigs_Success(t *testing.T) {
	v := NewPQCVerifier()
	sv := NewSovereignVerifier(v)
	mgr := sophia.NewPQCMapManager("/tmp/test-sovereign-precompute-ok")
	if err := mgr.CreatePQCMaps(); err != nil {
		t.Fatalf("CreatePQCMaps: %v", err)
	}

	signers := []SovereignSigner{
		{AlgoID: 0x01, ParamSet: 0x01, Sign: func(msg []byte) ([]byte, error) { return []byte("hash-sig"), nil }},
		{AlgoID: 0x02, ParamSet: 0x01, Sign: func(msg []byte) ([]byte, error) { return []byte("lattice-sig"), nil }},
	}

	entry, err := sv.PrecomputeSovereignSigs([]byte("test-pseudo-header"), signers, mgr)
	if err != nil {
		t.Fatalf("PrecomputeSovereignSigs: %v", err)
	}

	if entry.AlgoID1 != 0x01 {
		t.Fatalf("AlgoID1 = %#x, want 0x01", entry.AlgoID1)
	}
	if entry.AlgoID2 != 0x02 {
		t.Fatalf("AlgoID2 = %#x, want 0x02", entry.AlgoID2)
	}
}

func TestVerifySovereignFromSophia(t *testing.T) {
	v := NewPQCVerifier()
	sv := NewSovereignVerifier(v)
	mgr := sophia.NewPQCMapManager("/tmp/test-sovereign-sophia")
	if err := mgr.CreatePQCMaps(); err != nil {
		t.Fatalf("CreatePQCMaps: %v", err)
	}

	// Store a sovereign sig entry.
	entry := &sophia.SovereignSigEntry{
		SigRef1: 1, AlgoID1: 0x01, Status1: 0x00,
		SigRef2: 2, AlgoID2: 0x02, Status2: 0x00,
	}
	if err := mgr.LoadSovereignSig(1, entry); err != nil {
		t.Fatalf("LoadSovereignSig: %v", err)
	}

	pkt := &PQCPacketInfo{
		Flags:    0x0A,
		SigRef:   1,
		KeyRef:   1,
		SeqNum:   1,
		SrcSvcID: 10,
		DstSvcID: 11,
	}

	result, err := sv.VerifySovereignFromSophia(pkt, mgr, 1)
	if err != nil {
		t.Fatalf("VerifySovereignFromSophia: %v", err)
	}

	if result.Passed || !strings.Contains(result.FailReason, "not implemented") {
		t.Fatalf("%+v, want a refusal that says why", result)
	}
	got, err := mgr.LookupSovereignSig(1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status1 != 0 || got.Status2 != 0 {
		t.Errorf("stored statuses %#x and %#x for signatures nobody checked", got.Status1, got.Status2)
	}
	if _, err := sv.VerifySovereignFromSophia(pkt, mgr, 2); err == nil {
		t.Error("an entry that is not there is no error")
	}
}

func TestPrecomputeSovereignSigs_TooFewSigners(t *testing.T) {
	v := NewPQCVerifier()
	sv := NewSovereignVerifier(v)
	mgr := sophia.NewPQCMapManager("/tmp/test-sovereign-too-few")
	if err := mgr.CreatePQCMaps(); err != nil {
		t.Fatalf("CreatePQCMaps: %v", err)
	}

	signers := []SovereignSigner{
		{AlgoID: 0x01, ParamSet: 0x01, Sign: func(msg []byte) ([]byte, error) { return []byte("sig"), nil }},
	}
	_, err := sv.PrecomputeSovereignSigs([]byte("test"), signers, mgr)
	if err == nil {
		t.Fatal("expected error with only 1 signer")
	}
}

// testHashPfx computes SHA-256(sig)[0:4].
func testHashPfx(sig []byte) [4]byte {
	h := sha256.Sum256(sig)
	var pfx [4]byte
	copy(pfx[:], h[:4])
	return pfx
}

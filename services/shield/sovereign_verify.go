// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package shield

import (
	"errors"
	"fmt"

	"unheaded/pkg/sophia"
)

// AlgorithmFamily groups algorithms by cryptographic construction.
const (
	FamilyHashBased = "hash-based" // SLH-DSA
	FamilyLattice   = "lattice"    // ML-DSA; the withdrawn 0x03 stays here so it can never count as a new family
	FamilyCodeBased = "code-based" // HQC
)

// AlgoFamily returns the algorithm family for a given AlgoID.
func AlgoFamily(algoID uint8) string {
	switch algoID {
	case 0x01:
		return FamilyHashBased
	case 0x02, 0x03:
		return FamilyLattice
	case 0x05:
		return FamilyCodeBased
	default:
		return "unknown"
	}
}

// SovereignSig names up to three signatures over one packet, for the
// SOVEREIGN tier.
type SovereignSig struct {
	Sigs [3]SovereignSigSlot
}

// SovereignSigSlot is one of the 3 signature slots.
type SovereignSigSlot struct {
	SigRef uint32
	AlgoID uint8
}

// ErrSovereignNotImplemented is why nothing passes at the SOVEREIGN tier.
var ErrSovereignNotImplemented = errors.New("the SOVEREIGN tier's 2-of-3 multi-signature check is not implemented: " +
	"a packet carries one key reference, one hash prefix and one sequence number, so it can vouch for one signature only")

// SovereignVerifier stands where the SOVEREIGN tier's 2-of-3 check belongs. It
// refuses every packet.
type SovereignVerifier struct{}

// NewSovereignVerifier takes the verifier that a real check would use.
func NewSovereignVerifier(_ *PQCVerifier) *SovereignVerifier {
	return &SovereignVerifier{}
}

// SovereignResult is the verdict on a packet at the SOVEREIGN tier.
type SovereignResult struct {
	Passed     bool
	FailReason string
}

// VerifySovereign refuses, with ErrSovereignNotImplemented as the reason. It
// checks no signature, so the packet's sequence number is not used up.
func (sv *SovereignVerifier) VerifySovereign(*PQCPacketInfo, *SovereignSig) *SovereignResult {
	return &SovereignResult{FailReason: ErrSovereignNotImplemented.Error()}
}

// PrecomputeSovereignSigs pre-signs a pseudo-header with multiple signers
// and stores the results in Sophia maps. Nothing verifies them yet
// (ErrSovereignNotImplemented).
func (sv *SovereignVerifier) PrecomputeSovereignSigs(
	pseudoHeader []byte,
	signers []SovereignSigner,
	mapMgr *sophia.PQCMapManager,
) (*sophia.SovereignSigEntry, error) {
	if len(signers) < 2 || len(signers) > 3 {
		return nil, fmt.Errorf("shield: sovereign pre-compute requires 2-3 signers, got %d", len(signers))
	}

	// Validate family diversity before crypto work (fail-fast).
	families := make(map[string]bool)
	for _, s := range signers {
		families[AlgoFamily(s.AlgoID)] = true
	}
	if len(families) < 2 {
		return nil, fmt.Errorf("shield: sovereign pre-compute requires at least 2 distinct families, got %d", len(families))
	}

	entry := &sophia.SovereignSigEntry{}

	for i, signer := range signers {
		sig, err := signer.Sign(pseudoHeader)
		if err != nil {
			return nil, fmt.Errorf("shield: sovereign pre-compute signer %d: %w", i, err)
		}

		sigEntry := &sophia.PQCSigEntry{
			AlgoID:    signer.AlgoID,
			ParamSet:  signer.ParamSet,
			Tier:      0x03,             // SOVEREIGN
			Status:    0x01,             // active
			SigLen:    uint32(len(sig)), // #nosec G115 -- a signature of a few KiB
			Signature: sig,
		}
		sigRef, err := mapMgr.LoadSignature(sigEntry)
		if err != nil {
			return nil, fmt.Errorf("shield: sovereign pre-compute store sig %d: %w", i, err)
		}

		switch i {
		case 0:
			entry.SigRef1, entry.AlgoID1, entry.Status1 = sigRef, signer.AlgoID, 0x00
		case 1:
			entry.SigRef2, entry.AlgoID2, entry.Status2 = sigRef, signer.AlgoID, 0x00
		case 2:
			entry.SigRef3, entry.AlgoID3, entry.Status3 = sigRef, signer.AlgoID, 0x00
		}
	}

	return entry, nil
}

// SovereignSigner provides the data needed to sign with one of the 3 slots.
type SovereignSigner struct {
	AlgoID   uint8
	ParamSet uint8
	Sign     func(message []byte) ([]byte, error)
}

// VerifySovereignFromSophia looks up a sovereign signature entry and refuses
// the packet as VerifySovereign does. The entry's statuses stay as they are: no
// signature was checked.
func (sv *SovereignVerifier) VerifySovereignFromSophia(
	pkt *PQCPacketInfo,
	mapMgr *sophia.PQCMapManager,
	sovSigRef uint32,
) (*SovereignResult, error) {
	if _, err := mapMgr.LookupSovereignSig(sovSigRef); err != nil {
		return nil, fmt.Errorf("shield: sovereign lookup: %w", err)
	}
	return sv.VerifySovereign(pkt, nil), nil
}

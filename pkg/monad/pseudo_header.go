// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package monad

import (
	"encoding/binary"
	"errors"
)

// PseudoHeaderSize is the size of the pseudo-header for PQC signing: the sum
// of the fields draft-bellis-unheaded-pqc-authentication-01 Section 7 lists
// (its text says 52; the number is corrected in -02, Stevie's ruling
// 2026-11-24).
const PseudoHeaderSize = 44

// MaxFlowLabel is the largest IPv6 flow label (20 bits).
const MaxFlowLabel = 1<<20 - 1

// ErrFlowLabel is returned for a flow label that does not fit 20 bits.
var ErrFlowLabel = errors.New("monad: flow label does not fit 20 bits")

// PseudoHeader is the data that gets signed for PQC authentication: fields
// no hop changes. hop_count, the flags octet and the checksum are left out,
// because a signature over them would end at the first hop.
//
// Layout (44 octets, big-endian):
//
//	Octet  0-15: source IPv6 address
//	Octet 16-31: destination IPv6 address
//	Octet 32-35: flow label in the top 20 bits, then 12 zero bits
//	Octet 36-37: source port (0 when the transport has none)
//	Octet 38-39: destination port (0 when the transport has none)
//	Octet 40-43: SeqNum
//
// The algorithm's identifier is bound through the signature's context string
// (pqc.SignPacket, Stevie 2026-11-24). SigRef and KeyRef are not covered.
type PseudoHeader struct {
	SrcIP     [16]byte
	DstIP     [16]byte
	FlowLabel uint32 // 20 bits; Marshal writes no other
	SrcPort   uint16
	DstPort   uint16
	SeqNum    uint32
}

// Marshal serializes the 44 octets for signing.
func (ph *PseudoHeader) Marshal() [PseudoHeaderSize]byte {
	var buf [PseudoHeaderSize]byte
	copy(buf[0:16], ph.SrcIP[:])
	copy(buf[16:32], ph.DstIP[:])
	binary.BigEndian.PutUint32(buf[32:36], (ph.FlowLabel&MaxFlowLabel)<<12)
	binary.BigEndian.PutUint16(buf[36:38], ph.SrcPort)
	binary.BigEndian.PutUint16(buf[38:40], ph.DstPort)
	binary.BigEndian.PutUint32(buf[40:44], ph.SeqNum)
	return buf
}

// BuildPseudoHeader constructs a pseudo-header, refusing a flow label wider
// than 20 bits: cutting it would let two labels share one signature.
func BuildPseudoHeader(srcIP, dstIP [16]byte, flowLabel uint32, srcPort, dstPort uint16, seqNum uint32) (*PseudoHeader, error) {
	if flowLabel > MaxFlowLabel {
		return nil, ErrFlowLabel
	}
	return &PseudoHeader{SrcIP: srcIP, DstIP: dstIP, FlowLabel: flowLabel, SrcPort: srcPort, DstPort: dstPort, SeqNum: seqNum}, nil
}

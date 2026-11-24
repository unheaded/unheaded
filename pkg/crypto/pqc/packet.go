// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package pqc

import "errors"

// packetLabel begins the context of every packet signature. A change of the
// signed octets or of this construction takes a new label.
const packetLabel = "unheaded-pqc-packet-v1"

// PacketContext is the FIPS 204 and FIPS 205 context string of a signature
// over the PQC pseudo-header (pkg/monad): the label, the algorithm and its
// parameter set. No two of them sign the same input, so a signature cannot be
// presented under another identifier, nor one made for another purpose as a
// packet's. The draft's algo_id is one parameter-set octet; here the family
// and the set are two until one table owns the values.
func PacketContext(algo AlgoID, params ParameterSet) []byte {
	return append([]byte(packetLabel), byte(algo), byte(params))
}

// ContextSigner signs under a context string and says which algorithm and set
// it is.
type ContextSigner interface {
	Signer
	SignContext(message, context []byte) ([]byte, error)
	ParameterSetID() ParameterSet
}

// SignPacket signs a pseudo-header under PacketContext.
func SignPacket(s ContextSigner, pseudoHeader []byte) ([]byte, error) {
	if s == nil {
		return nil, errors.New("pqc: no signer")
	}
	return s.SignContext(pseudoHeader, PacketContext(s.AlgoID(), s.ParameterSetID()))
}

// VerifyPacket checks a signature SignPacket made. Errors and results are
// VerifySignature's.
func VerifyPacket(algo AlgoID, params ParameterSet, pseudoHeader, signature, publicKey []byte) (bool, error) {
	return verifyContext(algo, params, pseudoHeader, signature, publicKey, PacketContext(algo, params))
}

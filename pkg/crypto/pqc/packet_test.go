// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package pqc

import (
	"bytes"
	"errors"
	"testing"
)

func TestPacketContext(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range []AlgoID{AlgoMLDSA, AlgoSLHDSA} {
		for _, p := range []ParameterSet{MLDSA44, MLDSA65, MLDSA87, SLHDSA_SHA2_128f, SLHDSA_SHAKE_128f} {
			c := PacketContext(a, p)
			if len(c) > 255 || seen[string(c)] {
				t.Fatalf("context %x: too long or used twice", c)
			}
			seen[string(c)] = true
		}
	}
	if want := append([]byte("unheaded-pqc-packet-v1"), 0x02, byte(MLDSA65)); !bytes.Equal(PacketContext(AlgoMLDSA, MLDSA65), want) {
		t.Fatalf("context = %x, want %x", PacketContext(AlgoMLDSA, MLDSA65), want)
	}
}

func TestPacketSignatures(t *testing.T) {
	header := bytes.Repeat([]byte{7}, 44)
	type signer interface {
		Signer
		SignContext(message, context []byte) ([]byte, error)
		ParameterSetID() ParameterSet
	}
	_, ml44, err := GenerateMLDSAKeyPair(MLDSA44)
	if err != nil {
		t.Fatal(err)
	}
	_, ml65, err := GenerateMLDSAKeyPair(MLDSA65)
	if err != nil {
		t.Fatal(err)
	}
	_, ml87, err := GenerateMLDSAKeyPair(MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	_, slh, err := GenerateSLHDSAKeyPair(SLHDSA_SHA2_128f)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []signer{ml44, ml65, ml87, slh} {
		algo, set, pub := s.AlgoID(), s.ParameterSetID(), s.PublicKey()
		sig, err := SignPacket(s, header)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := VerifyPacket(algo, set, header, sig, pub); !ok || err != nil {
			t.Fatalf("%v/%v: %v %v", algo, set, ok, err)
		}
		other := bytes.Clone(header)
		other[43] ^= 1
		if ok, _ := VerifyPacket(algo, set, other, sig, pub); ok {
			t.Errorf("%v/%v: another header verifies", algo, set)
		}
		// A packet signature is nothing elsewhere, and the reverse.
		if ok, _ := VerifySignature(algo, set, header, sig, pub); ok {
			t.Errorf("%v/%v: verifies without the context", algo, set)
		}
		plain, err := s.Sign(header)
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := VerifyPacket(algo, set, header, plain, pub); ok {
			t.Errorf("%v/%v: a plain signature verifies as a packet's", algo, set)
		}
		// Signed under another algorithm's context, by the same key.
		wrong, err := s.SignContext(header, PacketContext(algo, set+1))
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := VerifyPacket(algo, set, header, wrong, pub); ok {
			t.Errorf("%v/%v: another identifier's signature verifies", algo, set)
		}
		if _, err := s.SignContext(header, make([]byte, 256)); err == nil {
			t.Errorf("%v/%v: a 256-octet context was signed", algo, set)
		}
	}
	if _, err := VerifyPacket(AlgoWithdrawn03, MLDSA65, header, nil, nil); !errors.Is(err, ErrAlgorithmNotAvailable) {
		t.Errorf("withdrawn algorithm: %v", err)
	}
	if _, err := VerifyPacket(AlgoMLDSA, SLHDSA_SHA2_128f, header, nil, nil); !errors.Is(err, ErrInvalidParameterSet) {
		t.Errorf("a set of another family: %v", err)
	}
	if _, err := SignPacket(nil, header); err == nil {
		t.Error("nil signer")
	}
}

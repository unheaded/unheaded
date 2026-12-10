// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"errors"
	"fmt"
)

// COSE algorithm identifiers this package verifies.
const (
	AlgES256 = -7 // ECDSA P-256 with SHA-256
	AlgEdDSA = -8 // Ed25519
)

// ErrKey means a COSE key this package does not accept.
var ErrKey = errors.New("webauthn: unsupported or malformed COSE key")

// parseCOSEKey reads a COSE_Key: EC2 P-256 for ES256 or OKP Ed25519 for
// EdDSA, nothing else, no label but the ones each needs. It returns the key
// and its algorithm.
func parseCOSEKey(b []byte) (crypto.PublicKey, int, error) {
	v, err := Decode(b)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrKey, err)
	}
	return coseFromValue(v)
}

func coseFromValue(v Value) (crypto.PublicKey, int, error) {
	if v.Kind != KindMap {
		return nil, 0, fmt.Errorf("%w: not a map", ErrKey)
	}
	ints := map[int64]int64{}
	bins := map[int64][]byte{}
	for _, p := range v.Map {
		if p.Key.Kind != KindInt {
			return nil, 0, fmt.Errorf("%w: a text label", ErrKey)
		}
		switch p.Val.Kind {
		case KindInt:
			ints[p.Key.Int] = p.Val.Int
		case KindBytes:
			bins[p.Key.Int] = p.Val.Bytes
		default:
			return nil, 0, fmt.Errorf("%w: label %d has a value of another type", ErrKey, p.Key.Int)
		}
	}
	want := func(labels ...int64) error {
		if len(v.Map) != len(labels) {
			return fmt.Errorf("%w: %d labels, want %d", ErrKey, len(v.Map), len(labels))
		}
		for _, l := range labels {
			_, i := ints[l]
			_, b := bins[l]
			if !i && !b {
				return fmt.Errorf("%w: label %d missing", ErrKey, l)
			}
		}
		return nil
	}
	kty, alg := ints[1], ints[3]
	switch {
	case kty == 2 && alg == AlgES256:
		if err := want(1, 3, -1, -2, -3); err != nil {
			return nil, 0, err
		}
		x, y := bins[-2], bins[-3]
		if ints[-1] != 1 || len(x) != 32 || len(y) != 32 {
			return nil, 0, fmt.Errorf("%w: not a P-256 point", ErrKey)
		}
		pt := append(append([]byte{4}, x...), y...)
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pt)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: %v", ErrKey, err)
		}
		return pub, AlgES256, nil
	case kty == 1 && alg == AlgEdDSA:
		if err := want(1, 3, -1, -2); err != nil {
			return nil, 0, err
		}
		x := bins[-2]
		if ints[-1] != 6 || len(x) != ed25519.PublicKeySize {
			return nil, 0, fmt.Errorf("%w: not an Ed25519 key", ErrKey)
		}
		return ed25519.PublicKey(append([]byte{}, x...)), AlgEdDSA, nil
	}
	return nil, 0, fmt.Errorf("%w: kty %d with alg %d", ErrKey, kty, alg)
}

// CheckCredential reports whether a stored credential is one this package
// can verify: its key parses and its algorithm is the key's.
func CheckCredential(c Credential) error {
	if len(c.ID) == 0 || len(c.ID) > MaxCredentialID {
		return fmt.Errorf("%w: credential id of %d bytes", ErrKey, len(c.ID))
	}
	_, alg, err := parseCOSEKey(c.COSEKey)
	if err != nil {
		return err
	}
	if alg != c.Alg {
		return ErrAlgorithm
	}
	return nil
}

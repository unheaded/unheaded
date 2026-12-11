// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
)

// Flags are the authenticator data's flag bits.
type Flags byte

// The flags this package reads.
const (
	FlagUP Flags = 0x01 // user present
	FlagUV Flags = 0x04 // user verified
	FlagAT Flags = 0x40 // attested credential data follows
	FlagED Flags = 0x80 // extensions follow
)

// Credential is what a relying party stores for one security key.
type Credential struct {
	ID         []byte
	COSEKey    []byte
	Alg        int
	UVRequired bool // the key verified its user at enrolment: every assertion must too
}

// RelyingParty is the RP ID and the exact origins accepted.
type RelyingParty struct {
	ID      string
	Origins []string
}

// Errors of the authenticator data and signature checks.
var (
	ErrAuthData  = errors.New("webauthn: authenticator data is malformed")
	ErrRPID      = errors.New("webauthn: authenticator data is for another RP ID")
	ErrNoUP      = errors.New("webauthn: the user was not present")
	ErrNoUV      = errors.New("webauthn: the user was not verified")
	ErrAlgorithm = errors.New("webauthn: the credential's algorithm does not match its key")
	ErrSignature = errors.New("webauthn: the signature does not verify")
)

// authData is the parsed authenticator data.
type authData struct {
	flags     Flags
	signCount uint32
	credID    []byte // with FlagAT
	credKey   []byte // the COSE key's bytes, with FlagAT
}

// minAuthData is the RP ID hash, the flags and the counter.
const minAuthData = 37

// parseAuthData reads authenticator data for rp: the RP ID hash must be
// rp's, the attested credential data and extensions (when flagged) must
// parse, and nothing may follow them.
func parseAuthData(rp RelyingParty, b []byte) (authData, error) {
	var ad authData
	if len(b) < minAuthData {
		return ad, fmt.Errorf("%w: %d bytes", ErrAuthData, len(b))
	}
	want := sha256.Sum256([]byte(rp.ID))
	if subtle.ConstantTimeCompare(b[:32], want[:]) != 1 {
		return ad, ErrRPID
	}
	ad.flags = Flags(b[32])
	ad.signCount = binary.BigEndian.Uint32(b[33:37])
	rest := b[minAuthData:]
	if ad.flags&FlagAT != 0 {
		if len(rest) < 18 {
			return ad, fmt.Errorf("%w: attested credential data too short", ErrAuthData)
		}
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[18:]
		if n == 0 || n > MaxCredentialID || len(rest) < n {
			return ad, fmt.Errorf("%w: credential id of %d bytes", ErrAuthData, n)
		}
		ad.credID, rest = rest[:n], rest[n:]
		_, after, err := DecodeFirst(rest)
		if err != nil {
			return ad, fmt.Errorf("%w: credential key: %v", ErrAuthData, err)
		}
		ad.credKey, rest = rest[:len(rest)-len(after)], after
	}
	if ad.flags&FlagED != 0 {
		v, after, err := DecodeFirst(rest)
		if err != nil || v.Kind != KindMap {
			return ad, fmt.Errorf("%w: extensions", ErrAuthData)
		}
		rest = after
	}
	if len(rest) != 0 {
		return ad, fmt.Errorf("%w: %d bytes after the data", ErrAuthData, len(rest))
	}
	return ad, nil
}

// VerifyAssertion checks one assertion of cred for rp against the
// challenge the relying party issued, and returns the authenticator's
// counter and flags. Comparing the counter with the stored one is the
// caller's: a counter that goes back is a refusal and an audit event.
func VerifyAssertion(rp RelyingParty, cred Credential, challenge, clientDataJSON, rawAuthData, sig []byte) (uint32, Flags, error) {
	if err := checkClientData(rp, "webauthn.get", challenge, clientDataJSON); err != nil {
		return 0, 0, err
	}
	ad, err := parseAuthData(rp, rawAuthData)
	if err != nil {
		return 0, 0, err
	}
	if ad.flags&FlagUP == 0 {
		return 0, 0, ErrNoUP
	}
	if cred.UVRequired && ad.flags&FlagUV == 0 {
		return 0, 0, ErrNoUV
	}
	if err := verifySignature(cred, rawAuthData, clientDataJSON, sig); err != nil {
		return 0, 0, err
	}
	return ad.signCount, ad.flags, nil
}

// verifySignature checks sig over authData || SHA-256(clientDataJSON) with
// the credential's key, in its own algorithm and no other.
func verifySignature(cred Credential, rawAuthData, clientDataJSON, sig []byte) error {
	pub, alg, err := parseCOSEKey(cred.COSEKey)
	if err != nil {
		return err
	}
	if alg != cred.Alg {
		return ErrAlgorithm
	}
	h := sha256.Sum256(clientDataJSON)
	msg := make([]byte, 0, len(rawAuthData)+len(h))
	msg = append(append(msg, rawAuthData...), h[:]...)
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if !canonicalDER(sig) {
			return fmt.Errorf("%w: not a DER ECDSA signature", ErrSignature)
		}
		d := sha256.Sum256(msg)
		if !ecdsa.VerifyASN1(k, d[:], sig) {
			return ErrSignature
		}
	case ed25519.PublicKey:
		if !ed25519.Verify(k, msg, sig) {
			return ErrSignature
		}
	default:
		return ErrAlgorithm
	}
	return nil
}

// canonicalDER reports whether sig is an ECDSA signature in DER: one
// SEQUENCE of two positive INTEGERs, minimal, nothing after it. A high S is
// accepted: security keys do not normalise it, and a fresh challenge makes
// a malleated signature worthless (S-KEY-GATE Step 38, decided).
func canonicalDER(sig []byte) bool {
	var rs struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(sig, &rs)
	if err != nil || len(rest) != 0 || rs.R.Sign() <= 0 || rs.S.Sign() <= 0 {
		return false
	}
	again, err := asn1.Marshal(rs)
	return err == nil && bytes.Equal(again, sig)
}

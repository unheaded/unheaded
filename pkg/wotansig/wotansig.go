// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package wotansig signs and verifies Wotan topic messages with ML-DSA
// (ML-DSA-87 for new keys; ML-DSA-65 until the crypto policy's
// accept_mldsa65_until, ADR-159) (ADR-043 hard condition #2, ADR-105 signed drift events).
//
// It is the importable half of services/wotan/internal/signing: publishers
// (wotan-client, Heimdall) sign with TopicSigner, and any subscriber can
// re-verify a delivered event with VerifyEvent against the public keys it
// trusts. Wotan's own replay window and clock-skew check stay in
// services/wotan/internal/signing; a subscriber checking an event later has
// no use for either, since the signature proves who sent the message
// whenever it is checked.
//
// What a signature covers (canonical form "wotan/topic-sig/v2", unchanged
// from before the move and pinned by a golden vector):
//
//	SHA-256("wotan/topic-sig/v2" || 0 || topic || 0 || sender || 0 ||
//	        signed_at (int64, big-endian, Unix ms) || payload)
//
// The sender is the publish request's sender_id or, when the publisher sent
// none, the display_name Wotan authorized it under ("service" when it gave
// none). Wotan delivers it as TopicEvent.sender_id on signed messages, with
// signature, public_key, algorithm and signed_at_unix_ms beside it.
package wotansig

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/cryptopolicy"
)

// Domain is the canonical form's domain-separation prefix.
const Domain = "wotan/topic-sig/v2"

// sigContext is the FIPS 204 context string: empty, as it always was. The
// domain is inside the signed digest instead (Canonicalize).
const sigContext = ""

// The error texts are the ones services/wotan/internal/signing always used:
// Wotan returns them to publishers.
var (
	ErrInvalidSignature = errors.New("signing: signature verification failed")
	ErrWrongAlgorithm   = errors.New("signing: the algorithm must be the signing key's own: ml-dsa-87, or ml-dsa-65 for an older key")
	ErrNoTrustedKeys    = errors.New("signing: no trusted signing keys configured (topics.signing_keys)")
	ErrUntrustedKey     = errors.New("signing: public key is not a trusted signing key")
	// ErrNoSigner refuses to sign without a key.
	ErrNoSigner = errors.New("signing: no signing key")
	// ErrNUL refuses to sign a topic or sender that holds a NUL.
	ErrNUL = errors.New("signing: NUL in the topic or sender")
)

// Signed is a topic message's signature and what a verifier needs with it.
type Signed struct {
	Signature      []byte
	PublicKey      []byte
	Algorithm      string
	SignedAtUnixMs int64
}

// Canonicalize returns the digest a topic signature covers (see the package
// doc). The fields are NUL-separated and the time is fixed-width, so no two
// distinct (topic, sender, time, payload) tuples whose topic and sender hold
// no NUL share a digest.
func Canonicalize(topic, senderID string, signedAtMs int64, payload []byte) []byte {
	h := sha256.New()
	h.Write([]byte(Domain))
	h.Write([]byte{0})
	h.Write([]byte(topic))
	h.Write([]byte{0})
	h.Write([]byte(senderID))
	h.Write([]byte{0})
	_ = binary.Write(h, binary.BigEndian, signedAtMs) // a hash.Hash write never fails
	h.Write(payload)
	return h.Sum(nil)
}

// holdsNUL reports whether a field could move the canonical form's NUL
// separators: such a tuple may share its digest with another.
func holdsNUL(topic, senderID string) bool {
	return strings.ContainsRune(topic, 0) || strings.ContainsRune(senderID, 0)
}

// TopicSigner signs Wotan topic messages with one ML-DSA key. It is safe
// for concurrent use.
type TopicSigner struct {
	priv   *mlsig.PrivateKey
	pubKey []byte
}

// NewTopicSigner signs with priv (LoadSignerFile reads one from a file). It
// returns nil for a nil key.
func NewTopicSigner(priv *mlsig.PrivateKey) *TopicSigner {
	if priv == nil {
		return nil
	}
	mlsig.NoteKey(priv, mlsig.PurposeTopic)
	return &TopicSigner{priv: priv, pubKey: priv.Public().Bytes()}
}

// PublicKey returns a copy of the signer's packed public key, or nil.
func (ts *TopicSigner) PublicKey() []byte {
	if ts == nil {
		return nil
	}
	return bytes.Clone(ts.pubKey)
}

// Sign signs a topic message now.
func (ts *TopicSigner) Sign(topic, senderID string, payload []byte) (Signed, error) {
	return ts.SignAt(topic, senderID, payload, time.Now())
}

// SignAt signs a topic message as of at.
func (ts *TopicSigner) SignAt(topic, senderID string, payload []byte, at time.Time) (Signed, error) {
	if ts == nil || ts.priv == nil {
		return Signed{}, ErrNoSigner
	}
	if holdsNUL(topic, senderID) {
		return Signed{}, ErrNUL
	}
	ms := at.UnixMilli()
	sig, err := mlsig.Sign(ts.priv, mlsig.PurposeTopic, Canonicalize(topic, senderID, ms, payload), sigContext)
	if err != nil {
		return Signed{}, err
	}
	return Signed{Signature: sig, PublicKey: bytes.Clone(ts.pubKey), Algorithm: ts.priv.Set().Name(), SignedAtUnixMs: ms}, nil
}

// CheckKey is the cheap part of verification: the algorithm is one used
// here, the attached public key is one of trusted, and it is a key of that
// algorithm. With no trusted keys every
// signature is refused (fail closed).
func CheckKey(sg Signed, trusted [][]byte) error {
	err := checkKey(sg, trusted)
	if err != nil {
		mlsig.CountRefused(mlsig.PurposeTopic)
	}
	return err
}

func checkKey(sg Signed, trusted [][]byte) error {
	set, ok := mlsig.ByName(sg.Algorithm)
	if !ok {
		return ErrWrongAlgorithm
	}
	if len(trusted) == 0 {
		return ErrNoTrustedKeys
	}
	if len(sg.PublicKey) == 0 || !slices.ContainsFunc(trusted, func(k []byte) bool { return bytes.Equal(k, sg.PublicKey) }) {
		return ErrUntrustedKey
	}
	if len(sg.PublicKey) != set.PublicKeySize() {
		return ErrWrongAlgorithm
	}
	return nil
}

// VerifySignature checks only the signature over the canonical form, with
// the attached public key, and that the crypto policy accepts the key's
// parameter set today (an ML-DSA-65 one ends: mlsig.ErrPolicy). Call CheckKey
// first: on its own this proves only that the sender holds some key.
func VerifySignature(topic, senderID string, payload []byte, sg Signed) error {
	return verifySignatureAt(topic, senderID, payload, sg, nil, time.Now())
}

func verifySignatureAt(topic, senderID string, payload []byte, sg Signed, policy *cryptopolicy.Policy, now time.Time) error {
	if holdsNUL(topic, senderID) {
		return ErrInvalidSignature
	}
	err := mlsig.VerifyPacked(sg.Algorithm, sg.PublicKey, mlsig.PurposeTopic, Canonicalize(topic, senderID, sg.SignedAtUnixMs, payload), sigContext, sg.Signature, policy, now)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, mlsig.ErrPolicy):
		return fmt.Errorf("signing: %w", err)
	case errors.Is(err, mlsig.ErrAlgorithm):
		return ErrWrongAlgorithm
	}
	// A malformed signature or key is a failed verification, not an
	// internal error: the bytes came from the network.
	return ErrInvalidSignature
}

// VerifyEvent checks a delivered (or about to be published) topic message:
// signed by one of trusted, over exactly this topic, sender, signing time
// and payload. It keeps no state and judges no message's age: replay and
// freshness are Wotan's checks at publish time. The clock is read only for
// the crypto policy's date on ML-DSA-65.
func VerifyEvent(topic, senderID string, payload []byte, sg Signed, trusted [][]byte) error {
	if err := CheckKey(sg, trusted); err != nil {
		return err
	}
	return VerifySignature(topic, senderID, payload, sg)
}

// ValidPublicKey reports whether b is a packed ML-DSA-87 or ML-DSA-65 public
// key, for checking configured trusted keys before they are relied on.
func ValidPublicKey(b []byte) bool {
	_, err := mlsig.ParsePublicKey(b)
	return err == nil
}

// SPDX-License-Identifier: GPL-3.0-or-later

// Package gungnir signs and verifies GungnirSeal payloads (config seals) and
// evidence seals with ML-DSA, through pkg/crypto/mlsig.
//
// No algorithm agility: a seal is verified only as the parameter set its key
// is. New keys are ML-DSA-87; ML-DSA-65 keys and seals work until the crypto
// policy's accept_mldsa65_until (ADR-159).
//
// Hard condition: HSM-grade key storage (this code reads a key file with 0600 perms;
// production must use TPM or sealed equivalent: see ADR-043 §Decision condition #4).
package gungnir

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/cryptopolicy"
)

var (
	ErrNilSeal      = errors.New("gungnir: nil seal")
	ErrNilKey       = errors.New("gungnir: nil public key")
	ErrWrongAlgo    = errors.New("gungnir: wrong algorithm (a seal's algorithm must be its key's: ml-dsa-87, or ml-dsa-65 for an older key)")
	ErrMixedSeal    = errors.New("gungnir: the seal carries another algorithm's digest or signature field")
	ErrSealExpired  = errors.New("gungnir: seal expired")
	ErrPayloadHash  = errors.New("gungnir: payload hash mismatch")
	ErrBadSignature = errors.New("gungnir: signature verification failed (wrong key, altered seal, or a seal written before seal v2: re-sign it)")
)

// GungnirSeal is the ML-DSA signature wrapper for Mjölnir manifests and
// config deltas. Its JSON names are the Go field names. An ML-DSA-65 key
// fills PayloadSha256 and Mldsa65Sig, as it always did; an ML-DSA-87 key
// fills PayloadSha384 and Sig. A seal with fields of both is refused.
type GungnirSeal struct {
	PayloadSha256 []byte `json:",omitempty"` // SHA-256 of the payload (ml-dsa-65)
	Mldsa65Sig    []byte `json:",omitempty"` // ML-DSA-65 signature
	PayloadSha384 []byte `json:",omitempty"` // SHA-384 of the payload (ml-dsa-87)
	Sig           []byte `json:",omitempty"` // ML-DSA-87 signature
	KeyId         string // identifier of signing key
	IssuedAtUnix  int64  // signing timestamp
	ExpiresAtUnix int64  // expiry (forces freshness)
	Algorithm     string // "ml-dsa-87" or "ml-dsa-65": signed, and must be the key's
}

// digest is the payload hash a seal of set carries: SHA-384 for ML-DSA-87,
// SHA-256 for ML-DSA-65.
func digest(set mlsig.ParamSet, payload []byte) []byte {
	if set == mlsig.MLDSA65 {
		h := sha256.Sum256(payload)
		return h[:]
	}
	h := sha512.Sum384(payload)
	return h[:]
}

// fields picks the digest and signature of set's shape out of a seal's four
// fields, and refuses a seal that fills the other shape's: those are outside
// the signature, so anyone could add them.
func fields(set mlsig.ParamSet, sha256, sig65, sha384, sig []byte) (sum, signature []byte, err error) {
	if set == mlsig.MLDSA65 {
		if len(sha384) != 0 || len(sig) != 0 {
			return nil, nil, ErrMixedSeal
		}
		return sha256, sig65, nil
	}
	if len(sha256) != 0 || len(sig65) != 0 {
		return nil, nil, ErrMixedSeal
	}
	return sha384, sig, nil
}

// checkSignature is mlsig.Verify with this package's error for a signature
// that does not verify; a refusal by the crypto policy keeps its own reason.
func checkSignature(pub *mlsig.PublicKey, purpose mlsig.Purpose, msg []byte, ctx string, sig []byte, policy *cryptopolicy.Policy, now time.Time) error {
	err := mlsig.Verify(pub, purpose, msg, ctx, sig, policy, now)
	if err == nil || errors.Is(err, mlsig.ErrPolicy) {
		return err
	}
	return ErrBadSignature
}

// Signer holds an ML-DSA private key and signs payloads.
type Signer struct {
	priv    *mlsig.PrivateKey
	pub     *mlsig.PublicKey
	keyID   string
	purpose mlsig.Purpose // what its config seals are for, in the metrics
}

// GenerateDevKey creates an ephemeral ML-DSA-87 key for tests.
// Production must load from HSM/TPM/sealed storage per ADR-043 #4.
func GenerateDevKey() *mlsig.PrivateKey {
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		panic(err)
	}
	return priv
}

// NewSigner creates a Signer from a private key.
func NewSigner(priv *mlsig.PrivateKey) (*Signer, error) {
	if priv == nil {
		return nil, errors.New("gungnir: nil private key")
	}
	return &Signer{priv: priv, pub: priv.Public(), keyID: "dev-spike", purpose: mlsig.PurposeSeal}, nil
}

// For returns the signer with its config seals counted as made for p
// (cartridges, snapshots). It changes nothing in what is signed: a seal does
// not say what it is for, and evidence seals say it themselves.
func (s *Signer) For(p mlsig.Purpose) *Signer {
	if s == nil {
		return nil
	}
	out := *s
	out.purpose = p
	mlsig.NoteKey(s.priv, p)
	return &out
}

// sealContext is ML-DSA's context string (FIPS 204): it keeps these
// signatures apart from anything else the same key might sign.
const sealContext = "unheaded/gungnir/seal/v2"

// signedMessage is what a seal's signature covers: every field Verify acts
// on, each length-prefixed. The first version signed only the payload hash,
// so expiry, issue time, key ID and algorithm could be edited on a valid
// seal: a stale seal could be made fresh again by rewriting ExpiresAtUnix.
func signedMessage(seal *GungnirSeal) []byte {
	var b bytes.Buffer
	field := func(p []byte) {
		_ = binary.Write(&b, binary.BigEndian, uint32(len(p))) // #nosec G115 -- fields are a hash, a short name and a key id
		b.Write(p)
	}
	field([]byte(seal.Algorithm))
	field([]byte(seal.KeyId))
	_ = binary.Write(&b, binary.BigEndian, seal.IssuedAtUnix)
	_ = binary.Write(&b, binary.BigEndian, seal.ExpiresAtUnix)
	// One of the two is empty (fields), and the algorithm above says which.
	if seal.Algorithm == mlsig.MLDSA65.Name() {
		field(seal.PayloadSha256)
	} else {
		field(seal.PayloadSha384)
	}
	return b.Bytes()
}

// Sign produces a GungnirSeal over the given payload, valid for one hour.
func (s *Signer) Sign(payload []byte) (*GungnirSeal, error) {
	return s.sign(payload, time.Hour)
}

func (s *Signer) sign(payload []byte, ttl time.Duration) (*GungnirSeal, error) {
	set := s.priv.Set()
	now := time.Now().Unix()
	seal := &GungnirSeal{
		KeyId:         s.keyID,
		IssuedAtUnix:  now,
		ExpiresAtUnix: now + int64(ttl/time.Second),
		Algorithm:     set.Name(),
	}
	sum := digest(set, payload)
	if set == mlsig.MLDSA65 {
		seal.PayloadSha256 = sum
	} else {
		seal.PayloadSha384 = sum
	}
	sig, err := mlsig.Sign(s.priv, s.purpose, signedMessage(seal), sealContext)
	if err != nil {
		return nil, err
	}
	if set == mlsig.MLDSA65 {
		seal.Mldsa65Sig = sig
	} else {
		seal.Sig = sig
	}
	return seal, nil
}

// PublicKey returns the signer's public key bytes.
func (s *Signer) PublicKey() []byte {
	return s.pub.Bytes()
}

// Verify checks a seal against a payload: the seal's algorithm is the key's,
// the crypto policy accepts it today, it has not expired, and the signature
// covers this payload and the seal's own fields. as names what the seal is
// for in the metrics (mlsig.PurposeSeal unless said).
func Verify(payload []byte, seal *GungnirSeal, pub *mlsig.PublicKey, as ...mlsig.Purpose) error {
	return verifyAt(payload, seal, pub, nil, time.Now(), as...)
}

func verifyAt(payload []byte, seal *GungnirSeal, pub *mlsig.PublicKey, policy *cryptopolicy.Policy, now time.Time, as ...mlsig.Purpose) error {
	purpose := mlsig.PurposeSeal
	if len(as) > 0 {
		purpose = as[0]
	}
	sig, err := checkSeal(payload, seal, pub, now)
	if err != nil {
		mlsig.CountRefused(purpose)
		return err
	}
	return checkSignature(pub, purpose, signedMessage(seal), sealContext, sig, policy, now)
}

// checkSeal is everything about a seal but its signature, which it returns.
func checkSeal(payload []byte, seal *GungnirSeal, pub *mlsig.PublicKey, now time.Time) ([]byte, error) {
	if seal == nil {
		return nil, ErrNilSeal
	}
	if pub == nil {
		return nil, ErrNilKey
	}
	set := pub.Set()
	if seal.Algorithm != set.Name() {
		return nil, ErrWrongAlgo
	}
	sum, sig, err := fields(set, seal.PayloadSha256, seal.Mldsa65Sig, seal.PayloadSha384, seal.Sig)
	if err != nil {
		return nil, err
	}
	if seal.ExpiresAtUnix < now.Unix() {
		return nil, ErrSealExpired
	}
	if subtle.ConstantTimeCompare(digest(set, payload), sum) != 1 {
		return nil, ErrPayloadHash
	}
	return sig, nil
}

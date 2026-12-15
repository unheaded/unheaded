// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build go1.27

// Package mlsig is where the Kingdom signs and verifies state with ML-DSA
// (FIPS 204), on Go's standard library (ADR-159, S-CNSA-NOW Phase 5).
//
// New keys are ML-DSA-87, CNSA 2.0's parameter set. ML-DSA-65, which signed
// everything before, keeps verifying until the crypto policy's
// accept_mldsa65_until: keys live on hosts and roll when their owner is
// ready, and the date makes "later" finite. ML-DSA-44 has no way in.
//
// A signature's context string separates purposes (a seal is never an
// evidence seal); every caller passes its own.
//
// This file names crypto/mldsa, a go1.27 package, while go.mod says go
// 1.26: the build line gives the file its version (vet checks it).
package mlsig

import (
	"bytes"
	"crypto/mldsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"unheaded/pkg/cryptopolicy"
)

// SeedSize is the size of an ML-DSA private key seed, for every parameter
// set.
const SeedSize = mldsa.PrivateKeySize

// ParamSet is an ML-DSA parameter set the Kingdom uses.
type ParamSet int

const (
	// MLDSA65 signed everything before ADR-159; verified until the policy's
	// date.
	MLDSA65 ParamSet = 65
	// MLDSA87 is what new keys are.
	MLDSA87 ParamSet = 87
)

func (s ParamSet) params() (mldsa.Parameters, bool) {
	switch s {
	case MLDSA65:
		return mldsa.MLDSA65(), true
	case MLDSA87:
		return mldsa.MLDSA87(), true
	}
	return mldsa.Parameters{}, false
}

// Name is the set as files and envelopes write it: "ml-dsa-65", "ml-dsa-87".
func (s ParamSet) Name() string {
	switch s {
	case MLDSA65:
		return "ml-dsa-65"
	case MLDSA87:
		return "ml-dsa-87"
	}
	return fmt.Sprintf("ml-dsa-?(%d)", int(s))
}

// policyName is the set as the crypto policy writes it.
func (s ParamSet) policyName() string {
	switch s {
	case MLDSA65:
		return "ML-DSA-65"
	case MLDSA87:
		return "ML-DSA-87"
	}
	return ""
}

// PublicKeySize is the size of the set's public keys, in bytes.
func (s ParamSet) PublicKeySize() int {
	if p, ok := s.params(); ok {
		return p.PublicKeySize()
	}
	return 0
}

// SignatureSize is the size of the set's signatures, in bytes.
func (s ParamSet) SignatureSize() int {
	if p, ok := s.params(); ok {
		return p.SignatureSize()
	}
	return 0
}

// ByName is the set Name returns name for.
func ByName(name string) (ParamSet, bool) {
	for _, s := range []ParamSet{MLDSA65, MLDSA87} {
		if s.Name() == name {
			return s, true
		}
	}
	return 0, false
}

// PrivateKey is an ML-DSA private key and its parameter set.
type PrivateKey struct {
	set     ParamSet
	key     *mldsa.PrivateKey
	created time.Time // when its file was written; zero if unknown (metrics.go)
}

// PublicKey is an ML-DSA public key and its parameter set.
type PublicKey struct {
	set ParamSet
	key *mldsa.PublicKey
}

// Set is the key's parameter set.
func (k *PrivateKey) Set() ParamSet { return k.set }

// Seed is the 32-byte seed the key is made from: the secret itself.
func (k *PrivateKey) Seed() []byte { return k.key.Bytes() }

// Public is the key's public half.
func (k *PrivateKey) Public() *PublicKey { return &PublicKey{set: k.set, key: k.key.PublicKey()} }

// Set is the key's parameter set.
func (p *PublicKey) Set() ParamSet { return p.set }

// Bytes is the public key's FIPS 204 encoding (1952 or 2592 bytes).
func (p *PublicKey) Bytes() []byte { return p.key.Bytes() }

// NewPrivateKey makes the key of a 32-byte seed in set.
func NewPrivateKey(set ParamSet, seed []byte) (*PrivateKey, error) {
	params, ok := set.params()
	if !ok {
		return nil, fmt.Errorf("mlsig: no parameter set %d", int(set))
	}
	if len(seed) != SeedSize {
		return nil, fmt.Errorf("mlsig: a seed is %d bytes, not %d", SeedSize, len(seed))
	}
	key, err := mldsa.NewPrivateKey(params, seed)
	if err != nil {
		return nil, fmt.Errorf("mlsig: %w", err)
	}
	return &PrivateKey{set: set, key: key}, nil
}

// GenerateKey makes a new random key in set.
func GenerateKey(set ParamSet) (*PrivateKey, error) {
	params, ok := set.params()
	if !ok {
		return nil, fmt.Errorf("mlsig: no parameter set %d", int(set))
	}
	key, err := mldsa.GenerateKey(params)
	if err != nil {
		return nil, fmt.Errorf("mlsig: %w", err)
	}
	return &PrivateKey{set: set, key: key}, nil
}

// ParsePublicKey reads a public key from its FIPS 204 encoding. The length
// tells the parameter set: 1952 bytes is ML-DSA-65, 2592 is ML-DSA-87.
// Anything else, ML-DSA-44's 1312 bytes included, is refused.
func ParsePublicKey(b []byte) (*PublicKey, error) {
	for _, set := range []ParamSet{MLDSA87, MLDSA65} {
		if len(b) != set.PublicKeySize() {
			continue
		}
		params, _ := set.params()
		key, err := mldsa.NewPublicKey(params, b)
		if err != nil {
			return nil, fmt.Errorf("mlsig: %s public key: %w", set.Name(), err)
		}
		return &PublicKey{set: set, key: key}, nil
	}
	return nil, fmt.Errorf("mlsig: %d bytes is not a public key (ML-DSA-87 is %d, ML-DSA-65 is %d)", len(b), MLDSA87.PublicKeySize(), MLDSA65.PublicKeySize())
}

// Sign signs msg under ctx with priv. Signing is hedged (randomized), as
// FIPS 204 recommends: the same message signs differently each time. purpose
// is for the metrics.
func Sign(priv *PrivateKey, purpose Purpose, msg []byte, ctx string) ([]byte, error) {
	if priv == nil || priv.key == nil {
		count(purpose, algNone, opSign, resultError)
		return nil, errors.New("mlsig: no key to sign with")
	}
	sig, err := priv.key.Sign(nil, msg, &mldsa.Options{Context: ctx})
	if err != nil {
		count(purpose, priv.set.Name(), opSign, resultError)
		return nil, fmt.Errorf("mlsig: sign: %w", err)
	}
	count(purpose, priv.set.Name(), opSign, resultOK)
	return sig, nil
}

// ErrPolicy: the key's parameter set is not accepted (any more) by the
// crypto policy, whatever the signature is.
var ErrPolicy = errors.New("mlsig: refused by the crypto policy")

// ErrAlgorithm: a named algorithm is not one used here, or not the key's.
var ErrAlgorithm = errors.New("mlsig: the algorithm is not the key's (ml-dsa-87, or ml-dsa-65 for an older key)")

// Verify checks sig over msg under ctx against pub, and the crypto policy
// at now: an ML-DSA-65 key is accepted through the policy's
// accept_mldsa65_until and refused after it (ErrPolicy). A nil policy is the
// one this process runs under (cryptopolicy.Process). A signature whose
// length is not its key's parameter set's is refused before any arithmetic.
// purpose is for the metrics.
func Verify(pub *PublicKey, purpose Purpose, msg []byte, ctx string, sig []byte, policy *cryptopolicy.Policy, now time.Time) error {
	if pub == nil || pub.key == nil {
		CountRefused(purpose)
		return errors.New("mlsig: no key to verify with")
	}
	if policy == nil {
		policy = cryptopolicy.Process()
	}
	if !policy.MayVerify(pub.set.policyName(), now) {
		count(purpose, pub.set.Name(), opVerify, resultPolicy)
		if pub.set == MLDSA65 {
			return fmt.Errorf("%w: ML-DSA-65 is no longer accepted (accept_mldsa65_until was %s): re-sign with an ML-DSA-87 key", ErrPolicy, policy.Signatures.AcceptMLDSA65Until)
		}
		return fmt.Errorf("%w: %s is not verified here", ErrPolicy, pub.set.Name())
	}
	if len(sig) != pub.set.SignatureSize() {
		count(purpose, pub.set.Name(), opVerify, resultBad)
		return fmt.Errorf("mlsig: a %s signature is %d bytes, not %d", pub.set.Name(), pub.set.SignatureSize(), len(sig))
	}
	if err := mldsa.Verify(pub.key, msg, sig, &mldsa.Options{Context: ctx}); err != nil {
		count(purpose, pub.set.Name(), opVerify, resultBad)
		return fmt.Errorf("mlsig: %s signature does not verify", pub.set.Name())
	}
	count(purpose, pub.set.Name(), opVerify, resultOK)
	return nil
}

// VerifyPacked is Verify for a signature that travels with its algorithm's
// name and its packed public key (a Wotan message, a dictionary delta). The
// name must be the key's own parameter set: ErrAlgorithm otherwise, so no
// message is judged as something its key is not. It does not say whose key it
// is: the caller checks the key against the ones it trusts.
func VerifyPacked(name string, pub []byte, purpose Purpose, msg []byte, ctx string, sig []byte, policy *cryptopolicy.Policy, now time.Time) error {
	set, ok := ByName(name)
	if !ok || len(pub) != set.PublicKeySize() {
		CountRefused(purpose)
		return ErrAlgorithm
	}
	key, err := ParsePublicKey(pub)
	if err != nil {
		CountRefused(purpose)
		return err
	}
	return Verify(key, purpose, msg, ctx, sig, policy, now)
}

// MaxKeyFile bounds a key file read: a PKCS #8 PEM of a seed is under 200
// bytes, a public key 2592.
const MaxKeyFile = 16 << 10

// readKeyFile reads a small file, opened inside its own directory.
func readKeyFile(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxKeyFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxKeyFile {
		return nil, fmt.Errorf("%s is larger than a key file (%d bytes at most)", path, MaxKeyFile)
	}
	return b, nil
}

// MarshalPrivateKeyPEM is priv as PKCS #8 PEM: the form new key files have.
// It names the parameter set, which a bare seed does not.
func MarshalPrivateKeyPEM(priv *PrivateKey) ([]byte, error) {
	if priv == nil || priv.key == nil {
		return nil, errors.New("mlsig: no key")
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv.key)
	if err != nil {
		return nil, fmt.Errorf("mlsig: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParsePrivateKey reads a private key from a key file's bytes. PKCS #8 PEM
// names its own parameter set (ML-DSA-65 or ML-DSA-87). A bare 32-byte
// seed is what unheaded-keygen wrote before ADR-159, always for ML-DSA-65,
// and keeps meaning that.
func ParsePrivateKey(b []byte) (*PrivateKey, error) {
	if len(b) == SeedSize {
		return NewPrivateKey(MLDSA65, b)
	}
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("mlsig: %d bytes are neither a %d-byte seed nor one PKCS #8 PEM key", len(b), SeedSize)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("mlsig: %w", err)
	}
	key, ok := parsed.(*mldsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("mlsig: the file holds a %T, not an ML-DSA key", parsed)
	}
	for _, set := range []ParamSet{MLDSA87, MLDSA65} {
		if params, _ := set.params(); key.PublicKey().Parameters() == params {
			return &PrivateKey{set: set, key: key}, nil
		}
	}
	return nil, fmt.Errorf("mlsig: an %s key: only ML-DSA-65 and ML-DSA-87 are used", key.PublicKey().Parameters())
}

// LoadPrivateKeyFile reads a private key file (see ParsePrivateKey). It
// does not look at the file's mode: a caller that guards a secret key file
// checks that on the open file itself.
func LoadPrivateKeyFile(path string) (*PrivateKey, error) {
	b, err := readKeyFile(path)
	if err != nil {
		return nil, fmt.Errorf("mlsig: %w", err)
	}
	k, err := ParsePrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", err, path)
	}
	return k, nil
}

// LoadPublicKeyFile reads a public key file: the key's FIPS 204 encoding,
// whose length tells the parameter set.
func LoadPublicKeyFile(path string) (*PublicKey, error) {
	b, err := readKeyFile(path)
	if err != nil {
		return nil, fmt.Errorf("mlsig: %w", err)
	}
	pub, err := ParsePublicKey(b)
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", err, path)
	}
	return pub, nil
}

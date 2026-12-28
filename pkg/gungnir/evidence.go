// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package gungnir

// Evidence seals (ADR-105 decision 5): ML-DSA signatures over archival
// evidence such as a Yggdrasil evidence pack's manifest.yaml, its
// image.iso.sha256 line, or one chain-of-custody entry.
//
// Why they do not expire: a pack is verified at quarterly audits, months after
// the build. A config seal (Sign/SignFor) carries an expiry so a stale baseline
// cannot be replayed, and Verify keeps refusing anything past it. Evidence
// answers a different question ("did the build key sign exactly these bytes, for
// this purpose?"), which stays true after the key is retired, so an evidence
// seal has no expiry field at all.
//
// What does end is ML-DSA-65: after the crypto policy's accept_mldsa65_until
// an evidence seal made with a 65 key is refused like any other, whatever
// issue time it carries. That time is the signer's own claim (a detached
// signature makes none), so it cannot show that a 65 signature is older than
// the date. Evidence still needed then is sealed again with an 87 key before
// the date.
//
// Why they cannot be confused with config seals: the signature uses its own
// ML-DSA context ("unheaded/gungnir/evidence/v1", FIPS 204 ctx) over its own
// message layout, and the Purpose is inside the signed message. A config seal
// never verifies as evidence, evidence never verifies as a config seal, and a
// manifest seal never verifies as an iso-sha256 or custody-entry seal.

import (
	"bytes"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/cryptopolicy"
)

// EvidenceFormat is the only accepted EvidenceSeal.Format.
const EvidenceFormat = "gungnir-evidence/v1"

// evidenceContext is the ML-DSA context string for evidence seals. It differs
// from sealContext (config seals) and from Wotan's topic-signature context.
const evidenceContext = "unheaded/gungnir/evidence/v1"

// MaxEvidenceSealBytes bounds an encoded seal (an ML-DSA-87 signature, 4627
// bytes, is about 6.2 KiB of base64; the rest is short fields).
const MaxEvidenceSealBytes = 16 << 10

var (
	// ErrKeyID: the seal's key ID is not the verifying key's, or the signer
	// has no real key ID (the "dev-spike" placeholder).
	ErrKeyID = errors.New("gungnir: evidence seal key id does not match the public key")
	// ErrFormat: the seal is not a gungnir-evidence/v1 envelope.
	ErrFormat = errors.New("gungnir: not a " + EvidenceFormat + " seal")
	// ErrPurpose: the seal was issued for a different purpose, or the purpose
	// is malformed.
	ErrPurpose = errors.New("gungnir: evidence seal purpose mismatch or malformed")
)

// purposeRe: short lowercase tokens such as manifest, iso-sha256, custody-entry.
var purposeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// EvidenceSeal is a non-expiring, domain-separated ML-DSA signature. Its
// JSON field names are part of the evidence-pack format: an ML-DSA-65 key
// fills payload_sha256 and mldsa65_sig, an ML-DSA-87 key payload_sha384 and
// sig, and a seal with fields of both is refused.
type EvidenceSeal struct {
	Format        string `json:"format"`
	Purpose       string `json:"purpose"`
	PayloadSha256 []byte `json:"payload_sha256,omitempty"`
	PayloadSha384 []byte `json:"payload_sha384,omitempty"`
	KeyId         string `json:"key_id"`
	IssuedAtUnix  int64  `json:"issued_at_unix"`
	Algorithm     string `json:"algorithm"`
	Mldsa65Sig    []byte `json:"mldsa65_sig,omitempty"`
	Sig           []byte `json:"sig,omitempty"`
}

// evidenceMessage is what an evidence signature covers: every field the
// verifier acts on, each length-prefixed (same construction as signedMessage).
func evidenceMessage(e *EvidenceSeal) []byte {
	var b bytes.Buffer
	field := func(p []byte) {
		_ = binary.Write(&b, binary.BigEndian, uint32(len(p))) // #nosec G115 -- fields are short names, a key id and a hash
		b.Write(p)
	}
	field([]byte(e.Format))
	field([]byte(e.Purpose))
	field([]byte(e.Algorithm))
	field([]byte(e.KeyId))
	_ = binary.Write(&b, binary.BigEndian, e.IssuedAtUnix)
	if e.Algorithm == mlsig.MLDSA65.Name() {
		field(e.PayloadSha256)
	} else {
		field(e.PayloadSha384)
	}
	return b.Bytes()
}

// SignEvidence seals payload for purpose. The signer must carry a real key ID
// (NewSignerWithID), so a verifier can tell which build key signed it.
func (s *Signer) SignEvidence(payload []byte, purpose string) (*EvidenceSeal, error) {
	return s.signEvidenceAt(payload, purpose, time.Now())
}

func (s *Signer) signEvidenceAt(payload []byte, purpose string, now time.Time) (*EvidenceSeal, error) {
	if s == nil || s.priv == nil || s.pub == nil {
		return nil, errors.New("gungnir: nil signer")
	}
	if !purposeRe.MatchString(purpose) {
		return nil, fmt.Errorf("%w: %q", ErrPurpose, purpose)
	}
	if s.keyID != KeyID(s.pub) {
		return nil, fmt.Errorf("%w: signer key id %q is not KeyID(pub); use NewSignerWithID", ErrKeyID, s.keyID)
	}
	set := s.priv.Set()
	seal := &EvidenceSeal{
		Format:       EvidenceFormat,
		Purpose:      purpose,
		KeyId:        s.keyID,
		IssuedAtUnix: now.Unix(),
		Algorithm:    set.Name(),
	}
	seal.setDigest(set, digest(set, payload))
	sig, err := mlsig.Sign(s.priv, metricPurpose(purpose), evidenceMessage(seal), evidenceContext)
	if err != nil {
		return nil, err
	}
	seal.setSignature(set, sig)
	return seal, nil
}

func (e *EvidenceSeal) setDigest(set mlsig.ParamSet, sum []byte) {
	if set == mlsig.MLDSA65 {
		e.PayloadSha256 = sum
		return
	}
	e.PayloadSha384 = sum
}

func (e *EvidenceSeal) setSignature(set mlsig.ParamSet, sig []byte) {
	if set == mlsig.MLDSA65 {
		e.Mldsa65Sig = sig
		return
	}
	e.Sig = sig
}

// VerifyEvidence checks that seal is pub's evidence signature over payload for
// purpose. The seal's own time is not checked; whether the crypto policy
// still accepts the key's parameter set today is (see the file comment).
func VerifyEvidence(payload []byte, seal *EvidenceSeal, pub *mlsig.PublicKey, purpose string) error {
	return verifyEvidenceAt(payload, seal, pub, purpose, nil, time.Now())
}

func verifyEvidenceAt(payload []byte, seal *EvidenceSeal, pub *mlsig.PublicKey, purpose string, policy *cryptopolicy.Policy, now time.Time) error {
	sig, err := checkEvidence(payload, seal, pub, purpose)
	if err != nil {
		mlsig.CountRefused(metricPurpose(purpose))
		return err
	}
	return checkSignature(pub, metricPurpose(purpose), evidenceMessage(seal), evidenceContext, sig, policy, now)
}

// metricPurposes are the evidence purposes the metrics name on their own;
// every other one is counted as evidence.
var metricPurposes = map[string]mlsig.Purpose{
	"sealed-cask-v1":   mlsig.PurposeCask,
	"runbook-manifest": mlsig.PurposeRunbook,
	"zhen-approval-v2": mlsig.PurposeApproval,
}

func metricPurpose(purpose string) mlsig.Purpose {
	if p, ok := metricPurposes[purpose]; ok {
		return p
	}
	return mlsig.PurposeEvidence
}

// checkEvidence is everything about an evidence seal but its signature, which
// it returns.
func checkEvidence(payload []byte, seal *EvidenceSeal, pub *mlsig.PublicKey, purpose string) ([]byte, error) {
	if seal == nil {
		return nil, ErrNilSeal
	}
	if pub == nil {
		return nil, ErrNilKey
	}
	set := pub.Set()
	if seal.Format != EvidenceFormat {
		return nil, ErrFormat
	}
	if seal.Algorithm != set.Name() {
		return nil, ErrWrongAlgo
	}
	if purpose == "" || seal.Purpose != purpose {
		return nil, fmt.Errorf("%w: seal is for %q, want %q", ErrPurpose, seal.Purpose, purpose)
	}
	if seal.KeyId != KeyID(pub) {
		return nil, fmt.Errorf("%w: seal %q, key %q", ErrKeyID, seal.KeyId, KeyID(pub))
	}
	sum, sig, err := fields(set, seal.PayloadSha256, seal.Mldsa65Sig, seal.PayloadSha384, seal.Sig)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(digest(set, payload), sum) != 1 {
		return nil, ErrPayloadHash
	}
	return sig, nil
}

// SignEvidenceDetached returns only the signature of an evidence seal over
// payload for purpose, for formats that store signature bytes and nothing
// else (a Yggdrasil chain_of_custody entry's hex `signature`). The implied
// seal has IssuedAtUnix 0, KeyId = KeyID(pub) and the key's algorithm: no
// time is claimed, so whatever time matters must be inside the payload.
func (s *Signer) SignEvidenceDetached(payload []byte, purpose string) ([]byte, error) {
	seal, err := s.signEvidenceAt(payload, purpose, time.Unix(0, 0))
	if err != nil {
		return nil, err
	}
	if s.priv.Set() == mlsig.MLDSA65 {
		return seal.Mldsa65Sig, nil
	}
	return seal.Sig, nil
}

// VerifyEvidenceDetached checks a SignEvidenceDetached signature.
func VerifyEvidenceDetached(payload, sig []byte, pub *mlsig.PublicKey, purpose string) error {
	return verifyEvidenceDetachedAt(payload, sig, pub, purpose, nil, time.Now())
}

func verifyEvidenceDetachedAt(payload, sig []byte, pub *mlsig.PublicKey, purpose string, policy *cryptopolicy.Policy, now time.Time) error {
	if pub == nil {
		return ErrNilKey
	}
	set := pub.Set()
	seal := &EvidenceSeal{
		Format:       EvidenceFormat,
		Purpose:      purpose,
		KeyId:        KeyID(pub),
		IssuedAtUnix: 0,
		Algorithm:    set.Name(),
	}
	seal.setDigest(set, digest(set, payload))
	seal.setSignature(set, sig)
	return verifyEvidenceAt(payload, seal, pub, purpose, policy, now)
}

// ParseEvidenceSeal decodes a JSON evidence seal strictly: bounded size, one
// object, no unknown or duplicate fields, no trailing data. A config seal's
// JSON (GungnirSeal field names) is refused here, before any crypto.
func ParseEvidenceSeal(b []byte) (*EvidenceSeal, error) {
	if len(b) == 0 {
		return nil, fmt.Errorf("%w: empty", ErrFormat)
	}
	if len(b) > MaxEvidenceSealBytes {
		return nil, fmt.Errorf("%w: %d bytes exceeds %d", ErrFormat, len(b), MaxEvidenceSealBytes)
	}
	if err := rejectDuplicateKeys(b); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var seal EvidenceSeal
	if err := dec.Decode(&seal); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data after the seal", ErrFormat)
	}
	if seal.Format != EvidenceFormat {
		return nil, ErrFormat
	}
	return &seal, nil
}

// sealFields are the names of EvidenceSeal's fields, as they are written.
var sealFields = map[string]bool{
	"format": true, "purpose": true, "payload_sha256": true, "payload_sha384": true, "key_id": true,
	"issued_at_unix": true, "algorithm": true, "mldsa65_sig": true, "sig": true,
}

// rejectDuplicateKeys refuses a top-level JSON object that names a key twice:
// encoding/json keeps the last one, other parsers keep the first, and a seal
// must mean the same thing to every verifier. A name in other letters
// ("PURPOSE") is refused too: encoding/json takes it for the field.
func rejectDuplicateKeys(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return errors.New("not a JSON object")
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		k, ok := tok.(string)
		if !ok {
			return errors.New("non-string key")
		}
		if !sealFields[k] {
			return fmt.Errorf("unknown field %q", k)
		}
		if seen[k] {
			return fmt.Errorf("duplicate key %q", k)
		}
		seen[k] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return err
		}
	}
	return nil
}

// PublicKeyFromSeed derives the public key from a private key file, with the
// same 0600 check as LoadSeedFile. It generates nothing (ADR-043 #4).
func PublicKeyFromSeed(path string) (*mlsig.PublicKey, error) {
	priv, err := LoadSeedFile(path)
	if err != nil {
		return nil, err
	}
	return priv.Public(), nil
}

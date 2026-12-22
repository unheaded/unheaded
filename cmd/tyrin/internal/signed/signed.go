// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package signed is the envelope Tyrin publishes signed documents in
// (ADR-113 R5): the verdict set a gate reads where it cannot reach the
// service, and the VEX document.
//
// An envelope is one JSON object: the document as a string (payload), and a
// gungnir evidence seal over exactly those bytes (ML-DSA through
// pkg/crypto/mlsig: ML-DSA-87 for a key made now, ML-DSA-65 for an older one
// until the crypto policy's date). The seal does not expire: a file in a
// repository is verified long after it was written, and its age is in the
// document. The seal carries its purpose inside the signature, so a verdict
// set never verifies as a VEX document or as any other evidence.
//
// An envelope opens only as the bytes the signer wrote: the encoding is
// fixed, and a file that differs from it by one byte is refused, whether the
// byte is in the document, the seal or the space between.
package signed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/gungnir"
)

// Format is the only envelope format.
const Format = "tyrin-signed/v1"

// The purposes an envelope is signed for.
const (
	PurposeVerdicts = "tyrin-verdicts-v1" // the verdict set (verdict.Export)
	PurposeVEX      = "tyrin-vex-v1"      // the CycloneDX VEX document
)

// MaxEnvelope bounds an envelope read or written.
const MaxEnvelope = 32 << 20

var (
	// ErrPurpose: not a purpose this package signs for, or not the one asked.
	ErrPurpose = errors.New("signed: purpose mismatch or unknown")
	// ErrFormat: not a tyrin-signed/v1 envelope in the signer's encoding.
	ErrFormat = errors.New("signed: not a " + Format + " envelope")
)

// Envelope is the published object. Purpose repeats the seal's purpose so a
// reader can tell what the file is; the seal's own is the one that is signed.
type Envelope struct {
	Format  string                `json:"format"`
	Purpose string                `json:"purpose"`
	Payload string                `json:"payload"`
	Seal    *gungnir.EvidenceSeal `json:"seal"`
}

// Info is what a verified envelope says of its signature.
type Info struct {
	Purpose   string
	KeyID     string
	Algorithm string
	SignedAt  time.Time // the signer's own claim
}

func known(purpose string) bool { return purpose == PurposeVerdicts || purpose == PurposeVEX }

// encode is the one encoding of an envelope: indented by one space, HTML
// characters left as they are, one newline at the end.
func encode(e Envelope) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(e); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Sign seals payload for purpose and returns the envelope's bytes.
func Sign(s *gungnir.Signer, purpose string, payload []byte) ([]byte, error) {
	if s == nil {
		return nil, errors.New("signed: no signing key")
	}
	if !known(purpose) {
		return nil, fmt.Errorf("%w: %q", ErrPurpose, purpose)
	}
	if !utf8.Valid(payload) {
		return nil, errors.New("signed: the payload is not UTF-8")
	}
	if len(payload) > MaxEnvelope {
		return nil, fmt.Errorf("signed: a payload of %d bytes is over %d", len(payload), MaxEnvelope)
	}
	seal, err := s.SignEvidence(payload, purpose)
	if err != nil {
		return nil, err
	}
	out, err := encode(Envelope{Format: Format, Purpose: purpose, Payload: string(payload), Seal: seal})
	if err != nil {
		return nil, err
	}
	if len(out) > MaxEnvelope {
		return nil, fmt.Errorf("signed: an envelope of %d bytes is over %d", len(out), MaxEnvelope)
	}
	return out, nil
}

// parse decodes an envelope strictly and requires the signer's encoding.
func parse(b []byte) (Envelope, error) {
	var e Envelope
	if len(b) == 0 {
		return e, fmt.Errorf("%w: empty", ErrFormat)
	}
	if len(b) > MaxEnvelope {
		return e, fmt.Errorf("%w: %d bytes is over %d", ErrFormat, len(b), MaxEnvelope)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return Envelope{}, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Envelope{}, fmt.Errorf("%w: data after the envelope", ErrFormat)
	}
	if e.Format != Format || e.Seal == nil {
		return Envelope{}, ErrFormat
	}
	// Whatever decodes to the same envelope without being the same bytes
	// (a duplicate key, another case of a field name, other white space) is
	// not what was written.
	canon, err := encode(e)
	if err != nil || !bytes.Equal(canon, b) {
		return Envelope{}, fmt.Errorf("%w: the bytes are not the signer's encoding (the file was changed)", ErrFormat)
	}
	return e, nil
}

// Purpose is the purpose an envelope names, before any verification: enough
// to choose what to open it as, never to trust it.
func Purpose(b []byte) (string, error) {
	e, err := parse(b)
	if err != nil {
		return "", err
	}
	if !known(e.Purpose) {
		return "", fmt.Errorf("%w: %q", ErrPurpose, e.Purpose)
	}
	return e.Purpose, nil
}

// Open verifies an envelope against pub for purpose and returns the document
// it carries. The crypto policy applies: an ML-DSA-65 key is refused after
// accept_mldsa65_until.
func Open(b []byte, pub *mlsig.PublicKey, purpose string) ([]byte, Info, error) {
	if pub == nil {
		return nil, Info{}, errors.New("signed: no public key to verify with")
	}
	if !known(purpose) {
		return nil, Info{}, fmt.Errorf("%w: %q", ErrPurpose, purpose)
	}
	e, err := parse(b)
	if err != nil {
		return nil, Info{}, err
	}
	if e.Purpose != purpose || e.Seal.Purpose != purpose {
		return nil, Info{}, fmt.Errorf("%w: the envelope is for %q (sealed for %q), want %q", ErrPurpose, e.Purpose, e.Seal.Purpose, purpose)
	}
	payload := []byte(e.Payload)
	if err := gungnir.VerifyEvidence(payload, e.Seal, pub, purpose); err != nil {
		return nil, Info{}, err
	}
	return payload, Info{
		Purpose:   purpose,
		KeyID:     e.Seal.KeyId,
		Algorithm: e.Seal.Algorithm,
		SignedAt:  time.Unix(e.Seal.IssuedAtUnix, 0).UTC(),
	}, nil
}

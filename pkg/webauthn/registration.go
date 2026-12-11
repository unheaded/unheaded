// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"errors"
	"fmt"
)

// Caps of a registration.
const (
	MaxAttestationObject = 4096
	MaxCredentialID      = 1023
)

// ErrAttestation means an attestation object that is not format "none"
// with an empty statement, or that does not parse.
var ErrAttestation = errors.New("webauthn: attestation object refused")

// ParseRegistration reads a registration for rp against the challenge it
// issued: format "none" only, with no statement; the credential comes from
// the attested credential data. UVRequired is set when the key verified its
// user here, so every later assertion must too (ADR-157 Q4: per credential).
func ParseRegistration(rp RelyingParty, challenge, clientDataJSON, attestationObject []byte) (Credential, uint32, error) {
	if err := checkClientData(rp, "webauthn.create", challenge, clientDataJSON); err != nil {
		return Credential{}, 0, err
	}
	if len(attestationObject) > MaxAttestationObject {
		return Credential{}, 0, fmt.Errorf("%w: %d bytes", ErrAttestation, len(attestationObject))
	}
	v, err := Decode(attestationObject)
	if err != nil {
		return Credential{}, 0, fmt.Errorf("%w: %v", ErrAttestation, err)
	}
	if v.Kind != KindMap || len(v.Map) != 3 {
		return Credential{}, 0, fmt.Errorf("%w: not a map of fmt, attStmt and authData", ErrAttestation)
	}
	f, ok1 := v.GetText("fmt")
	st, ok2 := v.GetText("attStmt")
	ad, ok3 := v.GetText("authData")
	if !ok1 || !ok2 || !ok3 || f.Kind != KindText || st.Kind != KindMap || ad.Kind != KindBytes {
		return Credential{}, 0, fmt.Errorf("%w: fields missing or of the wrong type", ErrAttestation)
	}
	if f.Text != "none" || len(st.Map) != 0 {
		return Credential{}, 0, fmt.Errorf("%w: format %q", ErrAttestation, f.Text)
	}
	parsed, err := parseAuthData(rp, ad.Bytes)
	if err != nil {
		return Credential{}, 0, err
	}
	if parsed.flags&FlagUP == 0 {
		return Credential{}, 0, ErrNoUP
	}
	if parsed.flags&FlagAT == 0 {
		return Credential{}, 0, fmt.Errorf("%w: no attested credential data", ErrAttestation)
	}
	_, alg, err := parseCOSEKey(parsed.credKey)
	if err != nil {
		return Credential{}, 0, err
	}
	cred := Credential{
		ID:         append([]byte{}, parsed.credID...),
		COSEKey:    append([]byte{}, parsed.credKey...),
		Alg:        alg,
		UVRequired: parsed.flags&FlagUV != 0,
	}
	return cred, parsed.signCount, nil
}

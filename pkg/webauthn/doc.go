// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package webauthn checks what a security key sends for a login and for its
// enrolment (ADR-157 section 1), on the Go standard library alone: no
// third-party module parses a byte of it.
//
// It verifies an assertion (navigator.credentials.get) against a stored
// credential: the client data's type, challenge, origin and crossOrigin, the
// authenticator data's RP ID hash and flags (user presence always, user
// verification when the credential requires it), and the signature over the
// authenticator data and the client data's hash, with the credential's own
// algorithm. It reads a registration (navigator.credentials.create) with the
// attestation format "none" only. Two algorithms: ES256 (ECDSA P-256 with
// SHA-256) and EdDSA (Ed25519). The signature counter is returned for the
// caller to compare: a counter that goes back is the caller's refusal.
//
// It refuses: attestation of any other format, every other COSE algorithm,
// client data or attestation objects over their caps, and anything its
// bounded CBOR reader (cbor.go) does not accept. It logs nothing; every
// refusal is an error the caller may count.
package webauthn

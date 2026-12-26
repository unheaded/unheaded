// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package auth — JWT authentication. Services verify EdDSA (Ed25519) tokens
// (jwt_eddsa.go, ADR-103); HMAC-SHA256 (HS256) here is for tests only and
// refused unless a test opted in with AllowHS256ForTests.
// No external JWT libraries — stdlib crypto only.

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// hs256Allowed gates HS256 verification. It is false in every binary: a
// shared HMAC key lets anyone who can verify a token also mint one
// (ADR-103 §1). Only tests set it, through AllowHS256ForTests.
var hs256Allowed atomic.Bool

// AllowHS256ForTests turns HS256 verification on for the rest of the
// process. Call it from tests only (a TestMain, or the test itself);
// TestAllowHS256ForTests_OnlyCalledFromTests fails on any non-test caller
// in this module.
func AllowHS256ForTests() { hs256Allowed.Store(true) }

// JWTConfig configures the JWT validator.
type JWTConfig struct {
	// SigningKey is the HMAC-SHA256 shared secret.
	SigningKey []byte
	// Issuer is the expected "iss" claim. Empty = skip check.
	Issuer string
	// Audience is the expected "aud" claim. Empty = skip check.
	Audience string
	// AllowedRoles restricts which roles are accepted. Empty = allow all.
	AllowedRoles []string
	// ClockSkew is the tolerance for exp/nbf validation. Defaults to 5 seconds.
	ClockSkew time.Duration
}

// JWTHeader represents the JOSE header of a JWT.
type JWTHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid,omitempty"`
}

// JWTClaims represents the JWT payload claims.
type JWTClaims struct {
	// Registered claims
	Sub string `json:"sub"`           // Subject
	Iss string `json:"iss,omitempty"` // Issuer
	Aud string `json:"aud,omitempty"` // Audience
	Exp int64  `json:"exp,omitempty"` // Expiration (Unix seconds)
	Iat int64  `json:"iat,omitempty"` // Issued at (Unix seconds)
	Nbf int64  `json:"nbf,omitempty"` // Not before (Unix seconds)

	// Custom claims
	Roles []string          `json:"roles,omitempty"`
	Extra map[string]string `json:"extra,omitempty"`

	// Act names the user a service acts for (RFC 8693 "act"): a BFF's
	// service token carries the logged-in user here (ADR-103 §4).
	Act *Actor `json:"act,omitempty"`

	// Amr names how the user proved who they are (RFC 8176): "pwd", and
	// "hwk" once a security key signed (ADR-157). AuthTime is when (OIDC
	// Core auth_time, Unix seconds).
	Amr      []string `json:"amr,omitempty"`
	AuthTime int64    `json:"auth_time,omitempty"`
}

// MFAEnrol is extra.mfa on a token that may only enrol a security key: its
// user needs one and has too few (ADR-157). It carries no role.
const MFAEnrol = "enrol"

// AssuranceOIDC and AssuranceOAuth are extra.assurance on a token for a
// person who signed in with an adopter's identity provider (ADR-158): a
// signed ID token, or an OAuth-only provider's account API.
const (
	AssuranceOIDC  = "oidc"
	AssuranceOAuth = "oauth"
)

// maxAMR caps a token's amr entries.
const maxAMR = 8

// checkAMR refuses an amr that is long, or holds an entry that is not a
// short lower-case word (the identity joins them with commas).
func checkAMR(amr []string) error {
	if len(amr) > maxAMR {
		return fmt.Errorf("%w: amr has %d entries", ErrUnauthenticated, len(amr))
	}
	for _, m := range amr {
		if m == "" || len(m) > 16 {
			return fmt.Errorf("%w: amr entry of %d bytes", ErrUnauthenticated, len(m))
		}
		for i := 0; i < len(m); i++ {
			if m[i] < 'a' || m[i] > 'z' {
				return fmt.Errorf("%w: amr entry %q", ErrUnauthenticated, m)
			}
		}
	}
	return nil
}

// HasAMR reports whether an identity's token names the method m in amr.
func HasAMR(id *Identity, m string) bool {
	if id == nil {
		return false
	}
	for _, x := range strings.Split(id.Extra["amr"], ",") {
		if x == m {
			return true
		}
	}
	return false
}

// Actor is the RFC 8693 "act" claim: who the token's subject acts for.
type Actor struct {
	Sub string `json:"sub"`
	// Roles and Amr are the user's roles and factors as the front saw them
	// at login (ADR-157; S-KEY-GATE Step 119). Optional: a token without
	// them verifies as before, and a receiver that needs them treats their
	// absence as none.
	Roles []string `json:"roles,omitempty"`
	Amr   []string `json:"amr,omitempty"`
	// AuthTime is when the user logged in, Unix seconds, as the issuer's
	// token said. Optional like the others.
	AuthTime int64 `json:"auth_time,omitempty"`
}

// Validate checks that the claims are valid at the given time with clock skew tolerance.
func (c *JWTClaims) Validate(now time.Time, issuer, audience string, clockSkew time.Duration) error {
	unixNow := now.Unix()
	skewSeconds := int64(clockSkew.Seconds())

	// Check expiration (with clock skew tolerance). A token without exp is
	// refused: it would be valid forever, and a leaked one could never be
	// outlived. Every issuer here sets it (service_token.go).
	if c.Exp == 0 {
		return fmt.Errorf("%w: token has no expiry (exp)", ErrUnauthenticated)
	}
	if unixNow > c.Exp+skewSeconds {
		return ErrTokenExpired
	}

	// Check not-before (with clock skew tolerance)
	if c.Nbf > 0 && unixNow < c.Nbf-skewSeconds {
		return fmt.Errorf("%w: token not yet valid", ErrUnauthenticated)
	}

	// Check issuer
	if issuer != "" && c.Iss != issuer {
		return fmt.Errorf("%w: issuer mismatch: got %q, want %q", ErrUnauthenticated, c.Iss, issuer)
	}

	// Check audience
	if audience != "" && c.Aud != audience {
		return fmt.Errorf("%w: audience mismatch: got %q, want %q", ErrForbidden, c.Aud, audience)
	}

	// Subject is required
	if c.Sub == "" {
		return fmt.Errorf("%w: missing subject", ErrUnauthenticated)
	}

	return nil
}

// NewJWTAuthenticator creates a new JWT authenticator from config.
func NewJWTAuthenticator(cfg JWTConfig) *JWTAuthenticator {
	clockSkew := cfg.ClockSkew
	if clockSkew == 0 {
		clockSkew = 5 * time.Second // Default: 5-second clock skew tolerance
	}
	return &JWTAuthenticator{
		signingKey:   cfg.SigningKey,
		issuer:       cfg.Issuer,
		audience:     cfg.Audience,
		allowedRoles: cfg.AllowedRoles,
		clockSkew:    clockSkew,
		nowFunc:      time.Now,
	}
}

// JWTAuthenticator validates JWT tokens using HMAC-SHA256. Test-only: its
// tokens verify only after AllowHS256ForTests; services use EdDSAVerifier.
type JWTAuthenticator struct {
	signingKey   []byte
	issuer       string
	audience     string
	allowedRoles []string
	clockSkew    time.Duration    // tolerance for exp/nbf validation
	nowFunc      func() time.Time // injectable for testing
}

// Authenticate extracts and validates a JWT from the Authorization: Bearer header.
func (j *JWTAuthenticator) Authenticate(_ context.Context, r *http.Request) (*Identity, error) {
	// 1. Extract token from Authorization header
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return nil, ErrUnauthenticated
	}

	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return nil, fmt.Errorf("%w: invalid Authorization header format", ErrUnauthenticated)
	}

	tokenStr := strings.TrimSpace(parts[1])
	if tokenStr == "" {
		return nil, fmt.Errorf("%w: empty token", ErrUnauthenticated)
	}

	// 2. Parse and verify token
	claims, err := j.parseAndVerify(tokenStr)
	if err != nil {
		return nil, err
	}

	// 3. Validate claims
	now := j.nowFunc()
	if err := claims.Validate(now, j.issuer, j.audience, j.clockSkew); err != nil {
		return nil, err
	}

	// 4. Check role restrictions
	if len(j.allowedRoles) > 0 {
		if !hasAnyRole(claims.Roles, j.allowedRoles) {
			return nil, fmt.Errorf("%w: insufficient role permissions", ErrForbidden)
		}
	}

	// 5. Build identity
	return &Identity{
		Subject: claims.Sub,
		Roles:   claims.Roles,
		Extra:   claims.Extra,
	}, nil
}

// parseAndVerify parses a JWT string and verifies the HMAC-SHA256 signature.
func (j *JWTAuthenticator) parseAndVerify(tokenStr string) (*JWTClaims, error) {
	parts := strings.Split(tokenStr, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("%w: malformed JWT", ErrUnauthenticated)
	}

	headerB64 := parts[0]
	payloadB64 := parts[1]
	signatureB64 := parts[2]

	// Decode and verify header
	headerBytes, err := base64.RawURLEncoding.DecodeString(headerB64)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid header encoding", ErrUnauthenticated)
	}

	var header JWTHeader
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, fmt.Errorf("%w: invalid header JSON", ErrUnauthenticated)
	}

	if header.Alg != "HS256" {
		return nil, fmt.Errorf("%w: unsupported algorithm %q", ErrAlgMismatch, header.Alg)
	}
	if !hs256Allowed.Load() {
		return nil, fmt.Errorf("%w: HS256 is accepted in tests only (ADR-103)", ErrAlgMismatch)
	}
	// With no key, an HMAC anyone can compute would pass. Callers only build
	// a JWTAuthenticator with a key; this fails closed if one ever does not.
	if len(j.signingKey) == 0 {
		return nil, fmt.Errorf("%w: no signing key configured", ErrUnauthenticated)
	}

	// Verify signature
	signingInput := headerB64 + "." + payloadB64
	expectedSig := computeHMACSHA256(j.signingKey, []byte(signingInput))

	// Strict: the unstrict decoder ignores the unused low bits of the last
	// character, so each signature would have several accepted spellings.
	actualSig, err := base64.RawURLEncoding.Strict().DecodeString(signatureB64)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid signature encoding", ErrUnauthenticated)
	}

	if !hmac.Equal(expectedSig, actualSig) {
		return nil, fmt.Errorf("%w: invalid signature", ErrUnauthenticated)
	}

	// Decode payload
	payloadBytes, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid payload encoding", ErrUnauthenticated)
	}

	var claims JWTClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, fmt.Errorf("%w: invalid payload JSON", ErrUnauthenticated)
	}

	return &claims, nil
}

// SignToken creates an HS256-signed JWT from the given claims. Test-only:
// no verifier accepts HS256 outside tests (AllowHS256ForTests). Services
// mint EdDSA tokens with SignEdDSA / ServiceTokenMinter.
func SignToken(signingKey []byte, claims *JWTClaims) (string, error) {
	// Encode header
	header := JWTHeader{Alg: "HS256", Typ: "JWT"}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", fmt.Errorf("marshal header: %w", err)
	}
	headerB64 := base64.RawURLEncoding.EncodeToString(headerJSON)

	// Encode payload
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("marshal claims: %w", err)
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadJSON)

	// Create signature
	signingInput := headerB64 + "." + payloadB64
	signature := computeHMACSHA256(signingKey, []byte(signingInput))
	signatureB64 := base64.RawURLEncoding.EncodeToString(signature)

	return signingInput + "." + signatureB64, nil
}

// computeHMACSHA256 computes HMAC-SHA256 of data with the given key.
func computeHMACSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

// hasAnyRole returns true if any of the identity roles are in the allowed set.
func hasAnyRole(identityRoles, allowedRoles []string) bool {
	for _, ir := range identityRoles {
		for _, ar := range allowedRoles {
			if ir == ar {
				return true
			}
		}
	}
	return false
}

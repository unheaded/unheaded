// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package oidcrp is the Kingdom's OpenID Connect relying party: the issuer
// (cmd/unheaded-auth) signs people in with an adopter's own provider
// (ADR-158, S-FEDERATE Phase 3). Standard library only. Nothing a provider
// sends is believed before every check of ADR-158 section 1 has passed:
// the signature by a key of the provider's JWKS, the algorithm from an
// allowlist checked before any key is looked up, iss byte for byte, aud
// and azp, the times within two minutes, the nonce, the size, at_hash.
package oidcrp

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"time"
)

const (
	// MaxTokenBytes caps a compact ID token (ADR-158: 8 KiB).
	MaxTokenBytes = 8 << 10
	// MaxSkew is the clock skew allowed on exp, iat and nbf.
	MaxSkew = 2 * time.Minute
	// minRSABits refuses short RSA keys.
	minRSABits = 2048
)

// The algorithms a provider may sign with. none and every HS* are refused
// before anything else is read.
const (
	AlgRS256 = "RS256"
	AlgPS256 = "PS256"
	AlgES256 = "ES256"
	AlgEdDSA = "EdDSA"
)

var allowedAlgs = map[string]bool{AlgRS256: true, AlgPS256: true, AlgES256: true, AlgEdDSA: true}

// Errors a token is refused with.
var (
	ErrMalformed = errors.New("oidcrp: malformed token")
	ErrTooLarge  = errors.New("oidcrp: token larger than 8 KiB")
	ErrAlg       = errors.New("oidcrp: algorithm not allowed")
	ErrKey       = errors.New("oidcrp: no usable key")
	ErrSignature = errors.New("oidcrp: bad signature")
	ErrClaims    = errors.New("oidcrp: claims refused")
)

// Header is the JOSE header fields read.
type Header struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ"`
}

// Claims are the ID token claims read. Anything else is ignored.
type Claims struct {
	Iss           string   `json:"iss"`
	Sub           string   `json:"sub"`
	Aud           Audience `json:"aud"`
	Azp           string   `json:"azp"`
	Exp           *int64   `json:"exp"`
	Iat           *int64   `json:"iat"`
	Nbf           *int64   `json:"nbf"`
	Nonce         string   `json:"nonce"`
	AtHash        string   `json:"at_hash"`
	Name          string   `json:"name"`
	Email         string   `json:"email"`
	EmailVerified *bool    `json:"email_verified"`
	Groups        []string `json:"groups"`
	Hd            string   `json:"hd"`
	Tid           string   `json:"tid"`
	// A logout token's (OIDC Back-Channel Logout 1.0).
	Jti    string                     `json:"jti"`
	Sid    string                     `json:"sid"`
	Events map[string]json.RawMessage `json:"events"`
	// rawNonce is set when the token names a nonce at all, even "".
	rawNonce *string
}

// Audience is aud: a string or an array of strings.
type Audience []string

// UnmarshalJSON reads a string or an array of strings.
func (a *Audience) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*a = Audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

// KeyFunc returns the key for kid, or ErrKey. It is called only after the
// algorithm has passed the allowlist.
type KeyFunc func(kid string) (crypto.PublicKey, error)

// Verified is a token whose signature has been checked: its header and
// its claims, not yet validated.
type Verified struct {
	Header Header
	Claims Claims
}

// noDuplicateKeys refuses a JSON object that names a member twice at its
// top level: two parsers may otherwise read two different tokens. So may they
// with a field of into, the struct it is read into next, written in other
// letters ("SUB"): encoding/json takes it for the field, so it is refused too.
// into is nil for an object read by its exact names.
func noDuplicateKeys(raw []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	t, err := dec.Token()
	if err != nil || t != json.Delim('{') {
		return ErrMalformed
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return ErrMalformed
		}
		k, ok := t.(string)
		if !ok || seen[k] {
			return fmt.Errorf("%w: member %q twice", ErrMalformed, k)
		}
		if otherLetters(k, into) {
			return fmt.Errorf("%w: member %q is a field's name in other letters", ErrMalformed, k)
		}
		seen[k] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return ErrMalformed
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return ErrMalformed
	}
	// Text after the object is refused by json.Unmarshal, which every
	// caller runs next; a check of its own here was dead (review F13).
	return nil
}

// otherLetters reports whether k is the JSON name of a field of the struct v
// in all but its letters' case, as encoding/json compares them.
func otherLetters(k string, v any) bool {
	if v == nil {
		return false
	}
	for t, i := reflect.TypeOf(v), 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && k != name && strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func b64(s string) ([]byte, error) { return base64.RawURLEncoding.Strict().DecodeString(s) }

// Verify checks a compact JWS: its size, its header, the algorithm against
// the allowlist (before any key is looked up), the key's type against the
// algorithm, and the signature. It does not validate the claims.
func Verify(token string, keys KeyFunc) (*Verified, error) {
	if len(token) > MaxTokenBytes {
		return nil, ErrTooLarge
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, ErrMalformed
	}
	hraw, err := b64(parts[0])
	if err != nil {
		return nil, ErrMalformed
	}
	if err := noDuplicateKeys(hraw, Header{}); err != nil {
		return nil, err
	}
	var h Header
	if err := json.Unmarshal(hraw, &h); err != nil {
		return nil, ErrMalformed
	}
	if !allowedAlgs[h.Alg] {
		return nil, fmt.Errorf("%w: %q", ErrAlg, h.Alg)
	}
	sig, err := b64(parts[2])
	if err != nil {
		return nil, ErrMalformed
	}
	key, err := keys(h.Kid)
	if err != nil {
		return nil, err
	}
	signed := []byte(parts[0] + "." + parts[1])
	if err := verifySig(h.Alg, key, signed, sig); err != nil {
		return nil, err
	}
	craw, err := b64(parts[1])
	if err != nil {
		return nil, ErrMalformed
	}
	if err := noDuplicateKeys(craw, Claims{}); err != nil {
		return nil, err
	}
	var c Claims
	if err := json.Unmarshal(craw, &c); err != nil {
		return nil, ErrMalformed
	}
	var probe struct {
		Nonce *string `json:"nonce"`
	}
	if json.Unmarshal(craw, &probe) == nil {
		c.rawNonce = probe.Nonce
	}
	return &Verified{Header: h, Claims: c}, nil
}

// verifySig checks sig over signed with key under alg; the key's type must
// be the algorithm's.
func verifySig(alg string, key crypto.PublicKey, signed, sig []byte) error {
	sum := sha256.Sum256(signed)
	switch alg {
	case AlgRS256, AlgPS256:
		k, ok := key.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("%w: %s needs an RSA key", ErrKey, alg)
		}
		if k.N.BitLen() < minRSABits {
			return fmt.Errorf("%w: RSA key of %d bits", ErrKey, k.N.BitLen())
		}
		var err error
		if alg == AlgRS256 {
			err = rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig)
		} else {
			err = rsa.VerifyPSS(k, crypto.SHA256, sum[:], sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: crypto.SHA256})
		}
		if err != nil {
			return ErrSignature
		}
		return nil
	case AlgES256:
		k, ok := key.(*ecdsa.PublicKey)
		if !ok || k.Curve.Params().Name != "P-256" {
			return fmt.Errorf("%w: ES256 needs a P-256 key", ErrKey)
		}
		if len(sig) != 64 {
			return ErrSignature
		}
		r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(k, sum[:], r, s) {
			return ErrSignature
		}
		return nil
	case AlgEdDSA:
		k, ok := key.(ed25519.PublicKey)
		if !ok || len(k) != ed25519.PublicKeySize {
			return fmt.Errorf("%w: EdDSA needs an Ed25519 key", ErrKey)
		}
		if !ed25519.Verify(k, signed, sig) {
			return ErrSignature
		}
		return nil
	}
	return ErrAlg
}

// Expect is what an ID token must say.
type Expect struct {
	Issuer   string
	ClientID string
	Nonce    string
	// AccessToken, when set, is checked against at_hash if the token has
	// one.
	AccessToken string
	Now         time.Time
}

// Validate checks the claims of a verified ID token (ADR-158 section 1).
func (v *Verified) Validate(e Expect) error {
	c := v.Claims
	bad := func(why string) error { return fmt.Errorf("%w: %s", ErrClaims, why) }
	if e.Issuer == "" || e.ClientID == "" || e.Nonce == "" {
		return bad("nothing to compare against")
	}
	if subtle.ConstantTimeCompare([]byte(c.Iss), []byte(e.Issuer)) != 1 {
		return bad("iss is not the provider's")
	}
	if c.Sub == "" || len(c.Sub) > 255 {
		return bad("no usable sub")
	}
	hasAud := false
	for _, a := range c.Aud {
		hasAud = hasAud || a == e.ClientID
	}
	if !hasAud {
		return bad("aud does not name this client")
	}
	if (len(c.Aud) > 1 || c.Azp != "") && c.Azp != e.ClientID {
		return bad("azp is not this client")
	}
	now := e.Now
	if c.Exp == nil || now.After(time.Unix(*c.Exp, 0).Add(MaxSkew)) {
		return bad("expired")
	}
	if c.Iat == nil || time.Unix(*c.Iat, 0).After(now.Add(MaxSkew)) {
		return bad("issued in the future")
	}
	if c.Nbf != nil && time.Unix(*c.Nbf, 0).After(now.Add(MaxSkew)) {
		return bad("not yet valid")
	}
	if subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(e.Nonce)) != 1 {
		return bad("nonce")
	}
	if c.AtHash != "" && e.AccessToken != "" {
		if !atHashMatches(v.Header.Alg, e.AccessToken, c.AtHash) {
			return bad("at_hash")
		}
	}
	return nil
}

// BackChannelLogoutEvent is the events member a logout token must carry.
const BackChannelLogoutEvent = "http://schemas.openid.net/event/backchannel-logout"

// ValidateLogout checks a verified logout token (OIDC Back-Channel Logout
// 1.0 section 2.6): iss byte for byte, aud and azp, iat within the skew and
// not older than maxAge, exp if present, the events claim with the
// back-channel logout member as a JSON object, a sub or a sid, a jti, and
// no nonce at all.
func (v *Verified) ValidateLogout(issuer, clientID string, now time.Time, maxAge time.Duration) error {
	c := v.Claims
	bad := func(why string) error { return fmt.Errorf("%w: logout token: %s", ErrClaims, why) }
	if subtle.ConstantTimeCompare([]byte(c.Iss), []byte(issuer)) != 1 || issuer == "" {
		return bad("iss is not the provider's")
	}
	hasAud := false
	for _, a := range c.Aud {
		hasAud = hasAud || a == clientID
	}
	if !hasAud || clientID == "" {
		return bad("aud does not name this client")
	}
	if (len(c.Aud) > 1 || c.Azp != "") && c.Azp != clientID {
		return bad("azp is not this client")
	}
	if c.Iat == nil || time.Unix(*c.Iat, 0).After(now.Add(MaxSkew)) || time.Unix(*c.Iat, 0).Before(now.Add(-maxAge)) {
		return bad("iat missing, in the future or too old")
	}
	if c.Exp != nil && now.After(time.Unix(*c.Exp, 0).Add(MaxSkew)) {
		return bad("expired")
	}
	if c.rawNonce != nil {
		return bad("a nonce (it is not an ID token)")
	}
	ev, ok := c.Events[BackChannelLogoutEvent]
	if !ok || len(ev) == 0 || ev[0] != '{' {
		return bad("no back-channel logout event")
	}
	if c.Sub == "" && c.Sid == "" {
		return bad("neither sub nor sid")
	}
	if c.Jti == "" || len(c.Jti) > 255 {
		return bad("no jti")
	}
	return nil
}

// atHashMatches: the left half of the access token's hash, base64url
// (OIDC Core 3.1.3.6): SHA-256 for the *256 algorithms, SHA-512 for EdDSA
// with Ed25519.
func atHashMatches(alg, accessToken, atHash string) bool {
	return subtle.ConstantTimeCompare([]byte(AtHashFor(alg, accessToken)), []byte(atHash)) == 1
}

// AtHashFor is the at_hash of accessToken for a token signed with alg.
func AtHashFor(alg, accessToken string) string {
	var h []byte
	if alg == AlgEdDSA {
		s := sha512.Sum512([]byte(accessToken))
		h = s[:32]
	} else {
		s := sha256.Sum256([]byte(accessToken))
		h = s[:16]
	}
	return base64.RawURLEncoding.EncodeToString(h)
}

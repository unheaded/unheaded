// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"math/big"
	"sync"
	"time"
)

// A provider's signing keys (ADR-158 "A JWKS flood"): cached for an
// hour, so a key the provider took away stops working; an unknown kid
// refetches at most once a minute; at most 32 keys and 64 KiB; RSA of
// 2048 bits or more, EC P-256 and OKP Ed25519 only. Keys for encryption
// (use "enc") and keys of any other type are left out.

const (
	maxJWKSBytes   = 64 << 10
	maxJWKSKeys    = 32
	jwksTTL        = time.Hour
	refetchEvery   = time.Minute
	maxRSAExponent = 1<<31 - 1
)

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// ParseJWKS reads a key set: the usable signing keys by kid.
func ParseJWKS(raw []byte) (map[string]crypto.PublicKey, error) {
	if len(raw) > maxJWKSBytes {
		return nil, fmt.Errorf("oidcrp: JWKS larger than %d bytes", maxJWKSBytes)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, fmt.Errorf("oidcrp: JWKS: %w", err)
	}
	if len(set.Keys) > maxJWKSKeys {
		return nil, fmt.Errorf("oidcrp: JWKS holds %d keys, more than %d", len(set.Keys), maxJWKSKeys)
	}
	out := map[string]crypto.PublicKey{}
	for _, rk := range set.Keys {
		var k jwk
		if err := json.Unmarshal(rk, &k); err != nil {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		pub, err := k.public()
		if err != nil {
			continue
		}
		if _, dup := out[k.Kid]; dup {
			// Two keys under one kid: neither is believed.
			out[k.Kid] = nil
			continue
		}
		out[k.Kid] = pub
	}
	for kid, k := range out {
		if k == nil {
			delete(out, kid)
		}
	}
	return out, nil
}

func (k jwk) public() (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		n, err1 := b64(k.N)
		e, err2 := b64(k.E)
		if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
			return nil, fmt.Errorf("oidcrp: RSA key %q", k.Kid)
		}
		ei := new(big.Int).SetBytes(e)
		if !ei.IsInt64() || ei.Int64() < 3 || ei.Int64() > maxRSAExponent || ei.Bit(0) == 0 {
			return nil, fmt.Errorf("oidcrp: RSA key %q exponent", k.Kid)
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(ei.Int64())}
		if pub.N.BitLen() < minRSABits || pub.N.BitLen() > 8192 {
			return nil, fmt.Errorf("oidcrp: RSA key %q of %d bits", k.Kid, pub.N.BitLen())
		}
		return pub, nil
	case "EC":
		if k.Crv != "P-256" {
			return nil, fmt.Errorf("oidcrp: EC key %q on %q", k.Kid, k.Crv)
		}
		x, err1 := b64(k.X)
		y, err2 := b64(k.Y)
		if err1 != nil || err2 != nil || len(x) != 32 || len(y) != 32 {
			return nil, fmt.Errorf("oidcrp: EC key %q", k.Kid)
		}
		// The uncompressed point, parsed by crypto/ecdh's rules through
		// ecdsa.ParseUncompressedPublicKey: a point off the curve is refused.
		pt := append([]byte{4}, append(x, y...)...)
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pt)
		if err != nil {
			return nil, fmt.Errorf("oidcrp: EC key %q: %w", k.Kid, err)
		}
		return pub, nil
	case "OKP":
		if k.Crv != "Ed25519" {
			return nil, fmt.Errorf("oidcrp: OKP key %q on %q", k.Kid, k.Crv)
		}
		x, err := b64(k.X)
		if err != nil || len(x) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("oidcrp: Ed25519 key %q", k.Kid)
		}
		return ed25519.PublicKey(x), nil
	}
	return nil, fmt.Errorf("oidcrp: key type %q", k.Kty)
}

// keyCache holds one provider's keys.
type keyCache struct {
	url   string
	fetch func(ctx context.Context, url string, limit int64) ([]byte, error)
	now   func() time.Time

	mu      sync.Mutex
	keys    map[string]crypto.PublicKey
	fetched time.Time // the last fetch attempt, good or not
	good    time.Time // when keys were fetched
}

// key returns kid's key, refetching the set when it is an hour old or kid is
// unknown, at most once a minute. A set that cannot be refetched is kept: a
// provider that does not answer locks nobody out.
func (c *keyCache) key(ctx context.Context, kid string) (crypto.PublicKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, ok := c.keys[kid]
	if ok && c.now().Sub(c.good) < jwksTTL {
		return held, nil
	}
	if !c.fetched.IsZero() && c.now().Sub(c.fetched) < refetchEvery {
		if ok {
			return held, nil
		}
		return nil, fmt.Errorf("%w: kid %q unknown (refetched less than a minute ago)", ErrKey, kid)
	}
	c.fetched = c.now()
	raw, err := c.fetch(ctx, c.url, maxJWKSBytes)
	if err != nil {
		if ok {
			return held, nil
		}
		return nil, fmt.Errorf("%w: JWKS: %v", ErrKey, err)
	}
	keys, err := ParseJWKS(raw)
	if err != nil {
		if ok {
			return held, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrKey, err)
	}
	c.keys, c.good = keys, c.now()
	if k, ok := c.keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("%w: kid %q not in the provider's JWKS", ErrKey, kid)
}

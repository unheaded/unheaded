// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package webauthntest is a software security key for tests: it registers
// and asserts as a browser and an authenticator together would, with every
// field under the test's control so each check of pkg/webauthn can be made
// to fail on its own. Never use it outside tests.
package webauthntest

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
)

// COSE algorithm identifiers.
const (
	ES256 = -7
	EdDSA = -8
)

// Authenticator flags.
const (
	FlagUP = 0x01
	FlagUV = 0x04
	FlagAT = 0x40
	FlagED = 0x80
)

// Authenticator is one software key. Every exported field may be changed
// between calls to make the next output wrong in one way.
type Authenticator struct {
	Alg    int
	RPID   string
	Origin string
	CredID []byte
	Count  uint32
	UV     bool // set the user-verified flag
	UP     bool // set the user-present flag (true from New)

	// Overrides for the next outputs; zero values change nothing.
	Type        string // client data type
	CrossOrigin *bool
	ExtraClient map[string]any // more client data fields
	Extensions  []byte         // CBOR map appended to the authenticator data, with the ED flag
	Trailing    []byte         // bytes after everything in the authenticator data

	ec *ecdsa.PrivateKey
	ed ed25519.PrivateKey
}

// New makes a key for rpID and origin.
func New(alg int, rpID, origin string) *Authenticator {
	a := &Authenticator{Alg: alg, RPID: rpID, Origin: origin, UP: true, CredID: make([]byte, 32)}
	if _, err := rand.Read(a.CredID); err != nil {
		panic(err)
	}
	switch alg {
	case ES256:
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			panic(err)
		}
		a.ec = k
	case EdDSA:
		_, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			panic(err)
		}
		a.ed = k
	default:
		panic(fmt.Sprintf("webauthntest: algorithm %d", alg))
	}
	return a
}

// COSEKey is the key's public half as a COSE_Key map.
func (a *Authenticator) COSEKey() []byte {
	if a.ec != nil {
		pub, err := a.ec.PublicKey.Bytes() // 0x04 || x || y
		if err != nil {
			panic(err)
		}
		return Map(Int(1), Int(2), Int(3), Int(ES256), Int(-1), Int(1), Int(-2), Bytes(pub[1:33]), Int(-3), Bytes(pub[33:65]))
	}
	return Map(Int(1), Int(1), Int(3), Int(EdDSA), Int(-1), Int(6), Int(-2), Bytes(a.ed.Public().(ed25519.PublicKey)))
}

// ClientData is the client data JSON for typ and challenge.
func (a *Authenticator) ClientData(typ string, challenge []byte) []byte {
	if a.Type != "" {
		typ = a.Type
	}
	m := map[string]any{"type": typ, "challenge": base64.RawURLEncoding.EncodeToString(challenge), "origin": a.Origin}
	if a.CrossOrigin != nil {
		m["crossOrigin"] = *a.CrossOrigin
	}
	for k, v := range a.ExtraClient {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

// AuthData is authenticator data with the given flags; attested adds the
// credential.
func (a *Authenticator) AuthData(attested bool) []byte {
	rp := sha256.Sum256([]byte(a.RPID))
	var flags byte
	if a.UP {
		flags |= FlagUP
	}
	if a.UV {
		flags |= FlagUV
	}
	if attested {
		flags |= FlagAT
	}
	if a.Extensions != nil {
		flags |= FlagED
	}
	out := append([]byte{}, rp[:]...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, a.Count)
	if attested {
		out = append(out, make([]byte, 16)...) // AAGUID, zero: no attestation
		n := len(a.CredID)
		if n > math.MaxUint16 {
			panic("webauthntest: a credential ID longer than its 16-bit length field")
		}
		out = binary.BigEndian.AppendUint16(out, uint16(n))
		out = append(out, a.CredID...)
		out = append(out, a.COSEKey()...)
	}
	out = append(out, a.Extensions...)
	return append(out, a.Trailing...)
}

// Sign signs authData || SHA-256(clientData) with the key.
func (a *Authenticator) Sign(authData, clientData []byte) []byte {
	h := sha256.Sum256(clientData)
	msg := append(append([]byte{}, authData...), h[:]...)
	if a.ec != nil {
		d := sha256.Sum256(msg)
		sig, err := ecdsa.SignASN1(rand.Reader, a.ec, d[:])
		if err != nil {
			panic(err)
		}
		return sig
	}
	return ed25519.Sign(a.ed, msg)
}

// Register answers navigator.credentials.create: the client data and an
// attestation object of format "none".
func (a *Authenticator) Register(challenge []byte) (clientData, attestationObject []byte) {
	clientData = a.ClientData("webauthn.create", challenge)
	attestationObject = Map(Text("fmt"), Text("none"), Text("attStmt"), Map(), Text("authData"), Bytes(a.AuthData(true)))
	return clientData, attestationObject
}

// Assert answers navigator.credentials.get; the counter goes up first.
func (a *Authenticator) Assert(challenge []byte) (clientData, authData, sig []byte) {
	a.Count++
	clientData = a.ClientData("webauthn.get", challenge)
	authData = a.AuthData(false)
	return clientData, authData, a.Sign(authData, clientData)
}

// A small CBOR writer, shortest form, for building what an authenticator
// sends (and what a test wants to break).

func head(major byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n <= 0xff:
		return []byte{major<<5 | 24, byte(n)}
	case n <= 0xffff:
		return binary.BigEndian.AppendUint16([]byte{major<<5 | 25}, uint16(n))
	case n <= 0xffffffff:
		return binary.BigEndian.AppendUint32([]byte{major<<5 | 26}, uint32(n))
	}
	return binary.BigEndian.AppendUint64([]byte{major<<5 | 27}, n)
}

// Int is a CBOR integer.
func Int(v int64) []byte {
	if v >= 0 {
		return head(0, uint64(v))
	}
	return head(1, uint64(-1-v))
}

// Bytes is a CBOR byte string.
func Bytes(b []byte) []byte { return append(head(2, uint64(len(b))), b...) }

// Text is a CBOR text string.
func Text(s string) []byte { return append(head(3, uint64(len(s))), s...) }

// Map is a CBOR map of the given keys and values, in order.
func Map(kv ...[]byte) []byte {
	if len(kv)%2 != 0 {
		panic("webauthntest: Map needs key and value pairs")
	}
	out := head(5, uint64(len(kv)/2))
	for _, x := range kv {
		out = append(out, x...)
	}
	return out
}

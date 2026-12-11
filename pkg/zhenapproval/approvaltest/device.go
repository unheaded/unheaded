// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package approvaltest is a security key in software, for tests.
package approvaltest

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"math/big"
	"testing"

	"golang.org/x/crypto/ssh"
)

// FIDO2 flags of an assertion.
const (
	Touch = 0x01
	PIN   = 0x04
)

// Device makes what `ssh-keygen -Y sign` makes with an sk key.
type Device struct {
	t           testing.TB
	Type        string
	Application string
	Public      ssh.PublicKey
	ed          ed25519.PrivateKey
	ec          *ecdsa.PrivateKey
}

// New makes a device key: "sk-ssh-ed25519@openssh.com" or
// "sk-ecdsa-sha2-nistp256@openssh.com".
func New(t testing.TB, keyType, application string) *Device {
	t.Helper()
	d := &Device{t: t, Type: keyType, Application: application}
	var blob []byte
	switch keyType {
	case ssh.KeyAlgoSKED25519:
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		d.ed = priv
		blob = ssh.Marshal(struct {
			T string
			K []byte
			A string
		}{keyType, pub, application})
	case ssh.KeyAlgoSKECDSA256:
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		d.ec = priv
		pk, err := priv.PublicKey.ECDH()
		if err != nil {
			t.Fatal(err)
		}
		blob = ssh.Marshal(struct {
			T, C string
			K    []byte
			A    string
		}{keyType, "nistp256", pk.Bytes(), application})
	default:
		t.Fatalf("approvaltest: %s", keyType)
	}
	pub, err := ssh.ParsePublicKey(blob)
	if err != nil {
		t.Fatal(err)
	}
	d.Public = pub
	return d
}

// Opts bends a signature. The zero value of a field is the honest one.
type Opts struct {
	Namespace, Reserved, Hash string
	Flags                     byte
	Version                   uint32
	Key                       ssh.PublicKey // the key the blob names
	Trailing                  []byte
}

// Sign signs message as ssh-keygen does in namespace, with flags.
func (d *Device) Sign(message []byte, namespace string, flags byte) []byte {
	return d.SignWith(message, Opts{Namespace: namespace, Flags: flags})
}

// SignWith is Sign with deviations.
func (d *Device) SignWith(message []byte, o Opts) []byte {
	d.t.Helper()
	if o.Hash == "" {
		o.Hash = "sha512"
	}
	if o.Version == 0 {
		o.Version = 1
	}
	if o.Key == nil {
		o.Key = d.Public
	}
	var sum []byte
	if o.Hash == "sha256" {
		h := sha256.Sum256(message)
		sum = h[:]
	} else {
		h := sha512.Sum512(message)
		sum = h[:]
	}
	signed := append([]byte("SSHSIG"), ssh.Marshal(struct {
		N, R, H string
		S       []byte
	}{o.Namespace, o.Reserved, o.Hash, sum})...)
	app, dg := sha256.Sum256([]byte(d.Application)), sha256.Sum256(signed)
	m := append(append(append([]byte{}, app[:]...), o.Flags, 0, 0, 0, 9), dg[:]...)
	var raw []byte
	if d.ed != nil {
		raw = ed25519.Sign(d.ed, m)
	} else {
		h := sha256.Sum256(m)
		r, s, err := ecdsa.Sign(rand.Reader, d.ec, h[:])
		if err != nil {
			d.t.Fatal(err)
		}
		raw = ssh.Marshal(struct{ R, S *big.Int }{r, s})
	}
	sig := append(ssh.Marshal(struct {
		F string
		B []byte
	}{d.Type, raw}), o.Flags, 0, 0, 0, 9)
	out := binary.BigEndian.AppendUint32([]byte("SSHSIG"), o.Version)
	out = append(out, ssh.Marshal(struct {
		K       []byte
		N, R, H string
		S       []byte
	}{o.Key.Marshal(), o.Namespace, o.Reserved, o.Hash, sig})...)
	return append(out, o.Trailing...)
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build go1.27

package auditstream

import (
	"crypto"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"slices"
)

// crypto/mldsa and tls.MLKEM1024 are go1.27 names and go.mod says go 1.26: vet reads the file's
// version from its build line, so what names them is here alone (as in pkg/tls).

func newSigner() (crypto.Signer, error) { return mldsa.GenerateKey(mldsa.MLDSA87()) }

// is87 reports whether pub is an ML-DSA-87 key, the one kind this link takes.
func is87(pub crypto.PublicKey) bool {
	k, ok := pub.(*mldsa.PublicKey)
	return ok && k.Parameters() == mldsa.MLDSA87()
}

func signText(key crypto.Signer, text []byte) ([]byte, error) {
	return key.Sign(rand.Reader, text, crypto.Hash(0))
}

func verifyText(pub crypto.PublicKey, text, sig []byte) error {
	k, ok := pub.(*mldsa.PublicKey)
	if !ok {
		return errors.New("no ML-DSA key")
	}
	return mldsa.Verify(k, text, sig, nil)
}

// groups are ADR-159's for a link both of whose ends are ours.
var groups = []tls.CurveID{tls.SecP384r1MLKEM1024, tls.MLKEM1024}

// config is the link's TLS: 1.3, ML-KEM-1024, AES-256, the own certificate, and
// a check that the peer shows one of peers and nothing else.
func (k *Key) config(peers []*Cert) *tls.Config {
	return &tls.Config{ // tls-unobserved: stricter than ApplyStrict (own keys, no CA), and the receiver serves no metrics
		MinVersion:             tls.VersionTLS13,
		CurvePreferences:       []tls.CurveID{tls.SecP384r1MLKEM1024, tls.MLKEM1024},
		Certificates:           []tls.Certificate{{Certificate: [][]byte{k.cert.x.Raw}, PrivateKey: k.signer, Leaf: k.cert.x}},
		SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if cs.CipherSuite != tls.TLS_AES_256_GCM_SHA384 {
				return fmt.Errorf("the link takes AES-256 only, not %s", tls.CipherSuiteName(cs.CipherSuite))
			}
			if !slices.Contains(groups, cs.CurveID) {
				return fmt.Errorf("the link takes ML-KEM-1024 only, not %s", cs.CurveID)
			}
			if Peer(cs, peers) < 0 {
				return errors.New("not a certificate this end holds")
			}
			return nil
		},
	}
}

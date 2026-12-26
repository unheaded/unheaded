// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build go1.27

package auditstream

import (
	"crypto"
	"crypto/mldsa"
	"crypto/rand"
	"errors"
)

// crypto/mldsa is a go1.27 name and go.mod says go 1.26: vet reads the file's
// version from its build line, so what names it is here alone (as in pkg/tls).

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

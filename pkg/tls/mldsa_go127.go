// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build go1.27

package tls

import (
	"crypto"
	"crypto/mldsa"
)

// newMLDSA87 makes an ML-DSA-87 key (FIPS 204) on the standard library.
// It is alone in this file because crypto/mldsa is a go1.27 name and
// go.mod says go 1.26: vet reads the file's version from its build line.
// Everything else reaches such a key as a crypto.Signer.
func newMLDSA87() (crypto.Signer, error) {
	return mldsa.GenerateKey(mldsa.MLDSA87())
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package mlsigtest makes signing keys for tests: ML-DSA-87, the kind new
// keys are. A test that needs an ML-DSA-65 key says so with
// mlsig.GenerateKey(mlsig.MLDSA65) and passes a time before the crypto
// policy's accept_mldsa65_until, or it starts failing the day after.
package mlsigtest

import (
	"bytes"
	"os"
	"testing"

	"unheaded/pkg/crypto/mlsig"
)

// NewKey makes a random key.
func NewKey(t testing.TB) *mlsig.PrivateKey {
	t.Helper()
	k, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// SeedKey makes the key whose seed is b repeated: the same one every time.
func SeedKey(t testing.TB, b byte) *mlsig.PrivateKey {
	t.Helper()
	k, err := mlsig.NewPrivateKey(mlsig.MLDSA87, bytes.Repeat([]byte{b}, mlsig.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// WriteKey writes k to path as unheaded-keygen would (PKCS #8 PEM), with
// exactly mode.
func WriteKey(t testing.TB, path string, k *mlsig.PrivateKey, mode os.FileMode) {
	t.Helper()
	b, err := mlsig.MarshalPrivateKeyPEM(k)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

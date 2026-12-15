// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package encryption provides cryptographic operations for the Crystal Grotto.
package encryption

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha3"
	"crypto/sha512"
	"errors"
	"fmt"

	"golang.org/x/crypto/chacha20poly1305"
)

// Encryptor is the interface for encryption/decryption operations.
type Encryptor interface {
	// Encrypt encrypts plaintext data.
	Encrypt(plaintext []byte) ([]byte, error)

	// Decrypt decrypts ciphertext data.
	Decrypt(ciphertext []byte) ([]byte, error)
}

// SimpleEncryptor seals values with AES-256-GCM, each under a key derived
// for it (v2.go), and still opens what its first version sealed with
// XChaCha20-Poly1305. Its only callers are the tests of the secrets manager
// and the file store: no binary stores a value with it yet.
type SimpleEncryptor struct {
	master []byte // version 2: the key values' keys are derived from
	key1   []byte // version 1: the key itself
}

// NewSimpleEncryptor creates a new simple encryptor with the given key.
// The key must be 32 bytes.
func NewSimpleEncryptor(key []byte) (*SimpleEncryptor, error) {
	if len(key) != 32 {
		return nil, errors.New("key must be 32 bytes")
	}

	keyCopy := make([]byte, 32)
	copy(keyCopy, key)

	return &SimpleEncryptor{master: keyCopy, key1: keyCopy}, nil
}

// NewSimpleEncryptorFromPassword creates an encryptor from a password.
func NewSimpleEncryptorFromPassword(password string, salt []byte) (*SimpleEncryptor, error) {
	if len(salt) == 0 {
		salt = []byte("unheaded-crystal-grotto")
	}

	// Version 1 derived its key with HKDF-SHA3-256; version 2 derives its
	// master key with HKDF-SHA-384.
	key1, err := hkdf.Key(sha3.New256, []byte(password), salt, "encryption-key", 32)
	if err != nil {
		return nil, err
	}
	master, err := hkdf.Key(sha512.New384, []byte(password), salt, "unheaded/secrets/v2/password", 32)
	if err != nil {
		return nil, err
	}

	return &SimpleEncryptor{master: master, key1: key1}, nil
}

// Encrypt encrypts plaintext data.
func (e *SimpleEncryptor) Encrypt(plaintext []byte) ([]byte, error) {
	return sealValue(e.master, plaintext)
}

// Decrypt decrypts ciphertext data of version 2 or, without a header,
// version 1.
func (e *SimpleEncryptor) Decrypt(ciphertext []byte) ([]byte, error) {
	if bytes.HasPrefix(ciphertext, []byte(magic)) {
		return openValue(e.master, ciphertext)
	}
	if len(ciphertext) < chacha20poly1305.NonceSizeX {
		return nil, errors.New("ciphertext too short")
	}

	aead, err := chacha20poly1305.NewX(e.key1)
	if err != nil {
		return nil, err
	}

	nonce := ciphertext[:chacha20poly1305.NonceSizeX]
	ct := ciphertext[chacha20poly1305.NonceSizeX:]

	plaintext, err := aead.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt: %w", err)
	}

	return plaintext, nil
}

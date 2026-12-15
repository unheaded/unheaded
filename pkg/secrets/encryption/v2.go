// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package encryption

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha512"
	"errors"
	"fmt"
)

// Version 2 of both stored forms (ADR-159): AES-256-GCM, each value under a
// key of its own, HKDF-SHA-384 over the master key and a random 32-byte salt
// stored beside it. GCM's nonce is 96 bits, too short to be drawn at random
// many times under one key; here no key seals two values.
//
// A value sealed by a SimpleEncryptor is
//
//	"unhd-enc" || version (1 octet) || salt (32) || nonce (12) || ciphertext and tag
//
// with everything before the nonce authenticated. Version 1 had no header
// (it began with its random 24-byte nonce), so a value without the magic is
// version 1; one that has it by chance is a 1 in 2^64 event. Version 1 is
// read and never written.
const (
	magic        = "unhd-enc"
	version2     = 2
	saltSize     = 32
	gcmNonceSize = 12

	infoValue = "unheaded/secrets/v2/value"
	infoDEK   = "unheaded/secrets/v2/dek"
)

// ErrVersion refuses a value of a version this code does not know: it is
// never guessed at.
var ErrVersion = errors.New("encryption: unknown version of a stored value")

var errOpen = errors.New("encryption: the value does not open (another key, or changed)")

// valueKey derives the AES-256 key of one value.
func valueKey(master, salt []byte, info string) ([]byte, error) {
	if len(master) != 32 {
		return nil, fmt.Errorf("encryption: the key is %d bytes, not 32", len(master))
	}
	return hkdf.Key(sha512.New384, master, salt, info, 32)
}

func gcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// sealGCM seals plaintext under key: nonce || ciphertext and tag.
func sealGCM(key, plaintext, aad []byte) ([]byte, error) {
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcmNonceSize, gcmNonceSize+len(plaintext)+aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plaintext, aad), nil
}

// openGCM opens what sealGCM made.
func openGCM(key, sealed, aad []byte) ([]byte, error) {
	if len(sealed) < gcmNonceSize {
		return nil, errOpen
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, sealed[:gcmNonceSize], sealed[gcmNonceSize:], aad)
	if err != nil {
		return nil, errOpen
	}
	return plaintext, nil
}

func randomSalt() ([]byte, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("encryption: salt: %w", err)
	}
	return salt, nil
}

// sealValue is a SimpleEncryptor's version 2.
func sealValue(master, plaintext []byte) ([]byte, error) {
	salt, err := randomSalt()
	if err != nil {
		return nil, err
	}
	key, err := valueKey(master, salt, infoValue)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	header := append(append([]byte(magic), version2), salt...)
	sealed, err := sealGCM(key, plaintext, header)
	if err != nil {
		return nil, err
	}
	return append(header, sealed...), nil
}

// openValue opens what follows the magic of a value sealed by sealValue.
func openValue(master, value []byte) ([]byte, error) {
	if len(value) <= len(magic) {
		return nil, errOpen
	}
	if v := value[len(magic)]; v != version2 {
		return nil, fmt.Errorf("%w: %d", ErrVersion, v)
	}
	end := len(magic) + 1 + saltSize
	if len(value) < end {
		return nil, errOpen
	}
	key, err := valueKey(master, value[len(magic)+1:end], infoValue)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return openGCM(key, value[end:], value[:end])
}

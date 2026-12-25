// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
)

// The canary is a uhk_ key that opens nothing: the web persona plants it,
// and every Unheaded service refuses it like any bad key and reports its use
// (ADR-154, AUTH_CANARY_FILE in pkg/auth). It is made on the host at first
// start and never leaves it but through the planted file; the repository
// holds no canary.
const (
	canaryPrefix  = "uhk_"
	canaryBodyLen = 43 // base64url of 32 bytes, no padding
)

func canaryShape(s string) bool {
	if len(s) != len(canaryPrefix)+canaryBodyLen || !strings.HasPrefix(s, canaryPrefix) {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s[len(canaryPrefix):])
	return err == nil && len(raw) == 32
}

// loadCanary reads dir/canary.key, or makes it, and (re)writes
// dir/canary.sha256 (0600; root copies it): the hash a host adds to the
// auth layer's canary file. Both are names in the state directory, reached
// through its os.Root (openStateDir says why); loadKeys has made it.
func loadCanary(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	key, err := writeCanaryFiles(root)
	if err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	return key, nil
}

func writeCanaryFiles(root *os.Root) (string, error) {
	const name, hash, tmp = "canary.key", "canary.sha256", "canary.sha256.tmp"
	key, err := canaryKey(root, name)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(key))
	// Whatever holds the temporary name goes, a planted link as itself, and
	// O_EXCL then makes the file or fails: nothing is written through a link.
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, werr := io.WriteString(f, hex.EncodeToString(sum[:])+"\n")
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return "", errors.Join(err, root.Remove(tmp))
	}
	if err := root.Rename(tmp, hash); err != nil {
		return "", errors.Join(err, root.Remove(tmp))
	}
	return key, nil
}

// canaryKey reads the canary called name in root, or makes it.
func canaryKey(root *os.Root, name string) (string, error) {
	if _, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		key, err := makeCanary(root, name)
		if !errors.Is(err, errOwnFileThere) {
			return key, err
		}
	}
	return readCanary(root, name)
}

// makeCanary makes a new canary under name, whole or not at all (makeOwnFile).
func makeCanary(root *os.Root, name string) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	key := canaryPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	if err := makeOwnFile(root, name, []byte(key+"\n")); err != nil {
		return "", err
	}
	return key, nil
}

func readCanary(root *os.Root, name string) (string, error) {
	f, err := openOwnFile(root, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 128))
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(b))
	if !canaryShape(key) {
		return "", fmt.Errorf("%s: not a uhk_ key: remove it to have a new one made (canary.sha256 changes with it)", name)
	}
	clearTemporaries(root, name)
	return key, nil
}

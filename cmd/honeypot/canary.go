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
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
// dir/canary.sha256 (0644): the hash a host copies into the auth layer's
// canary file.
func loadCanary(dir string) (string, error) {
	path := filepath.Join(dir, "canary.key")
	key, err := makeCanary(path)
	if errors.Is(err, os.ErrExist) {
		key, err = readCanary(path)
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(key))
	tmp := filepath.Join(dir, "canary.sha256.tmp")
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644) // #nosec G302 G304 -- a hash, read by the host's root; a fixed name
	if err != nil {
		return "", err
	}
	_, werr := io.WriteString(f, hex.EncodeToString(sum[:])+"\n")
	if err := errors.Join(werr, f.Chmod(0o644), f.Sync(), f.Close()); err != nil {
		return "", errors.Join(err, os.Remove(tmp))
	}
	if err := os.Rename(tmp, filepath.Join(dir, "canary.sha256")); err != nil {
		return "", err
	}
	return key, nil
}

func makeCanary(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- a fixed name in the state directory
	if err != nil {
		return "", err
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errors.Join(err, f.Close(), os.Remove(path))
	}
	key := canaryPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	if _, err := io.WriteString(f, key+"\n"); err != nil {
		return "", errors.Join(err, f.Close(), os.Remove(path))
	}
	if err := f.Sync(); err != nil {
		return "", errors.Join(err, f.Close(), os.Remove(path))
	}
	return key, f.Close()
}

func readCanary(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) // #nosec G304 -- as above
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 || !ok || int(sys.Uid) != os.Geteuid() {
		return "", fmt.Errorf("%s: want a regular file of mode 0600 owned by this account", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 128))
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(b))
	if !canaryShape(key) {
		return "", fmt.Errorf("%s: not a uhk_ key", path)
	}
	return key, nil
}

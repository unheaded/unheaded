// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/crypto/ssh"
)

// keys are the SSH decoy's host key and the key of the password HMACs.
type keys struct {
	host ssh.Signer
	mac  []byte
}

// loadKeys reads the keys from dir and makes the ones that are missing. A
// key that is not a regular file of 0600, owned by this account, is refused.
func loadKeys(dir string) (keys, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return keys{}, err
	}
	seed, err := keyFile(filepath.Join(dir, "ssh-host-ed25519.seed"), ed25519.SeedSize)
	if err != nil {
		return keys{}, err
	}
	host, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		return keys{}, err
	}
	mac, err := keyFile(filepath.Join(dir, "password-hmac.key"), 32)
	if err != nil {
		return keys{}, err
	}
	return keys{host: host, mac: mac}, nil
}

func keyFile(path string, size int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- a fixed name in the state directory
	if err == nil {
		b := make([]byte, size)
		if _, err := rand.Read(b); err != nil {
			return nil, errors.Join(err, f.Close(), os.Remove(path))
		}
		if _, err := f.Write(b); err != nil {
			return nil, errors.Join(err, f.Close(), os.Remove(path))
		}
		if err := f.Sync(); err != nil {
			return nil, errors.Join(err, f.Close(), os.Remove(path))
		}
		return b, f.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	f, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) // #nosec G304 -- as above
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 || !ok || int(sys.Uid) != os.Geteuid() {
		return nil, fmt.Errorf("%s: want a regular file of mode 0600 owned by this account", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(size)+1))
	if err != nil {
		return nil, err
	}
	if len(b) != size {
		return nil, fmt.Errorf("%s: %d bytes, want %d", path, len(b), size)
	}
	return b, nil
}

// passwordMAC identifies a password without keeping it: equal passwords give
// equal values on this host and nowhere else (ADR-153 H3).
func (k keys) passwordMAC(pw []byte) string {
	m := hmac.New(sha256.New, k.mac)
	_, _ = m.Write(pw)
	return hex.EncodeToString(m.Sum(nil)[:16])
}

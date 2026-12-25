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
	root, err := openStateDir(dir)
	if err != nil {
		return keys{}, err
	}
	defer func() { _ = root.Close() }()
	seed, err := keyFile(root, "ssh-host-ed25519.seed", ed25519.SeedSize)
	if err != nil {
		return keys{}, fmt.Errorf("%s: %w", dir, err)
	}
	host, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		return keys{}, err
	}
	mac, err := keyFile(root, "password-hmac.key", 32)
	if err != nil {
		return keys{}, fmt.Errorf("%s: %w", dir, err)
	}
	return keys{host: host, mac: mac}, nil
}

// openStateDir makes the state directory when it is missing (0700) and opens
// it as an os.Root. The directory is the operator's to name; everything in it
// has a name of the honeypot's own and is reached through the root, so the
// files that are read, made, replaced and removed are in that one directory
// whatever happens to its name meanwhile. The root is held for one load and
// closed with it: the keys are read once, at start.
func openStateDir(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil { // #nosec G703 -- the operator names the state directory (state_dir, persona_state_dir); nothing in it is reached by a path
		return nil, err
	}
	return os.OpenRoot(dir)
}

// openOwnFile opens name in root for reading and wants what the honeypot made
// there: a regular file of mode 0600, owned by this account, under that very
// name. A symbolic link is refused wherever it leads. O_NOFOLLOW does not do
// that here: os.Root follows a link that stays inside its directory whatever
// the flags (only O_CREATE|O_EXCL never follows). So once the file is open
// the name is looked at, unfollowed, and must be the file that was opened.
// O_NONBLOCK is for a FIFO under the name, which would otherwise hold the
// open, and the start, until something wrote to it; it changes nothing for a
// regular file.
func openOwnFile(root *os.Root, name string) (*os.File, error) {
	refused := fmt.Errorf("%s: want a regular file of mode 0600 owned by this account, not a link", name)
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		// A link that leads out of the directory or nowhere: say what is
		// wrong with the name, not where the link failed.
		if named, lerr := root.Lstat(name); lerr == nil && !named.Mode().IsRegular() {
			return nil, refused
		}
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	named, err := root.Lstat(name)
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !os.SameFile(st, named) || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 || !ok || int(sys.Uid) != os.Geteuid() {
		return nil, errors.Join(refused, f.Close())
	}
	return f, nil
}

// keyFile reads the size-byte key called name in root, or makes it.
func keyFile(root *os.Root, name string, size int) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		b := make([]byte, size)
		if _, err := rand.Read(b); err != nil {
			return nil, errors.Join(err, f.Close(), root.Remove(name))
		}
		if _, err := f.Write(b); err != nil {
			return nil, errors.Join(err, f.Close(), root.Remove(name))
		}
		if err := f.Sync(); err != nil {
			return nil, errors.Join(err, f.Close(), root.Remove(name))
		}
		return b, f.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	f, err = openOwnFile(root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, int64(size)+1))
	if err != nil {
		return nil, err
	}
	if len(b) != size {
		return nil, fmt.Errorf("%s: %d bytes, want %d", name, len(b), size)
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

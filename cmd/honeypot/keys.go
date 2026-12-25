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
	"io/fs"
	"os"
	"strconv"
	"strings"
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

// errOwnFileThere is makeOwnFile finding the name taken.
var errOwnFileThere = errors.New("already there")

// linkOwnFile gives a finished temporary file its name. A variable for the
// tests: a filesystem without hard links is not at hand, and neither is the
// moment between writing a key and naming it.
var linkOwnFile = func(root *os.Root, tmp, name string) error { return root.Link(tmp, name) }

// makeOwnFile makes name in root holding data, 0600, whole or not at all. The
// bytes go to a temporary name, are synced, and the file then takes its name
// by a hard link, which never replaces what is there. So a start killed
// halfway leaves a temporary file, not an empty key that stops every later
// start; and of two starts at once, the one that links second finds the name
// taken (errOwnFileThere) and reads the first one's key instead of going on
// with its own.
//
// The temporary name is this attempt's own (the process and eight random
// bytes), made with O_EXCL: no start writes to or clears a file another
// start is about to link. With one shared name a second start cleared the
// first one's file and made its own under the name, and the first then
// linked that and went on with a key the directory did not hold.
//
// Where the filesystem has no hard links the key is made under its own name
// with O_EXCL, as it was before there was a temporary one: a kill between
// making and writing it can then leave it cut short, and keyFile says what
// to remove.
func makeOwnFile(root *os.Root, name string, data []byte) error {
	tmp, err := temporaryName(name)
	if err != nil {
		return err
	}
	if err := writeOwnFile(root, tmp, data); err != nil {
		return err
	}
	err = linkOwnFile(root, tmp, name)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		// The temporary file is gone: a start that read the key has cleared
		// what it took for leftovers. The key is there, then.
		err = errOwnFileThere
	default:
		// The name is taken, or there are no hard links here. O_EXCL tells
		// the two apart: it finds the name taken, or makes the key.
		if err = writeOwnFile(root, name, data); errors.Is(err, fs.ErrExist) {
			err = errOwnFileThere
		}
	}
	_ = root.Remove(tmp)
	return err
}

// temporaryName is a name beside name for one attempt alone: the process
// and eight random bytes.
func temporaryName(name string) (string, error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return name + ".tmp." + strconv.Itoa(os.Getpid()) + "." + hex.EncodeToString(nonce[:]), nil
}

// writeOwnFile makes name in root with data, 0600, synced; the name must be
// free. A failed write takes the file away again.
func writeOwnFile(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, root.Remove(name))
	}
	return nil
}

// clearTemporaries removes what starts that were killed left beside name:
// <name>.tmp.* (and <name>.tmp, the one name an earlier build used), each as
// itself, a link not followed. It is called once the key under name has been
// read: nothing under a temporary name is of use then, to this start or to
// one still on its way, which will find the name taken. What cannot be
// removed stays and stops nothing.
func clearTemporaries(root *os.Root, name string) {
	d, err := root.Open(".")
	if err != nil {
		return
	}
	names, _ := d.Readdirnames(-1)
	_ = d.Close()
	for _, n := range names {
		if n == name+".tmp" || strings.HasPrefix(n, name+".tmp.") {
			_ = root.Remove(n)
		}
	}
}

// keyFile reads the size-byte key called name in root, or makes it.
func keyFile(root *os.Root, name string, size int) ([]byte, error) {
	if _, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		b := make([]byte, size)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		err := makeOwnFile(root, name, b)
		if err == nil {
			return b, nil
		}
		if !errors.Is(err, errOwnFileThere) {
			return nil, err
		}
	}
	f, err := openOwnFile(root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, int64(size)+1))
	if err != nil {
		return nil, err
	}
	if len(b) != size {
		// What a build that wrote keys under their own name left when it was
		// killed between making the file and writing it.
		return nil, fmt.Errorf("%s: %d bytes, want %d: remove it to have a new one made", name, len(b), size)
	}
	clearTemporaries(root, name)
	return b, nil
}

// passwordMAC identifies a password without keeping it: equal passwords give
// equal values on this host and nowhere else (ADR-153 H3).
func (k keys) passwordMAC(pw []byte) string {
	m := hmac.New(sha256.New, k.mac)
	_, _ = m.Write(pw)
	return hex.EncodeToString(m.Sum(nil)[:16])
}

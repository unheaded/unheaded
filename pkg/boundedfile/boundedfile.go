// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package boundedfile reads one regular file whole from a directory that
// other accounts may write in. Nothing put there can hold or fill the reader:
// the open does not wait (a named pipe with no writer would, for ever, inside
// a system call no deadline reaches), what the open descriptor is, and whose,
// is asked of the descriptor itself before a byte is read, and a file over
// the bound is an error, not a short read.
package boundedfile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

var (
	ErrTooLarge   = errors.New("larger than the cap")
	ErrNotRegular = errors.New("not a regular file")
	ErrOwner      = errors.New("not owned by the account that writes it")
)

// Options says what is believed of a file.
type Options struct {
	Max int64 // bytes; a longer file is ErrTooLarge
	// Follow reads through a link that stays inside the file's directory: for
	// a directory only its owner writes in. Without it a link is ErrNotRegular.
	Follow bool
	// Owner is the uid the file must belong to; nil is any. Whoever may write
	// in a directory may replace a file in it, and cannot give the new one to
	// another account.
	Owner *uint32
}

// Read reads the file at path.
func Read(path string, o Options) ([]byte, fs.FileInfo, error) {
	return ReadIn(filepath.Dir(path), filepath.Base(path), o)
}

// ReadIn reads name inside dir and nowhere outside it (os.Root).
func ReadIn(dir, name string, o Options) ([]byte, fs.FileInfo, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	// A writer that replaces the file between the two looks readOnce takes
	// makes them differ once; it is no link.
	for range 3 {
		raw, info, moved, err := readOnce(root, name, o)
		if !moved {
			return raw, info, err
		}
	}
	return nil, nil, fmt.Errorf("%s: %w", name, ErrNotRegular)
}

func readOnce(root *os.Root, name string, o Options) (raw []byte, info fs.FileInfo, moved bool, err error) {
	flag := os.O_RDONLY | syscall.O_NONBLOCK
	if !o.Follow {
		flag |= syscall.O_NOFOLLOW
	}
	f, err := root.OpenFile(name, flag, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			err = fmt.Errorf("%s: %w", name, ErrNotRegular)
		}
		return nil, nil, false, err
	}
	defer func() { _ = f.Close() }()
	if info, err = f.Stat(); err != nil {
		return nil, nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, false, fmt.Errorf("%s: %w", name, ErrNotRegular)
	}
	if !o.Follow {
		// os.Root follows a link that stays inside the directory whatever the
		// flag says. So the name is asked once more without following: it must
		// be the very file that is open, and no link to it.
		at, err := root.Lstat(name)
		if err != nil {
			return nil, nil, errors.Is(err, fs.ErrNotExist), err
		}
		if !os.SameFile(at, info) {
			return nil, nil, at.Mode().IsRegular(), fmt.Errorf("%s: %w", name, ErrNotRegular)
		}
	}
	if o.Owner != nil && !OwnedBy(info, *o.Owner) {
		return nil, nil, false, fmt.Errorf("%s: %w (uid %d)", name, ErrOwner, *o.Owner)
	}
	raw, err = io.ReadAll(io.LimitReader(f, o.Max+1))
	if err != nil {
		return nil, nil, false, err
	}
	if int64(len(raw)) > o.Max {
		return nil, nil, false, fmt.Errorf("%s: %w", name, ErrTooLarge)
	}
	return raw, info, false, nil
}

// OwnedBy reports whether a file belongs to uid.
func OwnedBy(info fs.FileInfo, uid uint32) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uid
}

// Mine reports whether a file belongs to the account that asks.
func Mine(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int64(st.Uid) == int64(os.Geteuid())
}

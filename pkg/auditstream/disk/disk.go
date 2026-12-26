// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package disk is the little of a file system the two ends of the audit stream
// need, so that a test can take the power away between any two steps of it
// (memdisk).
package disk

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"syscall"
)

// FS is a directory. Names are relative to it, with slashes.
type FS interface {
	// Append opens a file to write at its end, and makes it when it is not there.
	Append(name string) (File, error)
	// Open opens a file to read.
	Open(name string) (File, error)
	List(dir string) ([]string, error) // sorted; empty for a directory that is not there
	MkdirAll(dir string) error         // survives a power loss
	Rename(from, to string) error
	Remove(name string) error
	RemoveAll(name string) error
	// SyncDir makes the names in dir survive a power loss.
	SyncDir(dir string) error
	// Rewrite writes what a file holds from an offset on over itself, and syncs
	// it. After a sync that failed, the kernel may call bytes written that are
	// not, and a second sync says nothing.
	Rewrite(name string, from int64) error
	// Seal takes away the right to write.
	Seal(name string) error
	// Space is what is free for this account, and the whole.
	Space() (free, total uint64, err error)
}

// File is an open file.
type File interface {
	io.Writer
	io.ReaderAt
	io.Closer
	Sync() error
	Truncate(size int64) error
	Size() (int64, error)
}

// Dir is the FS of one real directory. No name leads out of it, links included.
func Dir(name string) (FS, error) {
	root, err := os.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	return osFS{root}, nil
}

type osFS struct{ root *os.Root }

type osFile struct{ *os.File }

func (f osFile) Size() (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func (d osFS) open(name string, flag int) (File, error) {
	f, err := d.root.OpenFile(filepath.FromSlash(name), flag, 0o600)
	if err != nil {
		return nil, err
	}
	return osFile{f}, nil
}

func (d osFS) Append(name string) (File, error) {
	return d.open(name, os.O_RDWR|os.O_CREATE|os.O_APPEND)
}

func (d osFS) Open(name string) (File, error) { return d.open(name, os.O_RDONLY) }

func (d osFS) List(dir string) ([]string, error) {
	f, err := d.root.Open(filepath.FromSlash(dir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(-1)
	slices.Sort(names)
	return names, err
}

func (d osFS) MkdirAll(dir string) error {
	if err := d.root.MkdirAll(filepath.FromSlash(dir), 0o700); err != nil {
		return err
	}
	for dir != "." {
		dir = path.Dir(dir)
		if err := d.SyncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

func (d osFS) Rewrite(name string, from int64) error {
	f, err := d.root.OpenFile(filepath.FromSlash(name), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(io.NewSectionReader(f, from, 1<<62))
	if err == nil {
		_, err = f.WriteAt(b, from)
	}
	return errors.Join(err, f.Sync(), f.Close())
}

func (d osFS) Rename(from, to string) error {
	return d.root.Rename(filepath.FromSlash(from), filepath.FromSlash(to))
}

func (d osFS) Remove(name string) error    { return d.root.Remove(filepath.FromSlash(name)) }
func (d osFS) RemoveAll(name string) error { return d.root.RemoveAll(filepath.FromSlash(name)) }

func (d osFS) Seal(name string) error {
	// One that is sealed already may be immutable (chattr +i) by now.
	if st, err := d.root.Stat(filepath.FromSlash(name)); err != nil || st.Mode().Perm() == 0o400 {
		return err
	}
	return d.root.Chmod(filepath.FromSlash(name), 0o400)
}

func (d osFS) SyncDir(dir string) error {
	f, err := d.root.Open(filepath.FromSlash(dir))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}

func (d osFS) Space() (free, total uint64, err error) {
	f, err := d.root.Open(".")
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(f.Fd()), &st); err != nil {
		return 0, 0, err
	}
	unit := uint64(max(st.Bsize, 1))
	return st.Bavail * unit, st.Blocks * unit, nil
}

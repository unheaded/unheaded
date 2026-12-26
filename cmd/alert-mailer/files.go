// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"path/filepath"
)

// The mailer's file names come from its settings. Each is reached through
// its own directory opened as a root (os.Root): a link planted beside a
// state file or a credential cannot lead a read, a stat or a rename out of
// that directory. Reads go through readBounded (boot.go), writes through
// replaceFile, which replaces a file whole or not at all.

// statFile is os.Stat of path inside its directory.
func statFile(path string) (os.FileInfo, error) {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.Stat(filepath.Base(path))
}

// setAside renames path to path+suffix inside its directory.
func setAside(path, suffix string) error {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Rename(filepath.Base(path), filepath.Base(path)+suffix)
}

// writable reports whether a file can be made in dir, by making one and
// taking it away.
func writable(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	const probe = ".ready-probe"
	f, err := root.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Remove(probe)
}

// replaceFile writes data as path, all of it or nothing: name.tmp in the same
// directory, its bytes on the disk (sync) before the rename, then the
// rename. Without the sync a rename can reach the disk before the bytes do
// and leave an empty file under the right name after a power cut. The
// directory must exist.
func replaceFile(path string, data []byte, mode os.FileMode, sync bool) error {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	name := filepath.Base(path)
	f, err := dir.OpenFile(name+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	// The mode asked for, whatever the process's umask and a file an earlier
	// try left behind.
	err = f.Chmod(mode)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil && sync {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return dir.Rename(name+".tmp", name)
}

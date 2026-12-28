// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

// Package statefile keeps a service's state as one JSON file, replaced
// atomically: a crash leaves the old state or the new one, never half of
// either. For small state only; it rewrites the whole file on every save.
// WriteFile is the same replacement for a file that is not JSON state.
package statefile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"unheaded/pkg/boundedfile"
)

// ErrNoDir is returned when a service has no state directory configured:
// it must then refuse writes, not keep them in memory until a restart.
var ErrNoDir = errors.New("no state directory: writes cannot be persisted, so they are refused")

// File is one JSON state file.
type File struct {
	Path string
}

// In returns the file name under dir, or nil if dir is empty.
func In(dir, name string) *File {
	if dir == "" {
		return nil
	}
	return &File{Path: filepath.Join(dir, name)}
}

// Load decodes the file into v. A missing file leaves v untouched and
// reports found=false; a file that does not decode is an error, so a
// damaged file is never read as empty state.
func (f *File) Load(v any) (found bool, err error) {
	data, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return true, fmt.Errorf("%s: %w", f.Path, err)
	}
	return true, nil
}

// Save writes v with WriteFile. The file is 0600 and the directory, if
// created, 0700.
func (f *File) Save(v any) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(f.Path, data, 0o600)
}

// syncFile is a variable for the test: what a crash leaves cannot be tried.
var syncFile = (*os.File).Sync

// WriteFile replaces path with data, all of it or nothing, also over a crash
// or a power cut: a temporary file of a random name in the same directory,
// its mode, fsync, rename, fsync of the directory. Without the first fsync a
// rename can reach the disk before the bytes do, and leave an empty file
// under the right name. The directory must exist.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // fails harmlessly after the rename
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = syncFile(tmp)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir) // #nosec G304 -- the directory the caller writes to
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return syncFile(d)
}

// oldAfter is when a temporary file is a killed run's: no writer takes this
// long over one.
const oldAfter = time.Hour

// WriteShared is WriteFile for a file in a directory other accounts write in
// too (huginn's textfile directory), where a killed run's temporary files
// would stay for ever: it removes this account's old ones first.
func WriteShared(path string, data []byte, mode os.FileMode) error {
	RemoveOld(filepath.Dir(path), "."+filepath.Base(path)+".")
	return WriteFile(path, data, mode)
}

// RemoveOld removes from dir the regular files that are this account's, have
// this prefix and were last written over an hour ago. The best it can: what
// it cannot remove stays, and is no reason not to write.
func RemoveOld(dir, prefix string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil || prefix == "" {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) || !e.Type().IsRegular() {
			continue
		}
		if info, err := root.Lstat(e.Name()); err == nil && info.Mode().IsRegular() && boundedfile.Mine(info) && time.Since(info.ModTime()) > oldAfter {
			_ = root.Remove(e.Name()) // gone already, or it stays
		}
	}
}

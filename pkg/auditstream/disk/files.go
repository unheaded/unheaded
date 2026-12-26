// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package disk

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
)

// ReadFile is the content of a file.
func ReadFile(fs FS, name string) ([]byte, error) {
	f, err := fs.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	size, err := f.Size()
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.NewSectionReader(f, 0, size))
}

// Replace puts data in the place of a file, all of it or nothing.
func Replace(fs FS, name string, data []byte) error {
	tmp := name + ".new"
	f, err := fs.Append(tmp)
	if err != nil {
		return err
	}
	if err = f.Truncate(0); err == nil {
		if _, err = f.Write(data); err == nil {
			err = f.Sync()
		}
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := fs.Rename(tmp, name); err != nil {
		return err
	}
	return fs.SyncDir(path.Dir(name))
}

// ReadPath is the content of a file somebody named: settings, a key, what a
// person carried here. It has to be smaller than most, and a link may not lead
// out of its directory.
func ReadPath(name string, most int64) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.Base(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, most))
	if err == nil && int64(len(b)) == most {
		err = fmt.Errorf("%s has %d bytes or more", name, most)
	}
	return b, err
}

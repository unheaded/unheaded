// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package disk

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"syscall"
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
func ReadPath(name string, most int64) ([]byte, error) { return readPath(name, most, false) }

// ReadOwned is ReadPath of a regular file that nobody but root and this account
// can write. It does not wait for one that is a pipe.
func ReadOwned(name string, most int64) ([]byte, error) { return readPath(name, most, true) }

// others reports whether somebody beside root and this account may write a file
// of that mode and owner.
func others(mode fs.FileMode, owner, self int64) bool {
	return mode.Perm()&0o022 != 0 || owner != 0 && owner != self
}

func readPath(name string, most int64, owned bool) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	how := os.O_RDONLY
	if owned {
		how |= syscall.O_NONBLOCK
	}
	f, err := root.OpenFile(filepath.Base(name), how, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if owned {
		st, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is no regular file", name)
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); !ok || others(st.Mode(), int64(sys.Uid), int64(os.Geteuid())) {
			return nil, fmt.Errorf("%s: others may write it", name)
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, most))
	if err == nil && int64(len(b)) == most {
		err = fmt.Errorf("%s has %d bytes or more", name, most)
	}
	return b, err
}

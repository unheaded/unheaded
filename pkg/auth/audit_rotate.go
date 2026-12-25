// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// AUTH_AUDIT_LOG's bound: the live file and auditRotateKeep generations
// (<path>.1 the newest), each at most auditRotateBytes.
const (
	auditRotateBytes = 64 << 20
	auditRotateKeep  = 7
)

// rotatingFile is an append-only 0600 file that moves aside when the next
// write would take it past max, keeping keep older generations; the oldest
// is dropped. A write is never split across files. A failed rotation loses no
// event and drops no generation that a working one would have kept: the
// current file stays open, the failure goes to stderr, and the next attempt
// waits for another max bytes. Until one works the file outgrows max, because
// keeping the events comes before the bound. Not safe for concurrent use;
// AuditLogger holds its lock around Write and Close.
//
// The live file, the spare and the generations are names in one directory,
// and every one of them is reached through dir, an os.Root held open beside
// the file: a symbolic link planted under one of those names cannot take an
// open or a rename out of the directory. The directory itself is the
// operator's to name (AUTH_AUDIT_LOG); a link on the way to it is followed.
type rotatingFile struct {
	path    string   // as configured, for messages
	dirPath string   // path's directory, as configured
	name    string   // the live file's name in that directory
	dir     *os.Root // the directory, held for as long as f is
	max     int64
	keep    int
	open    func(name string) (*os.File, error) // opens name in dir
	f       *os.File
	size    int64
	limit   int64 // the size that triggers the next rotation
}

func openRotatingFile(path string, maxBytes int64, keep int) (*rotatingFile, error) {
	dirPath, name := filepath.Split(path)
	if name == "" {
		return nil, fmt.Errorf("audit log %q names no file", path)
	}
	if dirPath == "" {
		dirPath = "."
	}
	dir, err := os.OpenRoot(dirPath)
	if err != nil {
		return nil, err
	}
	r := &rotatingFile{path: path, dirPath: dirPath, name: name, dir: dir, max: maxBytes, keep: keep, limit: maxBytes}
	r.open = func(name string) (*os.File, error) { return openAuditFile(r.dir, name) }
	f, err := r.open(name)
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		_ = dir.Close()
		return nil, err
	}
	r.f, r.size = f, info.Size()
	return r, nil
}

// Write implements io.Writer.
func (r *rotatingFile) Write(p []byte) (int, error) {
	if r.size > 0 && r.size+int64(len(p)) > r.limit {
		if err := r.rotate(); err != nil {
			r.limit = r.size + r.max
			fmt.Fprintf(auditStderr, "auth: cannot rotate %s: %v\n", r.path, err)
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate swaps in a new file. The new file is opened first, under a spare
// name, so the step most likely to fail changes nothing. The open file follows
// its rename, so a failure after that leaves events still landing in it, and a
// later attempt picks up from whatever step was reached. A live file something
// else removed is not a failure: its events are gone already, and the new file
// puts path back.
func (r *rotatingFile) rotate() error {
	if err := r.followDir(); err != nil {
		return err
	}
	spare := r.name + ".next"
	f, err := r.open(spare)
	if err != nil {
		return err
	}
	if err := r.shift(); err != nil {
		_ = f.Close()
		return err
	}
	if err := r.dir.Rename(r.name, r.generation(1)); err != nil && !os.IsNotExist(err) {
		_ = f.Close()
		return err
	}
	if err := r.dir.Rename(spare, r.name); err != nil {
		_ = f.Close()
		return err
	}
	_ = r.f.Close()
	r.f, r.size, r.limit = f, 0, r.max
	return nil
}

// followDir keeps the rotation at the configured path. dir is the directory
// that was opened, not its name: if that directory is moved aside or removed
// and another is put at the name while the service runs, dir still reaches
// the one that left, and a rotation done there would keep the whole trail
// where nobody looks for it, without a word. So before any other step the
// directory now at the name is opened and compared with the one held. The
// same one: nothing changes. Another one: it becomes dir, stderr says so
// once, and the rotation goes on there, which puts the live file back at the
// configured path as it does for a live file that was removed. Events written
// between the replacement and this rotation are in the directory that left,
// in the file that was live there; nothing moves them. None at the name (or
// one that cannot be opened): the rotation fails like any other, nothing
// changes, and events go on landing in the open file.
//
// The check is made at a rotation, not at a write: a stat for every audit
// line would cost each request, and the file that is open follows its
// directory wherever it goes until the next rotation, as it did before the
// directory was held.
func (r *rotatingFile) followDir() error {
	now, err := os.OpenRoot(r.dirPath)
	if err != nil {
		return err
	}
	at, err := now.Stat(".")
	if err != nil {
		_ = now.Close()
		return err
	}
	if held, err := r.dir.Stat("."); err == nil && os.SameFile(held, at) {
		return now.Close()
	}
	_ = r.dir.Close()
	r.dir = now
	fmt.Fprintf(auditStderr, "auth: the directory of %s was replaced; the audit trail continues in the one now at %s\n", r.path, r.dirPath)
	return nil
}

// shift frees <path>.1 by moving generations up into the first gap, so the
// oldest goes only when there is no gap. An attempt that stopped halfway left
// one, and the next attempt drops nothing to finish the move.
func (r *rotatingFile) shift() error {
	gap := 1
	for gap < r.keep {
		if _, err := r.dir.Lstat(r.generation(gap)); err != nil {
			break
		}
		gap++
	}
	for i := gap - 1; i >= 1; i-- {
		if err := r.dir.Rename(r.generation(i), r.generation(i+1)); err != nil {
			return err
		}
	}
	return nil
}

// generation is the name of the i-th generation in dir.
func (r *rotatingFile) generation(i int) string {
	return fmt.Sprintf("%s.%d", r.name, i)
}

// Close implements io.Closer: the file, then the directory held for it.
func (r *rotatingFile) Close() error {
	return errors.Join(r.f.Close(), r.dir.Close())
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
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
// keeping the events comes before the bound.
//
// The live file, the spare and the generations are names in one directory,
// and every one of them is reached through dir, an os.Root held open beside
// the file: a symbolic link planted under one of those names cannot take an
// open or a rename out of the directory. The directory itself is the
// operator's to name (AUTH_AUDIT_LOG); a link on the way to it is followed.
//
// One process has one rotatingFile for a file (auditTrails): two that rotate
// the same names lose events, since each keeps writing to the file it opened
// after the other has moved it aside, and on to when it is dropped. So it is
// shared, counts its users, serialises their writes with its own lock, and
// closes with the last of them. Two processes on one file are not kept apart
// and lose events the same way: one file, one process.
type rotatingFile struct {
	path    string // as configured, for messages
	dirPath string // path's directory, as configured
	name    string // the live file's name in that directory
	max     int64
	keep    int

	// What auditTrails finds it by, and its count of users; guarded by
	// auditTrails.
	key   string      // path, made absolute
	dirID fs.FileInfo // the directory it rotates in
	fID   fs.FileInfo // the live file
	users int         // openers that have not closed

	mu       sync.Mutex                          // guards what follows
	dir      *os.Root                            // the directory, held for as long as f is
	open     func(name string) (*os.File, error) // makes the spare in dir
	f        *os.File
	size     int64
	limit    int64 // the size that triggers the next rotation
	replaced bool  // dir is another directory than the one f is in, not yet said
	torn     bool  // the last write stopped inside a line
	closed   bool  // its last user has closed it: nothing is written or opened any more
}

// auditTrails is the process's open rotating files. One is found by any of
// three things, so that a file has one however it is named: the path as it
// was first written, made absolute; the directory it rotates in (its device
// and inode, as os.SameFile compares them) with the file's name, which is
// what a path through a directory that is a link comes to; and the live file
// itself, which is what a hard link comes to. The last two are kept current
// by each rotation.
//
// Not covered: a hard link opened after the file it was made of has rotated
// away (it then names a generation, not the live file), and two trails whose
// directories become one by a replacement while both are open.
var auditTrails = struct {
	sync.Mutex
	open []*rotatingFile
}{}

// findTrail is the open rotating file that match says is the one asked for.
// auditTrails is held.
func findTrail(match func(*rotatingFile) bool) *rotatingFile {
	for _, r := range auditTrails.open {
		if match(r) {
			return r
		}
	}
	return nil
}

// openRotatingFile gives the process's rotating file for path, opening it if
// no user has it open under any name. maxBytes and keep are those of the
// first opener.
func openRotatingFile(path string, maxBytes int64, keep int) (*rotatingFile, error) {
	dirPath, name := filepath.Split(path)
	if name == "" {
		return nil, fmt.Errorf("audit log %q names no file", path)
	}
	if dirPath == "" {
		dirPath = "."
	}
	key, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("audit log %s: %w", path, err)
	}
	auditTrails.Lock()
	defer auditTrails.Unlock()
	if r := findTrail(func(r *rotatingFile) bool { return r.key == key }); r != nil {
		r.users++
		return r, nil
	}
	dir, err := os.OpenRoot(dirPath)
	if err != nil {
		return nil, fmt.Errorf("audit log %s: %w", path, err)
	}
	dirID, err := dir.Stat(".")
	if err != nil {
		_ = dir.Close()
		return nil, fmt.Errorf("audit log %s: %w", path, err)
	}
	if r := findTrail(func(r *rotatingFile) bool { return r.name == name && os.SameFile(r.dirID, dirID) }); r != nil {
		_ = dir.Close()
		r.users++
		return r, nil
	}
	f, err := openLiveFile(dir, name, path)
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		_ = dir.Close()
		return nil, fmt.Errorf("audit log %s: %w", path, err)
	}
	if r := findTrail(func(r *rotatingFile) bool { return os.SameFile(r.fID, info) }); r != nil {
		_ = f.Close()
		_ = dir.Close()
		r.users++
		return r, nil
	}
	r := &rotatingFile{path: path, dirPath: dirPath, name: name, max: maxBytes, keep: keep,
		key: key, dirID: dirID, fID: info, users: 1,
		dir: dir, f: f, size: info.Size(), limit: maxBytes}
	r.open = func(name string) (*os.File, error) { return makeSpare(r.dir, name) }
	auditTrails.open = append(auditTrails.open, r)
	auditFilesOpen.Set(float64(len(auditTrails.open)))
	return r, nil
}

// openLiveFile opens the trail's live file, name in dir, for appending, and
// makes it 0600 when it is not there. It takes a regular file under that very
// name and nothing else:
//
//   - A symbolic link is refused wherever it leads. os.Root would follow one
//     that stays in the directory, and a rotation renames the name, not what
//     it leads to, so a linked trail is in two places after the first one.
//     The file is made with O_EXCL, which never follows, and once a file is
//     open the name is looked at, unfollowed, and must be the file opened.
//   - A FIFO, a device or a directory is refused. The open is O_NONBLOCK so
//     that a FIFO nobody reads fails it at once instead of holding it: an
//     audit log that waits holds a service's start, and it changes nothing
//     for a regular file.
//
// path is the configured path, for the refusal.
func openLiveFile(dir *os.Root, name, path string) (*os.File, error) {
	const flags = os.O_APPEND | os.O_WRONLY | syscall.O_NONBLOCK
	f, err := dir.OpenFile(name, flags, 0)
	if errors.Is(err, fs.ErrNotExist) {
		f, err = dir.OpenFile(name, flags|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			// Made meanwhile by another process starting on the same path,
			// or a link to nothing, which the refusal below names.
			f, err = dir.OpenFile(name, flags, 0)
		}
	}
	if err != nil {
		return nil, liveFileRefusal(dir, name, path, err)
	}
	opened, err := f.Stat()
	if err == nil {
		var named fs.FileInfo
		if named, err = dir.Lstat(name); err == nil && (!os.SameFile(opened, named) || !opened.Mode().IsRegular()) {
			err = errors.New("not the regular file under its name")
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, liveFileRefusal(dir, name, path, err)
	}
	return f, nil
}

// liveFileRefusal is why name in dir cannot be the trail, in one line that
// names the configured path: a link (where it leads, and what to set
// instead), another kind of file, or the error as it came.
func liveFileRefusal(dir *os.Root, name, path string, err error) error {
	named, lerr := dir.Lstat(name)
	switch {
	case lerr == nil && named.Mode()&fs.ModeSymlink != 0:
		target, _ := dir.Readlink(name)
		return fmt.Errorf("audit log %s is a symbolic link to %q: name the file itself (its directory may be a link), or /dev/stdout or /dev/stderr for the service's own output", path, target)
	case lerr == nil && !named.Mode().IsRegular():
		return notATrail(path, fmt.Sprintf("is not a regular file (%s)", named.Mode().Type()))
	}
	return fmt.Errorf("audit log %s: %w", path, err)
}

// notATrail refuses a destination that can hold no trail, a file's name or a
// stream alike, in one line that says what else to set. Unset is named
// because it is what whoever set /dev/null wanted: refusals in the journal,
// and no file.
func notATrail(path, why string) error {
	return fmt.Errorf("audit log %s %s: name a file, or /dev/stdout or /dev/stderr for the service's own output, or leave AUTH_AUDIT_LOG unset to write to the journal", path, why)
}

// makeSpare makes the next live file under the spare name in dir, 0600.
// Whatever holds the name goes first, as itself: the empty file of a rotation
// that stopped, or a link or a FIFO somebody planted. O_CREATE|O_EXCL then
// makes a new regular file or fails, and never follows a link, so nothing a
// rotation opens can lead to another file (a link to the oldest generation
// used to swallow every event until the next rotation) and nothing it opens
// can wait: it runs under the lock every audit write of the service takes.
func makeSpare(dir *os.Root, name string) (*os.File, error) {
	_ = dir.Remove(name)
	return dir.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

// Write implements io.Writer. It is safe for concurrent use: the loggers
// that share the file each hold a lock of their own, not one in common.
func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		// Not left to the closed descriptor to refuse: past the limit this
		// would start a rotation, which opens the directory and a file anew
		// for a rotating file that is in no table any more.
		return 0, fmt.Errorf("audit log %s: %w", r.path, fs.ErrClosed)
	}
	if r.size > 0 && r.size+int64(len(p)) > r.limit {
		if err := r.rotate(); err != nil {
			r.limit = r.size + r.max
			if r.replaced {
				fmt.Fprintf(auditStderr, "auth: cannot rotate %s: its directory was replaced, and the one now at %s cannot take the trail yet: %v\n", r.path, r.dirPath, err)
			} else {
				fmt.Fprintf(auditStderr, "auth: cannot rotate %s: %v\n", r.path, err)
			}
		}
	}
	if r.torn {
		// The half line keeps its own line, so that this one can be read.
		if n, err := r.f.Write([]byte{'\n'}); err != nil || n == 0 {
			return 0, err
		}
		r.size++
		r.torn = false
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	r.torn = n > 0 && n < len(p)
	return n, err
}

// rotate swaps in a new file. The new file is made first, under a spare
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
	r.f, r.size, r.limit, r.torn = f, 0, r.max, false
	if info, err := f.Stat(); err == nil {
		auditTrails.Lock()
		r.fID = info // the live file is another file now: a hard link is found by this one
		auditTrails.Unlock()
	}
	if r.replaced {
		r.replaced = false
		fmt.Fprintf(auditStderr, "auth: the directory of %s was replaced; the audit trail continues in the one now at %s\n", r.path, r.dirPath)
	}
	return nil
}

// followDir keeps the rotation at the configured path. dir is the directory
// that was opened, not its name: if that directory is moved aside or removed
// and another is put at the name while the service runs, dir still reaches
// the one that left, and a rotation done there would keep the whole trail
// where nobody looks for it, without a word. So before any other step the
// directory now at the name is opened and compared with the one held. The
// same one: nothing changes. Another one: it becomes dir and is counted
// (unheaded_auth_audit_directory_replaced_total), and the rotation goes on
// there, which puts the live file back at the configured path as it does for
// a live file that was removed; stderr says the trail continues there once
// that rotation has worked, and until then says the directory was replaced
// with each rotation that fails. Events written between the replacement and
// the rotation that works are in the directory that left, in the file that
// was live there; nothing moves them. None at the name (or one that cannot be
// opened): the rotation fails like any other, nothing changes, and events go
// on landing in the open file.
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
	auditTrails.Lock()
	r.dirID = at
	auditTrails.Unlock()
	r.replaced = true
	auditDirReplaced.Inc()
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

// Close implements io.Closer for one user: the file and the directory held
// for it close with the last one, and the file is then free to be opened
// anew. A Close with no user left is an error and closes nothing. After the
// last Close a Write is refused.
func (r *rotatingFile) Close() error {
	auditTrails.Lock()
	if r.users == 0 {
		auditTrails.Unlock()
		return fmt.Errorf("audit log %s: %w", r.path, fs.ErrClosed)
	}
	r.users--
	last := r.users == 0
	if last {
		auditTrails.open = slices.DeleteFunc(auditTrails.open, func(o *rotatingFile) bool { return o == r })
		auditFilesOpen.Set(float64(len(auditTrails.open)))
	}
	auditTrails.Unlock()
	if !last {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return errors.Join(r.f.Close(), r.dir.Close())
}

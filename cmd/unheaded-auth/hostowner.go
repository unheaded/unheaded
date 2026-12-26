// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// A host command run as root shares files with the issuer, which runs as an
// account of its own: the users file, the enrolment codes and the lock
// beside each. A file root leaves as root's own stops enrolment in the
// browser. So what root writes goes to the owner of the file it replaces
// or, when that is root or there is none, to the owner of the directory;
// where the directory is root's too, a host command refuses before it
// changes anything.
//
// The directory is the issuer's, so every name in it may be the issuer's
// doing: a link, or a file of root's renamed there. Root therefore follows
// no link in it, and gives away only a file it has itself just made, by its
// descriptor and while it is empty. What it finds under the lock's name and
// did not make is replaced, never given.

// These are variables so a test can play root without being it.
var (
	hostEUID = os.Geteuid
	// ownerOf is the owner of the name itself, not of what a link points
	// to; of a directory (path ends in "/."), of the directory.
	ownerOf = func(path string) (uid, gid int, err error) {
		st, err := os.Lstat(path)
		if err != nil {
			return 0, 0, err
		}
		return ownerIn(st)
	}
	fileOwner = func(f *os.File) (uid, gid int, err error) {
		st, err := f.Stat()
		if err != nil {
			return 0, 0, err
		}
		return ownerIn(st)
	}
	chownFile = func(f *os.File, uid, gid int) error { return f.Chown(uid, gid) }
)

func ownerIn(st os.FileInfo) (uid, gid int, err error) {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("%s: no owner known", st.Name())
	}
	return int(sys.Uid), int(sys.Gid), nil
}

var errRootsDirectory = errors.New("belongs to root, and the issuer runs as its own account, which could not use what root writes there; nothing was changed")

// ownerRule is who files at and beside a path are for.
type ownerRule func(path string) (uid, gid int, err error)

// dirOwner: the owner of the directory, refused when that is root.
func dirOwner(path string) (uid, gid int, err error) {
	dir := filepath.Dir(path)
	if uid, gid, err = ownerOf(dir + "/."); err != nil {
		return 0, 0, err
	}
	if uid == 0 {
		return 0, 0, fmt.Errorf("%s %w. Run first: chown -h unheaded-auth:unheaded-auth %s (compose: run this command in the issuer's container instead, docker exec -it unheaded-auth /app/unheaded-auth ...)", dir, errRootsDirectory, dir)
	}
	return uid, gid, nil
}

// issuerOwner: the owner the file has, unless that is root or there is no
// file; then dirOwner.
func issuerOwner(path string) (uid, gid int, err error) {
	if uid, gid, err = ownerOf(path); err == nil && uid != 0 {
		return uid, gid, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, 0, err
	}
	return dirOwner(path)
}

// checkHostWrite is asked by each host command before it writes at path.
func checkHostWrite(path string) error {
	if hostEUID() != 0 {
		return nil
	}
	_, _, err := issuerOwner(path)
	return err
}

// target is the account a file this process has just made is to be given
// to: only root can give, and only root needs to. Where that is root itself
// (the issuer's own process, run as root) the file stays root's.
func (rule ownerRule) target(path string) (uid, gid int, give bool, err error) {
	if hostEUID() != 0 {
		return 0, 0, false, nil
	}
	uid, gid, err = rule(path)
	if errors.Is(err, errRootsDirectory) {
		return 0, 0, false, nil
	}
	return uid, gid, err == nil, err
}

// openAsRoot opens a file the operator configured when this process is root,
// which follows a link only where root made it: in a directory that is
// root's. false: the caller opens it as anyone does.
func openAsRoot(path string) (*os.File, bool, error) {
	if hostEUID() != 0 {
		return nil, false, nil
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err == nil {
		return os.NewFile(uintptr(fd), path), true, nil
	}
	if !errors.Is(err, unix.ELOOP) {
		return nil, true, &os.PathError{Op: "open", Path: path, Err: err}
	}
	uid, _, err := ownerOf(filepath.Dir(path) + "/.")
	if err != nil {
		return nil, true, err
	}
	if uid != 0 {
		return nil, true, fmt.Errorf("%s is a link in a directory that is not root's: root does not follow it", path)
	}
	return nil, false, nil
}

// lockUsersFile takes an exclusive lock on a file beside path, so two
// writers (two host commands, or a command and the issuer's enrolment)
// never interleave a read and a write.
func lockUsersFile(path string) (func(), error) { return lockFor(path, issuerOwner) }

func lockFor(path string, rule ownerRule) (func(), error) {
	uid, gid, give, err := rule.target(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	dir, err := root.Open(".")
	_ = root.Close()
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	name := filepath.Base(path) + ".lock"
	wait, err := lockWait()
	if err != nil {
		return nil, err
	}
	until := time.Now().Add(wait)
	for range 10 {
		f, err := lockOnce(dir, name, uid, gid, give, until)
		if errors.Is(err, errLockHeld) {
			return nil, fmt.Errorf("%s %w after %s (%s); nothing was changed. Stop who holds it, then run this again: a command left at its prompt, or the issuer (systemctl stop unheaded-auth; compose: docker stop unheaded-auth)", name, err, wait, envLockWait)
		}
		if errors.Is(err, errLockMoved) {
			continue
		}
		if err != nil {
			if errors.Is(err, os.ErrPermission) || errors.Is(err, unix.ELOOP) {
				err = fmt.Errorf("%w (%s is another account's or a link; run: %s)", err, name, fixHint(path))
			}
			return nil, err
		}
		return func() { _ = f.Close() }, nil // closing the only descriptor unlocks
	}
	return nil, fmt.Errorf("%s keeps being replaced", name)
}

// errLockMoved: the name no longer means the file that was locked.
var errLockMoved = errors.New("the lock file was replaced")

// errLockHeld: another process holds the lock and did not let go in time.
var errLockHeld = errors.New("is still held")

// envLockWait is how long a command, or an enrolment, waits for a lock. It
// is bounded because the issuer can hold the lock for as long as it likes:
// a reset after a theft must say so rather than wait for the thief.
const envLockWait = "AUTH_LOCK_WAIT"

func lockWait() (time.Duration, error) {
	d, err := time.ParseDuration(envOr(envLockWait, "10s"))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s: want a duration such as 10s", envLockWait)
	}
	return d, nil
}

// flockUntil takes the lock on f, or gives up at until with errLockHeld and
// who holds it.
func flockUntil(f *os.File, until time.Time) error {
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			return err
		}
		if !time.Now().Before(until) {
			return fmt.Errorf("%w by %s", errLockHeld, lockHolder(f))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// lockHolder names the process the kernel says holds the flock on f. A
// process this one cannot see (the command runs in the issuer's container,
// the holder on the host) has no number here.
func lockHolder(f *os.File) string {
	const unknown = "a process this command cannot see"
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil {
		return unknown
	}
	id := fmt.Sprintf("%02x:%02x:%d", unix.Major(st.Dev), unix.Minor(st.Dev), st.Ino)
	raw, err := os.ReadFile("/proc/locks")
	if err != nil {
		return unknown
	}
	for _, line := range strings.Split(string(raw), "\n") {
		// 12: FLOCK  ADVISORY  WRITE 3466 00:2c:88333412 0 EOF; a waiter's
		// line has "->" in second place.
		v := strings.Fields(line)
		if len(v) < 6 || v[1] != "FLOCK" || v[5] != id {
			continue
		}
		pid, err := strconv.Atoi(v[4])
		if err != nil || pid <= 0 {
			return unknown
		}
		comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		return fmt.Sprintf("process %d (%q)", pid, strings.TrimSpace(string(comm))) // a process names itself: quoted
	}
	return unknown
}

// lockOnce opens or makes the lock called name in dir and locks it. When
// the lock must be another account's (give) and is not, or is no regular
// file, one of this process's own making takes its place.
func lockOnce(dir *os.File, name string, uid, gid int, give bool, until time.Time) (*os.File, error) {
	f, err := openIn(dir, name, unix.O_CREAT|unix.O_EXCL)
	made := err == nil
	if errors.Is(err, unix.EEXIST) {
		f, err = openIn(dir, name, 0)
	}
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil, errLockMoved
	case err != nil && give:
		// A link, a socket: nothing to wait for.
		return replaceLock(dir, name, uid, gid)
	case err != nil:
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	done := false
	defer func() {
		if !done {
			_ = f.Close()
		}
	}()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if made && give {
		if err := chownFile(f, uid, gid); err != nil {
			return nil, err
		}
	}
	if !st.Mode().IsRegular() {
		if give {
			return replaceLock(dir, name, uid, gid)
		}
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if err := flockUntil(f, until); err != nil {
		return nil, err
	}
	if err := stillNamed(dir, name, f); err != nil {
		return nil, err
	}
	if give && !made {
		has, _, err := fileOwner(f)
		if err != nil {
			return nil, err
		}
		if has != uid {
			// The old one is held until the new one is in place: who waits
			// on it finds the name moved and comes to the new one.
			return replaceLock(dir, name, uid, gid)
		}
	}
	done = true
	return f, nil
}

// replaceLock puts a new, locked, empty file of uid's at name.
func replaceLock(dir *os.File, name string, uid, gid int) (*os.File, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	tmp := "." + name + "-" + hex.EncodeToString(raw)
	f, err := openIn(dir, tmp, unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: tmp, Err: err}
	}
	err = chownFile(f, uid, gid)
	if err == nil {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
	}
	if err == nil {
		err = unix.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), name)
	}
	if err == nil {
		err = stillNamed(dir, name, f)
	}
	if err != nil {
		_ = unix.Unlinkat(int(dir.Fd()), tmp, 0)
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// openIn opens name in dir for reading and writing, never through a link.
func openIn(dir *os.File, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, flags|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func stillNamed(dir *os.File, name string, f *os.File) error {
	var at, open unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &open); err != nil {
		return err
	}
	err := unix.Fstatat(int(dir.Fd()), name, &at, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) || err == nil && (at.Dev != open.Dev || at.Ino != open.Ino) {
		return errLockMoved
	}
	return err
}

// fixHint is the command that mends the owner of path and its lock.
func fixHint(path string) string {
	if filepath.Base(path) == enrolCodesFile {
		return "sudo unheaded-auth user fix-owner --state-dir " + filepath.Dir(path)
	}
	return "sudo unheaded-auth user fix-owner --users-file " + path
}

// fixOwner is `user fix-owner`, run as root: the users file, the enrolment
// codes and their locks go to the owner of their directory. A path given
// as "" is left alone. Each file is read, checked to be what its name says
// and written anew, so nothing the issuer put there is handed to it.
func fixOwner(usersPath, stateDir string, stdout, stderr io.Writer) int {
	if hostEUID() != 0 {
		fmt.Fprintln(stderr, "unheaded-auth: user fix-owner gives files to another account: run it as root")
		return 2
	}
	fix := func(path string, content func() ([]byte, error)) bool {
		err := func() error {
			if _, _, err := dirOwner(path); err != nil {
				return err
			}
			unlock, err := lockFor(path, dirOwner)
			if err != nil {
				return err
			}
			defer unlock()
			if _, _, err := ownerOf(path); errors.Is(err, os.ErrNotExist) {
				return nil
			}
			raw, err := content()
			if err != nil {
				return err
			}
			return writeFileFor(path, "."+filepath.Base(path)+"-*", raw, dirOwner)
		}()
		if err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
			return false
		}
		fmt.Fprintf(stdout, "%s and its lock belong to the owner of %s\n", path, filepath.Dir(path))
		return true
	}
	if usersPath != "" && !fix(usersPath, func() ([]byte, error) {
		uf, err := readUsersFile(usersPath)
		if err != nil {
			return nil, err
		}
		return encodeUsersFile(uf)
	}) {
		return 1
	}
	if stateDir != "" {
		codes := filepath.Join(stateDir, enrolCodesFile)
		if !fix(codes, func() ([]byte, error) {
			m, err := readEnrolCodes(codes)
			if err != nil {
				return nil, err
			}
			return json.Marshal(m)
		}) {
			return 1
		}
	}
	return 0
}

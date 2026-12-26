// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// A host command run as root shares files with the issuer, which runs as an
// account of its own: the users file, the enrolment codes and the lock
// beside each. A file root leaves as root's own stops enrolment in the
// browser. So what root writes goes to the owner of the file it replaces
// or, when that is root or there is none, to the owner of the directory;
// where the directory is root's too, a host command refuses before it
// changes anything.

// hostEUID and ownerOf are variables so a test needs no root.
var (
	hostEUID = os.Geteuid
	ownerOf  = func(path string) (uid, gid int, err error) {
		st, err := os.Stat(path)
		if err != nil {
			return 0, 0, err
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, 0, fmt.Errorf("%s: no owner known", path)
		}
		return int(sys.Uid), int(sys.Gid), nil
	}
	chownFile = func(f *os.File, uid, gid int) error { return f.Chown(uid, gid) }
)

var errRootsDirectory = errors.New("belongs to root, and the issuer runs as its own account, which could not use what root writes there; nothing was changed")

// issuerOwner is the account that files at and beside path are for.
func issuerOwner(path string) (uid, gid int, err error) {
	if uid, gid, err = ownerOf(path); err == nil && uid != 0 {
		return uid, gid, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, 0, err
	}
	dir := filepath.Dir(path)
	if uid, gid, err = ownerOf(dir); err != nil {
		return 0, 0, err
	}
	if uid == 0 {
		return 0, 0, fmt.Errorf("%s %w. Run first: chown unheaded-auth:unheaded-auth %s (compose: run this command in the issuer's container instead, docker exec -it unheaded-auth /app/unheaded-auth ...)", dir, errRootsDirectory, dir)
	}
	return uid, gid, nil
}

// checkHostWrite is asked by each host command before it writes at path.
func checkHostWrite(path string) error {
	if hostEUID() != 0 {
		return nil
	}
	_, _, err := issuerOwner(path)
	return err
}

// giveToIssuer gives f, open and at or beside path, to the account path is
// for. Only root can, and only root needs to. Where that is root itself
// (the issuer's own process, run as root) the file stays root's.
func giveToIssuer(f *os.File, path string) error {
	if hostEUID() != 0 {
		return nil
	}
	uid, gid, err := issuerOwner(path)
	if errors.Is(err, errRootsDirectory) {
		return nil
	}
	if err != nil {
		return err
	}
	// The directory is the issuer's, so a name in it may be a link the
	// issuer made: only a regular file with one name is given away.
	st, err := f.Stat()
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !st.Mode().IsRegular() || sys.Nlink != 1 {
		return fmt.Errorf("%s is not a regular file with one name: not given to the issuer", f.Name())
	}
	return chownFile(f, uid, gid)
}

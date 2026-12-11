// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package champion

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Race-free sandbox writes (M-124, ADR-019 T-05; S-CHAMPION-HARDENING
// Phase 3). validatePath checks a path string; between that check and
// the open, a directory in the path can be swapped for a symlink. Every
// write therefore resolves its path again inside the kernel, relative to
// a directory fd of the sandbox root, with openat2 and
// RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS|RESOLVE_NO_MAGICLINKS: no component
// may be a symlink and none may leave the root, at the moment of the open.

const resolveBeneath = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

// openRoot opens dir as an O_PATH directory fd. The root itself is the
// operator's configured sandbox (validatePath resolved it); symlinks in
// its own path are followed, as validatePath does.
func openRoot(dir string) (int, error) {
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open sandbox root %s: %w", dir, err)
	}
	return fd, nil
}

// openRealRoot opens a root as openRoot does, for a read that has already
// resolved it: dir is a real path, so a link in it now is one the checks never
// saw, and the open refuses it.
func openRealRoot(dir string) (int, error) {
	how := unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, dir, &how)
	if err != nil {
		return -1, beneathError(dir, err)
	}
	return fd, nil
}

func closeFD(fd int) { _ = unix.Close(fd) }

// openBeneath opens rel (relative, no "..") under rootFD; see above.
func openBeneath(rootFD int, rel string, flags int, mode uint32) (*os.File, error) {
	if flags&unix.O_CREAT == 0 {
		mode = 0 // openat2 rejects a mode without O_CREAT (EINVAL)
	}
	how := unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW), // #nosec G115 -- open flags are small non-negative constants
		Mode:    uint64(mode),
		Resolve: resolveBeneath,
	}
	fd, err := unix.Openat2(rootFD, rel, &how)
	if err != nil {
		return nil, beneathError(rel, err)
	}
	return os.NewFile(uintptr(fd), rel), nil
}

// unlinkBeneath removes name, one path component, from the directory
// rootFD holds. unlinkat does not follow a final symlink.
func unlinkBeneath(rootFD int, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) {
		return fmt.Errorf("refusing to unlink %q", name)
	}
	if err := unix.Unlinkat(rootFD, name, 0); err != nil {
		return beneathError(name, err)
	}
	return nil
}

// mkdirAllBeneath creates every missing directory of relDir under rootFD
// one component at a time: each existing component is opened with the
// same resolve rules (a symlink refuses), each missing one is created
// with mkdirat in the directory fd just opened.
func mkdirAllBeneath(rootFD int, relDir string, mode uint32) error {
	relDir = filepath.Clean(relDir)
	if relDir == "." || relDir == "" {
		return nil
	}
	dirFD, err := unix.Dup(rootFD)
	if err != nil {
		return err
	}
	defer func() { closeFD(dirFD) }()
	for _, comp := range strings.Split(relDir, string(filepath.Separator)) {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("refusing path component %q", comp)
		}
		if err := unix.Mkdirat(dirFD, comp, mode); err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("create directory %s: %w", comp, err)
		}
		how := unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: resolveBeneath}
		next, err := unix.Openat2(dirFD, comp, &how)
		if err != nil {
			return beneathError(comp, err)
		}
		closeFD(dirFD)
		dirFD = next
	}
	return nil
}

// beneathError names why openat2 refused, so a refusal reads as one.
func beneathError(rel string, err error) error {
	switch {
	case errors.Is(err, unix.ELOOP):
		return fmt.Errorf("%s: refusing to follow a symlink inside the sandbox: %w", rel, err)
	case errors.Is(err, unix.EXDEV):
		return fmt.Errorf("%s: resolves outside the sandbox root: %w", rel, err)
	case errors.Is(err, unix.ENOTDIR):
		// O_NOFOLLOW|O_DIRECTORY on a symlink, or a file in the path.
		return fmt.Errorf("%s: a path component is not a directory (or is a symlink): %w", rel, err)
	}
	return fmt.Errorf("%s: %w", rel, err)
}

// replaceBeneath puts content at rel under rootFD without ever leaving it
// half written (review 2026-12-02, M3): a temporary file beside it, written,
// fsynced and given the old file's mode (0644 for a new one), then renamed
// over it, and the directory fsynced. A failure at any step removes the
// temporary file and leaves the old one as it was. An existing rel must be a
// regular file, read without following a link: a fifo, a symlink or a
// directory there is refused, as the open refused it before. fault, when
// set, fails the write after the temporary file is written (tests).
func replaceBeneath(rootFD int, rel, content string, create bool, fault func() error) error {
	dirRel, base := filepath.Dir(rel), filepath.Base(rel)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return fmt.Errorf("refusing to write %q", rel)
	}
	dirFD, err := openDirBeneath(rootFD, dirRel)
	if err != nil {
		return err
	}
	defer closeFD(dirFD)
	mode := uint32(0o644)
	var st unix.Stat_t
	switch err := unix.Fstatat(dirFD, base, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			return fmt.Errorf("%s: %w", rel, errNotRegular)
		}
		mode = st.Mode & 0o777 // never setuid, setgid or sticky on what the daemon writes (review 2026-12-07, F6)
	case errors.Is(err, unix.ENOENT):
		if !create {
			return fmt.Errorf("%s: %w", rel, os.ErrNotExist)
		}
	default:
		return beneathError(rel, err)
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	// A fixed-length name: one built from base would not fit beside a name
	// near NAME_MAX, and the file could then never be written (third review
	// of the executor, F5).
	tmp := ".zhen-tmp-" + hex.EncodeToString(rnd[:])
	fd, err := unix.Openat(dirFD, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return beneathError(tmp, err)
	}
	f := os.NewFile(uintptr(fd), tmp)
	fail := func(err error) error {
		_ = f.Close()
		_ = unix.Unlinkat(dirFD, tmp, 0)
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		return fail(err)
	}
	if fault != nil {
		if err := fault(); err != nil {
			return fail(err)
		}
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := unix.Fchmod(fd, mode); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = unix.Unlinkat(dirFD, tmp, 0)
		return err
	}
	if err := unix.Renameat(dirFD, tmp, dirFD, base); err != nil {
		_ = unix.Unlinkat(dirFD, tmp, 0)
		return beneathError(rel, err)
	}
	// The rename is durable once the directory is.
	if d, err := unix.Openat(dirFD, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
		_ = unix.Fsync(d)
		closeFD(d)
	}
	return nil
}

// openDirBeneath opens dirRel under rootFD as an O_PATH directory fd, with
// the same resolve rules as every open here; "." is the root itself.
func openDirBeneath(rootFD int, dirRel string) (int, error) {
	if dirRel == "." {
		return unix.Dup(rootFD)
	}
	how := unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: resolveBeneath}
	d, err := unix.Openat2(rootFD, dirRel, &how)
	if err != nil {
		return -1, beneathError(dirRel, err)
	}
	return d, nil
}

// removeRegularBeneath unlinks rel under rootFD: its directory is resolved
// beneath the root with no symlink, and rel itself must be a regular file,
// read without following a link (a revert removes only a file a write made).
func removeRegularBeneath(rootFD int, rel string) error {
	dirRel, base := filepath.Dir(rel), filepath.Base(rel)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return fmt.Errorf("refusing to remove %q", rel)
	}
	dirFD, err := openDirBeneath(rootFD, dirRel)
	if err != nil {
		return err
	}
	defer closeFD(dirFD)
	var st unix.Stat_t
	if err := unix.Fstatat(dirFD, base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return beneathError(rel, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("%s: %w", rel, errNotRegular)
	}
	if err := unlinkBeneath(dirFD, base); err != nil {
		return err
	}
	if d, err := unix.Openat(dirFD, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
		_ = unix.Fsync(d)
		closeFD(d)
	}
	return nil
}

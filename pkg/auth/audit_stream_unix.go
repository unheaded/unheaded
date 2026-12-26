// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build unix

package auth

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openAuditStream gives the audit logger a descriptor of its own on stream
// fd of this process (auditStreamFD: /dev/stdout, /dev/stderr, /dev/fd/N).
// It is a duplicate of the descriptor the process already holds, not a new
// open of the name: the same pipe, terminal, socket or file, with no path
// between the setting and the write, and it works where the name cannot be
// opened again (a socket, as stderr is under the journal; a pipe owned by
// another account). The logger closes its duplicate, never the stream.
//
// Nothing rotates and nothing else is opened. A write waits when whoever
// reads the stream does not, as any write to the service's output does: that
// is what logging to a stream means, and the reason a file is opened so that
// it cannot wait does not reach here.
//
// A descriptor that can hold no trail is refused here, at start, and not
// found out line by line: one that is not open for writing, a directory,
// and the null device, on which every line would be counted as written and
// none kept (/dev/null by name is refused for the same reason). A pipe, a
// terminal, a socket and a file are taken. With /dev/fd/N and nothing passed
// in on purpose, N is whatever the process opened first: the name is the
// operator's to get right.
func openAuditStream(path string, fd int) (*os.File, error) {
	syscall.ForkLock.RLock()
	dup, err := syscall.Dup(fd)
	if err == nil {
		syscall.CloseOnExec(dup)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, fmt.Errorf("audit log %s: descriptor %d of this process: %w", path, fd, err)
	}
	// Asked of the descriptor, before an *os.File holds it: os.File.Fd would
	// put the stream itself into blocking mode.
	flags, err := unix.FcntlInt(uintptr(dup), unix.F_GETFL, 0)
	f := os.NewFile(uintptr(dup), path)
	if f == nil {
		_ = syscall.Close(dup)
		return nil, fmt.Errorf("audit log %s: descriptor %d of this process cannot be used", path, fd)
	}
	if err == nil {
		err = streamCanBeATrail(path, f, flags)
	} else {
		err = fmt.Errorf("audit log %s: descriptor %d of this process: %w", path, fd, err)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// streamCanBeATrail refuses what openAuditStream's comment lists. flags are
// the descriptor's file status flags.
func streamCanBeATrail(path string, f *os.File, flags int) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("audit log %s: %w", path, err)
	}
	if info.IsDir() {
		return notATrail(path, "is a directory")
	}
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(info, null) {
		return notATrail(path, "is the null device")
	}
	if flags&unix.O_ACCMODE == unix.O_RDONLY {
		return notATrail(path, "is not open for writing")
	}
	return nil
}

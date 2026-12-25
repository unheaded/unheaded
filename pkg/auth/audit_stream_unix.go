// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build unix

package auth

import (
	"fmt"
	"os"
	"syscall"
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
	f := os.NewFile(uintptr(dup), path)
	if f == nil {
		return nil, fmt.Errorf("audit log %s: descriptor %d of this process cannot be used", path, fd)
	}
	return f, nil
}

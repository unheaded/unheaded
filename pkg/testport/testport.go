// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

// Package testport gives a test an address where nobody listens. A port that
// was only freed is soon some other test's server; this one stays bound, with
// nothing listening, until the test ends, so every connection is refused.
package testport

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// Port is a loopback TCP port the test holds.
type Port struct{ Addr string }

// share lets the port be bound twice by this user, by a socket that asks for
// it: the held one, which never listens, and a server of Listen.
func share(_, _ string, c syscall.RawConn) error {
	var err error
	if cerr := c.Control(func(fd uintptr) {
		err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
	}); cerr != nil {
		return cerr
	}
	return err
}

// Hold takes a port until the test ends.
func Hold(t testing.TB) *Port {
	t.Helper()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEPORT, 1); err != nil {
		t.Fatal(err)
	}
	if err := unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := unix.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	in := sa.(*unix.SockaddrInet4)
	return &Port{Addr: (&net.TCPAddr{IP: in.Addr[:], Port: in.Port}).String()}
}

// Listen starts to listen there, for a server that comes up late. When the
// listener is closed the port refuses again, and Listen may be called again.
func (p *Port) Listen() (net.Listener, error) {
	lc := net.ListenConfig{Control: share}
	return lc.Listen(context.Background(), "tcp", p.Addr)
}

// Server is a server on a held port, not started yet: once it is closed, its
// address refuses until the test ends.
func Server(t testing.TB, h http.Handler) *httptest.Server {
	t.Helper()
	l, err := Hold(t).Listen()
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(h)
	_ = s.Listener.Close()
	s.Listener = l
	return s
}

// Unheard is the address of a port that refuses every connection until the
// test ends.
func Unheard(t testing.TB) string {
	t.Helper()
	return Hold(t).Addr
}

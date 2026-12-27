// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package testport

import (
	"errors"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"
)

func refused(t *testing.T, addr string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err == nil {
		_ = c.Close()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("dial %s: %v, want refused", addr, err)
	}
}

// A server that was closed is gone for good: nobody takes its address.
func TestServer_IsGoneOnceClosed(t *testing.T) {
	s := Server(t, http.NotFoundHandler())
	s.Start()
	r, err := http.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	addr := s.Listener.Addr().String()
	s.Close()
	refused(t, addr)
	if l, err := net.Listen("tcp", addr); err == nil {
		_ = l.Close()
		t.Error("another server got the port of the closed one")
	}
}

// Nobody else gets the port while the test runs, asked for or by chance.
func TestUnheard_StaysTaken(t *testing.T) {
	addr := Unheard(t)
	refused(t, addr)
	if l, err := net.Listen("tcp", addr); !errors.Is(err, syscall.EADDRINUSE) {
		if err == nil {
			_ = l.Close()
		}
		t.Fatalf("another server got the held port: %v", err)
	}
	refused(t, addr)
}

func TestUnheard_IsFreeAfterTheTest(t *testing.T) {
	var addr string
	t.Run("holds", func(t *testing.T) { addr = Unheard(t) })
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("the port outlived the test that held it: %v", err)
	}
	_ = l.Close()
}

// A server comes up, goes, and comes up again on the same address.
func TestPort_Listen(t *testing.T) {
	p := Hold(t)
	for range 3 {
		refused(t, p.Addr)
		l, err := p.Listen()
		if err != nil {
			t.Fatal(err)
		}
		// Every connection reaches the server, none the socket that holds.
		for range 20 {
			c, err := net.DialTimeout("tcp", p.Addr, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			s, err := l.Accept()
			if err != nil {
				t.Fatal(err)
			}
			_, _ = c.Close(), s.Close()
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	refused(t, p.Addr)
}

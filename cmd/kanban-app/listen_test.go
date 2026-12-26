// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net"
	"net/http"
	"strings"
	"testing"
)

// freeAddr is an address of host with a port nobody holds now.
func freeAddr(t *testing.T, host string) string {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// The board listens on every address it is told, and on no other: 127.0.0.2
// is this host too, and only a listener on every interface answers there.
func TestBoardListensWhereItIsTold(t *testing.T) {
	a, b := freeAddr(t, "127.0.0.1"), freeAddr(t, "127.0.0.3")
	s := newServerOnGate(Config{Port: "1", Listen: []string{a, b}}, newWellGate())
	lns, err := s.listen()
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- s.serve(lns) }()
	for _, addr := range []string{a, b} {
		resp, err := http.Get("http://" + addr + "/health")
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: /health = %d", addr, resp.StatusCode)
		}
	}
	_, port, _ := net.SplitHostPort(a)
	if c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.2", port)); err == nil {
		_ = c.Close()
		t.Error("the board answers on an address it was not told")
	}
	s.cancel()
	_ = s.httpServer.Close()
	<-ended
}

// An address that is taken stops the start, whichever of the list it is.
func TestBoardStartsOnAllOrNone(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	free, taken := freeAddr(t, "127.0.0.1"), l.Addr().String()
	s := newServerOnGate(Config{Listen: []string{free, taken}}, newWellGate())
	defer s.cancel()
	if _, err := s.listen(); err == nil || !strings.Contains(err.Error(), taken) {
		t.Fatalf("err = %v, want one naming %s", err, taken)
	}
	if c, err := net.Dial("tcp", free); err == nil {
		_ = c.Close()
		t.Error("the free address was left open")
	}
}

func TestBoardListensOnEveryInterfaceByDefault(t *testing.T) {
	if got := (Config{Port: "20001"}).listenAddrs(); len(got) != 1 || got[0] != ":20001" {
		t.Fatalf("listenAddrs = %q, want :20001", got)
	}
}

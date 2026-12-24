// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package sessions

import (
	"net"
	"testing"
	"time"
)

// A Well that accepts and then says nothing (a frozen server, a proxy with
// nothing behind it) costs a front one limit, at the start and at each try
// after it, and does not hold the caller for ever.
func TestConnectWellStore_ASilentWellCostsOneLimit(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	old := wellIOTimeout
	wellIOTimeout = 200 * time.Millisecond
	t.Cleanup(func() { wellIOTimeout = old })
	t.Setenv("WELL_HOST", host)
	t.Setenv("WELL_PORT", port)
	t.Setenv("AUTH_SESSION_WELL_PASSWORD", "not-a-password")
	t.Setenv("AUTH_SESSION_WELL_SSLMODE", "require") // to this host alone

	for name, open := range map[string]func() error{
		"front": func() error { _, err := connectWellStore(t.Context(), "tyrin"); return err },
		"command line": func() error {
			t.Setenv("AUTH_WELL_PASSWORD", "not-a-password")
			t.Setenv("WELL_SSLMODE", "require")
			_, err := OpenWellAdmin(t.Context())
			return err
		},
	} {
		done := make(chan error, 1)
		start := time.Now()
		go func() { done <- open() }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: a silent Well was taken for one", name)
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("%s: %s", name, took)
			}
		case <-time.After(3 * time.Second):
			t.Errorf("%s: still waiting after 3s", name)
		}
	}
}

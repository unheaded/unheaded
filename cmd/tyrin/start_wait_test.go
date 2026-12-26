// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/verdict"
	"unheaded/pkg/database"
)

// A Well that is not up yet is waited for, not failed on: the port's proxy
// here accepts and closes, as docker's does before the database runs. A stop
// while it waits is a clean end.
func TestServeWaitsForTheWell(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	dials := make(chan struct{}, 64)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
			dials <- struct{}{}
		}
	}()
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("TYRIN_STORE", "well")
	t.Setenv("TYRIN_LISTEN", "127.0.0.1:0")
	t.Setenv("WELL_HOST", "127.0.0.1")
	t.Setenv("WELL_PORT", fmt.Sprint(ln.Addr().(*net.TCPAddr).Port))
	t.Setenv("WELL_SSLROOTCERT", "")
	t.Setenv("TYRIN_WELL_SSLMODE", "disable")
	t.Setenv("TYRIN_WELL_PASSWORD", "x")
	t.Setenv(database.EnvStartWait, "1h")
	cat, err := verdict.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- serve(cat) }()
	seen := 0
	limit := time.After(30 * time.Second)
	for seen < 2 {
		select {
		case <-dials:
			seen++
		case err := <-ended:
			t.Fatalf("serve ended after %d tries: %v", seen, err)
		case <-limit:
			t.Fatalf("%d tries in 30s, want a second one", seen)
		}
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("stopped while waiting: %v, want no error", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting after SIGTERM")
	}
}

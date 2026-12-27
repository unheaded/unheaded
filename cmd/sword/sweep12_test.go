// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// A taken port ended the program with exit 0, which Restart=on-failure
// leaves down.
func TestServeReturnsTheListenError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	log := zerolog.Nop()
	srv := &http.Server{Addr: l.Addr().String(), ReadHeaderTimeout: time.Second}
	if err := serve(context.Background(), srv, &log); err == nil {
		t.Fatal("serve on a taken port returned nil")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv = &http.Server{Addr: "127.0.0.1:0", ReadHeaderTimeout: time.Second}
	if err := serve(ctx, srv, &log); err != nil {
		t.Fatalf("an ordinary stop: %v", err)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The handler ends on a message over the limit; the connection ends with it.
func TestHandleWsClosesTheConnection(t *testing.T) {
	hub := newHub()
	srv := httptest.NewServer(http.HandlerFunc(hub.handleWs))
	defer srv.Close()
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	defer resp.Body.Close()
	// The header alone says one byte over the limit: nothing is left unread,
	// so the end is an EOF and not a reset.
	nc := conn.NetConn()
	if _, err := nc.Write([]byte{0x82, 0xFF, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	if err := nc.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, nc); err != nil && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("the bridge left the connection open: %v", err)
	}
}

// A socket this account may not connect to is another account's listener.
func TestListenUnixKeepsASocketItCannotReach(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may connect to any socket")
	}
	p := filepath.Join(t.TempDir(), "bridge.sock")
	l, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if l2, err := listenUnix(p); err == nil {
		_ = l2.Close()
		t.Fatal("took the socket of a live listener")
	}
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("the live socket was removed: %v", err)
	}
}

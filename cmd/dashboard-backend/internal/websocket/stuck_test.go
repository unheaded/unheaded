// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package websocket

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A client that cannot be written to is let go. Its writer used to end alone:
// the client kept its place among -max-connections, unserved, for as long
// as it sent something.
func TestWritePump_AFailedWriteEndsTheClient(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WriteTimeout = 20 * time.Millisecond
	srv, err := NewServer(cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ours, theirs := net.Pipe() // nobody reads theirs: every write times out
	defer theirs.Close()
	c := &Client{id: "stuck", conn: ours, server: srv, send: make(chan []byte, 1)}
	srv.register <- c
	srv.wg.Add(2)
	go srv.clientWritePump(c)
	go srv.clientReadPump(c)
	if !waitForCount(srv, 1) {
		t.Fatal("the client did not register")
	}
	srv.Broadcast([]byte(`{}`))
	for deadline := time.Now().Add(20 * time.Second); srv.ConnectionCount() != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the client is still counted 20 s after its write failed")
		}
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A handshake that finishes as the server stops has nobody to register it.
func TestHandleWebSocket_AHandshakeDuringShutdownEnds(t *testing.T) {
	srv, err := NewServer(DefaultConfig(), discardLogger()) // no hub: nothing takes a registration
	if err != nil {
		t.Fatal(err)
	}
	opened, closed := make(chan struct{}), make(chan struct{})
	returned := make(chan struct{})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		srv.HandleWebSocketWith(w, r, func() func() {
			close(opened)
			return func() { close(closed) }
		})
	}))
	defer hs.Close()
	conn := dialWS(t, wsURL(hs))
	defer conn.Close()
	<-opened
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	for what, ch := range map[string]chan struct{}{"the handler": returned, "the subscription": closed} {
		select {
		case <-ch:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s is still held 20 s after the shutdown", what)
		}
	}
}

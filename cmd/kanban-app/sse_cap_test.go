// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Open streams were bounded only by the per-address rate limit (120/min),
// and each holds a goroutine and a channel for as long as the client keeps
// it open. Past maxSSEClients a new stream is refused.
func TestHandleSSE_RefusesPastTheCap(t *testing.T) {
	server := NewServer(Config{Port: "0"})
	t.Cleanup(func() {
		if server.store != nil {
			server.store.Close()
		}
	})
	server.sseMu.Lock()
	for i := 0; i < maxSSEClients; i++ {
		server.sseClients[make(chan []byte)] = true
	}
	server.sseMu.Unlock()

	w := httptest.NewRecorder()
	server.handleSSE(w, httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("stream past the cap: %d, want 503", w.Code)
	}
	server.sseMu.RLock()
	n := len(server.sseClients)
	server.sseMu.RUnlock()
	if n != maxSSEClients {
		t.Fatalf("clients = %d after a refused stream, want %d", n, maxSSEClients)
	}
}

// Whether a caller may read the cards is asked when a stream opens and not
// again, so each stream ends and the page opens another (ADR-168; review T4).
func TestHandleSSE_EndsAndSaysSo(t *testing.T) {
	server := NewServer(Config{Port: "0"})
	t.Cleanup(server.cancel)
	server.streamLife = 50 * time.Millisecond
	w, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(done)
		server.handleSSE(w, httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil))
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the stream did not end")
	}
	if !strings.HasSuffix(w.Body.String(), streamEnds) {
		t.Errorf("it does not end with %q", streamEnds)
	}
	server.sseMu.RLock()
	defer server.sseMu.RUnlock()
	if len(server.sseClients) != 0 {
		t.Errorf("%d clients left", len(server.sseClients))
	}
}

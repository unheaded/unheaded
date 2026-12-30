// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/auth"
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

// A stream asks again whether its caller may read the cards, and ends when not
// (ADR-168; reviews T4 and M2).
func TestHandleSSE_EndsWhenItsCallerMayNoLonger(t *testing.T) {
	server := NewServer(Config{Port: "0"})
	t.Cleanup(server.cancel)
	server.streamCheck = 20 * time.Millisecond
	var asked atomic.Int32
	server.guard = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsRecheck(r) {
			t.Error("a recheck that does not say so")
		}
		if asked.Add(1) < 3 {
			auth.StopRecheck(nil).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.handleSSE(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil))
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the stream did not end")
	}
	if n := asked.Load(); n != 3 {
		t.Errorf("asked %d times, want 3: two that pass and the refusal", n)
	}
	server.sseMu.RLock()
	defer server.sseMu.RUnlock()
	if len(server.sseClients) != 0 {
		t.Errorf("%d clients left", len(server.sseClients))
	}
}

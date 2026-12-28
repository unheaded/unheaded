// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package lifecycle

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// newTestServer creates an http.Server listening on a random port.
// Returns the server and a function to confirm it is serving.
func newTestServer(t *testing.T) (*http.Server, string) {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()

	srv := &http.Server{
		Addr:    addr,
		Handler: mux,
	}

	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			t.Errorf("serve: %v", err)
		}
	}()

	return srv, addr
}

// stopWith signals this process until done closes. The test holds the signal
// too: one that comes before WaitForShutdown listens would end the process.
func stopWith(t *testing.T, sig syscall.Signal, done <-chan struct{}) {
	t.Helper()
	held := make(chan os.Signal, 1)
	signal.Notify(held, sig)
	defer signal.Stop(held)
	deadline := time.After(30 * time.Second)
	for {
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
			return
		case <-deadline:
			t.Fatalf("WaitForShutdown did not return after %v", sig)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestWaitForShutdown_SIGINT(t *testing.T) {
	srv, addr := newTestServer(t)

	// Verify server is alive before shutdown.
	resp, err := http.Get("http://" + addr + "/health")
	if err != nil {
		t.Fatalf("health check before shutdown: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /health, got %d", resp.StatusCode)
	}

	var cleanupCalled atomic.Int32
	done := make(chan struct{})

	go func() {
		WaitForShutdown(srv, 5*time.Second, func() {
			cleanupCalled.Add(1)
		})
		close(done)
	}()

	stopWith(t, syscall.SIGINT, done)

	if got := cleanupCalled.Load(); got != 1 {
		t.Errorf("expected cleanup called 1 time, got %d", got)
	}

	// Server should no longer accept connections.
	resp, getErr := http.Get("http://" + addr + "/health")
	if getErr == nil {
		_ = resp.Body.Close()
		t.Error("expected error connecting to shut-down server")
	}
}

func TestWaitForShutdown_SIGTERM(t *testing.T) {
	srv, _ := newTestServer(t)

	done := make(chan struct{})
	go func() {
		WaitForShutdown(srv, 5*time.Second)
		close(done)
	}()

	stopWith(t, syscall.SIGTERM, done)
}

func TestWaitForShutdown_MultipleCleanupFuncs(t *testing.T) {
	srv, _ := newTestServer(t)

	var mu sync.Mutex
	var order []int

	done := make(chan struct{})
	go func() {
		WaitForShutdown(srv, 5*time.Second,
			func() {
				mu.Lock()
				order = append(order, 1)
				mu.Unlock()
			},
			func() {
				mu.Lock()
				order = append(order, 2)
				mu.Unlock()
			},
			func() {
				mu.Lock()
				order = append(order, 3)
				mu.Unlock()
			},
		)
		close(done)
	}()

	stopWith(t, syscall.SIGINT, done)

	mu.Lock()
	defer mu.Unlock()

	if len(order) != 3 {
		t.Fatalf("expected 3 cleanup calls, got %d", len(order))
	}
	// Verify cleanup functions run in order.
	for i, v := range order {
		if v != i+1 {
			t.Errorf("cleanup order[%d] = %d, want %d", i, v, i+1)
		}
	}
}

func TestWaitForShutdown_NoCleanup(t *testing.T) {
	srv, _ := newTestServer(t)

	done := make(chan struct{})
	go func() {
		WaitForShutdown(srv, 5*time.Second)
		close(done)
	}()

	stopWith(t, syscall.SIGINT, done)
}

func TestWaitForShutdown_TimeoutExceeded(t *testing.T) {
	// Create a server with a handler that blocks longer than the shutdown timeout.
	mux := http.NewServeMux()
	holdOpen, inHandler := make(chan struct{}), make(chan struct{})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		close(inHandler)
		<-holdOpen // block until test releases
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()

	srv := &http.Server{Handler: mux}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			t.Errorf("serve: %v", err)
		}
	}()

	// Start a long-running request to keep a connection active during shutdown.
	go func() {
		client := &http.Client{Timeout: 0}
		//nolint:errcheck,bodyclose // body close is irrelevant — connection
		// is killed by server shutdown, and this goroutine intentionally
		// has no synchronization back to the test
		resp, err := client.Get("http://" + addr + "/slow")
		if err == nil && resp != nil {
			_ = resp.Body.Close()
		}
	}()
	<-inHandler

	var cleanupRan atomic.Int32
	done := make(chan struct{})
	go func() {
		// Use a very short timeout so Shutdown returns quickly with an error.
		WaitForShutdown(srv, 100*time.Millisecond, func() {
			cleanupRan.Add(1)
		})
		close(done)
	}()

	stopWith(t, syscall.SIGINT, done)

	// Cleanup should still run even when shutdown times out.
	if cleanupRan.Load() != 1 {
		t.Error("cleanup should run even after timeout")
	}

	// Release the blocked handler.
	close(holdOpen)
}

func TestWaitForShutdown_AlreadyShutdownServer(t *testing.T) {
	srv, _ := newTestServer(t)

	// Shut the server down before WaitForShutdown runs.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("pre-shutdown: %v", err)
	}

	var cleanupRan atomic.Int32
	done := make(chan struct{})
	go func() {
		WaitForShutdown(srv, 5*time.Second, func() {
			cleanupRan.Add(1)
		})
		close(done)
	}()

	stopWith(t, syscall.SIGINT, done)

	// Cleanup runs regardless of server state.
	if cleanupRan.Load() != 1 {
		t.Error("cleanup should run even when server was already shut down")
	}
}

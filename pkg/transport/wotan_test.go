// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package transport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeWotan approves every join; it takes a message unless down.
func fakeWotan(t *testing.T) (url string, down *atomic.Bool) {
	t.Helper()
	down = new(atomic.Bool)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/subscribe") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"subscriber":{"subscriber_id":"00000000-0000-0000-0000-000000000001","topic":"t","display_name":"x","status":"approved"}}`))
			return
		}
		if down.Load() {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"message_id":"m","topic":"t"}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, down
}

// The process's one Wotan client streams over gRPC (ADR-147 Phase 7): both
// addresses give a client; an empty gRPC address is refused by name.
func TestNewWotanClient(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WotanHTTPAddr, _ = fakeWotan(t)
	cfg.WotanGRPCAddr = "127.0.0.1:1" // nothing listens: the client starts degraded
	c, err := NewWotanClient(cfg)
	if err != nil {
		t.Fatalf("NewWotanClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	// A client with no gRPC address refuses to stream (ErrNoStreamTransport).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := c.Subscribe(ctx, "t", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StreamMessages(ctx, "t"); err != nil {
		t.Errorf("StreamMessages: %v, want a gRPC stream that keeps trying", err)
	}

	cfg.WotanGRPCAddr = ""
	if _, err := NewWotanClient(cfg); err == nil || !strings.Contains(err.Error(), "WOTAN_GRPC_ADDR") {
		t.Fatalf("empty gRPC address: err = %v, want one naming WOTAN_GRPC_ADDR", err)
	}

	cfg = DefaultConfig()
	cfg.WotanHTTPAddr = ""
	if _, err := NewWotanClient(cfg); err == nil {
		t.Fatal("empty HTTP address: no error")
	}
}

// A failed publish marks the connection unhealthy and the next good one
// takes that back.
func TestHTTPConnection_HealthFollowsPublish(t *testing.T) {
	url, down := fakeWotan(t)
	hc, err := wrapForTest(url)
	if err != nil {
		t.Fatal(err)
	}
	defer hc.Close()
	ctx := context.Background()
	if _, err := hc.client.Subscribe(ctx, "t", "x"); err != nil {
		t.Fatal(err)
	}
	for _, d := range []bool{false, true, false} {
		down.Store(d)
		if err := hc.Publish(ctx, "t", []byte("m")); (err != nil) != d || hc.Healthy() == d {
			t.Errorf("Wotan down %v: err %v, healthy %v", d, err, hc.Healthy())
		}
	}
}

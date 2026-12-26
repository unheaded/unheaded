// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net/http"
	"testing"
)

// A probe that shares an address with a client past its limit still gets the
// board's own answer, through the handler the board serves.
func TestABusyClientLeavesTheProbesAnswered(t *testing.T) {
	g := newWellGate()
	g.attach(&pingStore{ask: func(context.Context) error { return nil }})
	get := boardOnGate(t, g)
	limited := false
	for i := 0; i < 200 && !limited; i++ {
		code, _ := get("/api/v1/tasks")
		limited = code == http.StatusTooManyRequests
	}
	if !limited {
		t.Fatal("200 requests at once were not limited")
	}
	for _, p := range []string{"/health", "/ready", "/metrics"} {
		if code, _ := get(p); code != http.StatusOK {
			t.Errorf("%s = %d while its address is limited, want 200", p, code)
		}
	}
	// The exemption is the path itself, not everything that begins with it.
	if code, _ := get("/ready/x"); code != http.StatusTooManyRequests {
		t.Errorf("/ready/x = %d, want 429", code)
	}
}

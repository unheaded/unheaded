// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"unheaded/services/gateway/config"
)

// L8: a proxy may add its own header line rather than join the client's, and
// a client's line comes first. All lines are one list, read from the nearest
// hop, so the client's own line cannot decide the answer.
func TestClientIP_ReadsEveryForwardedLine(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "192.0.2.1:443"
	r.Header.Add("X-Forwarded-For", "203.0.113.66")
	r.Header.Add("X-Forwarded-For", "198.51.100.7")
	if got := ClientIP(r, TrustedProxySet([]string{"192.0.2.1"})); got != "198.51.100.7" {
		t.Fatalf("ClientIP = %q, want the address the proxy saw", got)
	}
}

// trusted_proxies takes networks as well as addresses.
func TestClientIP_TrustedNetwork(t *testing.T) {
	trusted := TrustedProxySet([]string{"192.0.2.0/24", "2001:db8:ff::/48"})
	for _, peer := range []string{"192.0.2.77:443", "[2001:db8:ff::1]:443"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-For", "203.0.113.66, 198.51.100.7, 192.0.2.9")
		if got := ClientIP(r, trusted); got != "198.51.100.7" {
			t.Errorf("peer %s: %q, want the nearest hop that is no proxy", peer, got)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "192.0.3.1:443"
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	if got := ClientIP(r, trusted); got != "192.0.3.1" {
		t.Errorf("a peer outside the network was believed: %q", got)
	}
}

// A subscriber picks its IPv6 address from a whole network, so the network is
// what has the bucket (ADR-168 D3).
func TestRateLimiter_CountsAnIPv6Network(t *testing.T) {
	for _, tt := range []struct {
		name   string
		prefix int
		second int
	}{
		{"by /64 unless told otherwise", 0, http.StatusTooManyRequests},
		{"by address when the host says 128", 128, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rl := NewRateLimiter(&config.RateLimitConfig{Enabled: true, BurstSize: 1, CleanupPeriod: time.Hour, ClientIPv6Prefix: tt.prefix}, testLogger(), nil)
			defer rl.Stop()
			h := rl.Handler(okHandler())
			for i, want := range []int{http.StatusOK, tt.second} {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.RemoteAddr = []string{"[2001:db8:1:2::1]:1", "[2001:db8:1:2::2]:1"}[i]
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("request %d: %d, want %d", i+1, w.Code, want)
				}
			}
		})
	}
}

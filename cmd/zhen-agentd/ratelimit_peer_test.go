// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"net/http/httptest"
	"testing"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
)

// The limiter runs before auth, so what names a client must not be something
// the client wrote. Two requests from one peer are one client.
func TestClientIP_IgnoresForwardedHeaders(t *testing.T) {
	first := httptest.NewRequest("GET", "/", nil)
	first.RemoteAddr = "192.0.2.10:4000"
	first.Header.Set("X-Forwarded-For", "198.51.100.1")
	second := httptest.NewRequest("GET", "/", nil)
	second.RemoteAddr = "192.0.2.10:4001"
	second.Header.Set("X-Forwarded-For", "198.51.100.2")

	var nobody httputil.Proxies
	if clientIP(first, nobody) != "192.0.2.10" || clientIP(second, nobody) != "192.0.2.10" {
		t.Fatalf("got %q and %q, want the peer for both", clientIP(first, nobody), clientIP(second, nobody))
	}
}

// Behind a declared proxy each client has a bucket, and the gate's records
// name the client beside the peer.
func TestClientIP_BehindADeclaredProxy(t *testing.T) {
	proxies, err := httputil.ParseTrustedProxies("192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/api/v1/whoami", nil)
	r.RemoteAddr = "192.0.2.10:4000"
	r.Header.Set("X-Forwarded-For", "2001:db8:0:1::42")
	if got := clientIP(r, proxies); got != "2001:db8:0:1::/64" {
		t.Errorf("limiter keyed on %q, want the client's /64", got)
	}
	var got auth.AuditEvent
	gate := newPersonGate("zhen-agentd", nil, nil, func(e auth.AuditEvent) { got = e })
	gate.proxies = proxies
	gate.refuse(httptest.NewRecorder(), r, "somebody")
	if got.IP != "192.0.2.10" || got.Client != "2001:db8:0:1::42" || got.Via != "trusted" {
		t.Errorf("record: ip %q client %q via %q", got.IP, got.Client, got.Via)
	}
}

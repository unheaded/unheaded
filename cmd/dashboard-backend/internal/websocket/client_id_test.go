// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package websocket

import (
	"net/http/httptest"
	"testing"
	"time"

	"unheaded/pkg/httputil"
)

// Behind a proxy every connection has the proxy's address: the id names the
// client the proxy named, and only a declared proxy is believed.
func TestClientID_NamesTheClient(t *testing.T) {
	proxies, err := httputil.ParseTrustedProxies("172.28.1.200")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0)
	for peer, want := range map[string]string{
		"172.28.1.200:4000": "203.0.113.9-trusted-1700000000-7",
		"192.0.2.1:4000":    "192.0.2.1-unknown-1700000000-7",
	} {
		r := httptest.NewRequest("GET", "/ws", nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		if got := clientID(httputil.ClientAddr(r, proxies), at, 7); got != want {
			t.Errorf("%s: %q, want %q", peer, got, want)
		}
	}
}

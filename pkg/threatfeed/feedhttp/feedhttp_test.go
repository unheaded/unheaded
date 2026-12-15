// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package feedhttp

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/metrics"
)

// A feed's server chooses its TLS (S-CNSA-NOW Step 114): one that stops at
// TLS 1.2 still answers, and its handshake is counted as outbound.
func TestFeedOverTLS12IsCounted(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("feed")) }))
	srv.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	u, c, err := NewClient(srv.URL, 5*time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	c.Transport.(*http.Transport).TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	resp, err := c.Get(u.String())
	if err != nil {
		t.Fatalf("a TLS 1.2 feed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.TLS.Version != tls.VersionTLS12 {
		t.Fatalf("version %#x", resp.TLS.Version)
	}
	var b bytes.Buffer
	if err := metrics.DefaultRegistry.Gather(&b); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(line, "unheaded_tls_handshakes_total{") && strings.Contains(line, `profile="outbound"`) &&
			strings.Contains(line, `role="client"`) && strings.Contains(line, `version="1.2"`) && strings.Contains(line, `verdict="ok"`) {
			return
		}
	}
	t.Error("the feed's handshake was not counted")
}

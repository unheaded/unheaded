// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package feedhttp

import (
	"bytes"
	"crypto/tls"
	"io"
	"log"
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

func TestNewClientTakesHTTPSWithAHost(t *testing.T) {
	for _, c := range []struct {
		url       string
		allowHTTP bool
		ok        bool
	}{
		{"https://feed.example/x", false, true}, {"http://feed.example/x", false, false}, {"http://feed.example/x", true, true},
		{"https:///x", false, false}, {"ftp://feed.example/x", true, false}, {"file:///etc/hostname", true, false}, {"%", false, false},
	} {
		if _, _, err := NewClient(c.url, time.Second, c.allowHTTP); (err == nil) != c.ok {
			t.Errorf("%s (http allowed: %v): %v", c.url, c.allowHTTP, err)
		}
	}
	if _, c, err := NewClient("https://feed.example/", 7*time.Second, false); err != nil || c.Timeout != 7*time.Second {
		t.Errorf("a client without its time limit: %+v, %v", c, err)
	}
}

// A redirect stays on the scheme, and there are only so many of them.
func TestRedirectsAreBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https"+strings.TrimPrefix(r.URL.Query().Get("to"), "http"), http.StatusFound)
	}))
	defer srv.Close()
	hops := 0
	ring := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops++
		http.Redirect(w, r, "/again", http.StatusFound)
	}))
	defer ring.Close()
	for name, url := range map[string]string{"redirect to https refused": srv.URL + "?to=http://127.0.0.1:1/", "too many redirects": ring.URL} {
		u, c, err := NewClient(url, 30*time.Second, true)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Get(u.String())
		if err == nil {
			_ = resp.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%v, want %q", err, name)
		}
	}
	if hops != 5 {
		t.Errorf("%d requests to a feed that redirects to itself, want 5", hops)
	}
}

// TLS 1.1 is under the floor.
func TestFeedOverTLS11IsRefused(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}
	srv.StartTLS()
	defer srv.Close()
	u, c, err := NewClient(srv.URL, 30*time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	c.Transport.(*http.Transport).TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	if resp, err := c.Get(u.String()); err == nil {
		_ = resp.Body.Close()
		t.Errorf("taken over TLS %#x", resp.TLS.Version)
	}
}

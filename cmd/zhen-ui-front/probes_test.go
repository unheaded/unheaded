// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// TestTLSSideNeverForwardsTheProbes: the app's readiness and metrics are for
// this host, whatever a browser calls them and whoever is logged in.
func TestTLSSideNeverForwardsTheProbes(t *testing.T) {
	app := startApp(t, 0o660)
	f := startFront(t, app.socket, nil)
	for _, target := range []string{"/ready", "/metrics", "/metrics?x=1", "//metrics", "/./metrics", "/x/../metrics", "/metrics/", "/%6detrics", "/%2e/ready", "/ready/."} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions} {
			req, err := http.NewRequest(method, "https://"+f.addr+target, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "localhost"
			resp, err := f.client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s: %d, want 404", method, target, resp.StatusCode)
			}
		}
	}
	if app.count() != 0 {
		t.Errorf("the app was asked %d times, at last for %s", app.count(), app.last(t).Path)
	}
	// Another path with the word in it is the app's to answer.
	resp, err := f.client().Get("https://" + f.addr + "/static/metrics")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if app.count() != 1 {
		t.Error("/static/metrics did not reach the app")
	}
}

// probeApp is an app whose every answer is h's.
func probeApp(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	socket := filepath.Join(socketDir(t), "app.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(socket, 0o660); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return socket
}

func opsFor(t *testing.T, socket string) string {
	t.Helper()
	f := newFront(config{socket: socket, timeout: time.Minute, maxBody: defaultMaxBody, maxConns: 1}, zerolog.Nop())
	return newLocalServer(t, f.opsHandler())
}

func TestOpsProxiesTheAppsProbes(t *testing.T) {
	var got []*http.Request
	status, body := http.StatusOK, []byte("x 1\n")
	ops := opsFor(t, probeApp(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r)
		w.Header().Set("Set-Cookie", "sid=1")
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	ask := func(method, target string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, ops+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Unheaded-User", "stevie")
		req.Header.Set(clientAddrHeader, "203.0.113.7")
		req.Header.Set("Cookie", "a=b")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, b
	}
	for target, want := range map[string]string{"/app/ready": "application/json", "/app/metrics": "text/plain; version=0.0.4; charset=utf-8"} {
		got = nil
		resp, b := ask(http.MethodGet, target)
		if resp.StatusCode != http.StatusOK || !bytes.Equal(b, body) || resp.Header.Get("Content-Type") != want {
			t.Errorf("%s: %d %q %q", target, resp.StatusCode, resp.Header.Get("Content-Type"), b)
		}
		if resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("Location") != "" {
			t.Errorf("%s: a header of the app's came through: %v", target, resp.Header)
		}
		if len(got) != 1 || got[0].URL.Path != strings.TrimPrefix(target, "/app") || got[0].Method != http.MethodGet {
			t.Fatalf("%s: the app was asked %v", target, got)
		}
		for name := range got[0].Header {
			if strings.HasPrefix(name, "X-") || name == "Cookie" {
				t.Errorf("%s: the app was sent %s", target, name)
			}
		}
	}
	// The rest of the app is not on this listener, and the two only read.
	got = nil
	for target, want := range map[string]int{"GET /app/health": 404, "GET /app/": 404, "GET /app/ready/x": 404, "POST /app/ready": 405, "POST /app/metrics": 405} {
		method, path, _ := strings.Cut(target, " ")
		if resp, _ := ask(method, path); resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", target, resp.StatusCode, want)
		}
	}
	if len(got) != 0 {
		t.Errorf("the app was asked for %s", got[0].URL.Path)
	}
	// An app that is not ready says so; any other status is no answer.
	for _, c := range []struct{ app, ready, metrics int }{{503, 503, 502}, {404, 502, 502}, {401, 502, 502}, {302, 502, 502}, {500, 502, 502}} {
		status = c.app
		if resp, _ := ask(http.MethodGet, "/app/ready"); resp.StatusCode != c.ready {
			t.Errorf("ready, the app says %d: %d, want %d", c.app, resp.StatusCode, c.ready)
		}
		if resp, _ := ask(http.MethodGet, "/app/metrics"); resp.StatusCode != c.metrics {
			t.Errorf("metrics, the app says %d: %d, want %d", c.app, resp.StatusCode, c.metrics)
		}
	}
	// 4 MiB and no more.
	status, body = http.StatusOK, bytes.Repeat([]byte("x"), 4<<20)
	if resp, b := ask(http.MethodGet, "/app/metrics"); resp.StatusCode != http.StatusOK || len(b) != len(body) {
		t.Errorf("4 MiB: %d, %d bytes", resp.StatusCode, len(b))
	}
	body = append(body, 'x')
	if resp, b := ask(http.MethodGet, "/app/metrics"); resp.StatusCode != http.StatusBadGateway || len(b) > 200 {
		t.Errorf("a byte more: %d, %d bytes", resp.StatusCode, len(b))
	}
}

// TestAnAppThatIsSilentOrGone: a probe ends in two seconds, whether the app
// hangs before its answer or inside it, and names no path of the host.
func TestAnAppThatIsSilentOrGone(t *testing.T) {
	hold := make(chan struct{})
	silent := probeApp(t, func(http.ResponseWriter, *http.Request) { <-hold })
	halfway := probeApp(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("x"))
		_ = http.NewResponseController(w).Flush()
		<-hold
	})
	t.Cleanup(func() { close(hold) })
	dir := socketDir(t)
	open := startApp(t, 0o666)
	for name, c := range map[string]struct {
		socket string
		least  time.Duration
	}{"silent": {silent, 1500 * time.Millisecond}, "halfway": {halfway, 1500 * time.Millisecond}, "gone": {filepath.Join(dir, "none.sock"), 0}, "open to all": {open.socket, 0}} {
		began := time.Now()
		resp, err := http.Get(opsFor(t, c.socket) + "/app/metrics")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if took := time.Since(began); took < c.least || took > 8*time.Second {
			t.Errorf("%s: after %s", name, took)
		}
		if resp.StatusCode != http.StatusBadGateway || strings.Contains(string(b), "sock") {
			t.Errorf("%s: %d %s", name, resp.StatusCode, b)
		}
	}
	if open.count() != 0 {
		t.Error("a socket open to every local user was asked")
	}
}

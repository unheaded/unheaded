// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/verdict"
	"unheaded/pkg/bff/bfftest"
)

// The service as serve builds it, on a port of its own: the page and the
// probes are open, every answer that holds data and every verdict asks for a
// login, and SIGTERM is a clean end.
func TestServeAsksForALogin(t *testing.T) {
	noWell(t)
	dir := t.TempDir()
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("AUTH_ISSUER_URL", bfftest.NewIssuer(t, serviceName).URL)
	t.Setenv("AUTH_TRUST_DIR", dir)
	t.Setenv("AUTH_KEY_FILE", filepath.Join(dir, "none.key"))
	t.Setenv("AUTH_CANARY_FILE", filepath.Join(dir, "canary"))
	t.Setenv("TYRIN_STORE", "jsonl")
	t.Setenv("TYRIN_LOG", filepath.Join(dir, "verdicts.jsonl"))
	t.Setenv("TYRIN_EXPORT_KEY_FILE", filepath.Join(dir, "none.export"))
	t.Setenv("TYRIN_READ_ONLY", "")
	cat, err := verdict.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 10 * time.Second}
	status := func(method, url string) int {
		req, err := http.NewRequest(method, url, strings.NewReader(`{"v":"cut"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return 0
		}
		_ = res.Body.Close()
		return res.StatusCode
	}

	var base string
	var ended chan error
	limit := time.Now().Add(60 * time.Second)
start:
	for {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		t.Setenv("TYRIN_LISTEN", addr)
		base, ended = "http://"+addr, make(chan error, 1)
		go func() { ended <- serve(cat) }()
		for {
			select {
			case err := <-ended:
				if err != nil && strings.Contains(err.Error(), "address already in use") && time.Now().Before(limit) {
					continue start // another test took the port meanwhile
				}
				t.Fatalf("serve ended: %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			if status(http.MethodGet, base+"/health") == http.StatusOK {
				break start
			}
			if time.Now().After(limit) {
				t.Fatal("not serving after 60 s")
			}
		}
	}

	item := cat.Items[0].ID
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/", http.StatusOK},
		{http.MethodGet, "/ready", http.StatusOK},
		{http.MethodGet, "/api/v1/state", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/items", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/audit", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/export", http.StatusUnauthorized},
		{http.MethodPost, "/api/v1/verdicts/" + item, http.StatusUnauthorized},
	} {
		if got := status(c.method, base+c.path); got != c.want {
			t.Errorf("%s %s with no login: %d, want %d", c.method, c.path, got, c.want)
		}
	}

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("after SIGTERM: %v, want no error", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still serving after SIGTERM")
	}
	s, err := verdict.Open(cat, filepath.Join(dir, "verdicts.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if st, _ := s.Snapshot(); len(st[item].History) > 0 && st[item].History[len(st[item].History)-1].At.After(limit.Add(-60*time.Second)) {
		t.Error("the refused verdict is in the log")
	}
}

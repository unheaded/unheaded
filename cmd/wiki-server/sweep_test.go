// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestReady_NotWithoutAPage(t *testing.T) {
	ws, err := NewWikiServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	ws.handleReady(w, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("ready with an empty wiki directory: %d %s", w.Code, w.Body)
	}
}

func TestLogf_ARequestCannotStartALine(t *testing.T) {
	ws, err := NewWikiServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = pw
	setupMux(ws).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/wiki/a%00%0A[now]%20FATAL:%20forged", nil))
	os.Stderr = old
	_ = pw.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "forged") || strings.Count(string(out), "\n") != 1 {
		t.Fatalf("logged:\n%s", out)
	}
}

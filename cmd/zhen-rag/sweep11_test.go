// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The model has read text that others wrote; its answer must not drive the
// terminal it is shown on.
func TestAnswerCannotDriveTheTerminal(t *testing.T) {
	const hostile = "a\x1b]0;owned\x07b\u202ec"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "[]") })
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(chatResponse{Choices: []chatChoice{{Message: chatMessage{Content: hostile}}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("VOR_URL", srv.URL)
	t.Setenv("LLAMA_URL", srv.URL)

	wasTerminal, wasOut, wasArgs, wasFlags := toTerminal, os.Stdout, os.Args, flag.CommandLine
	defer func() { toTerminal, os.Stdout, os.Args, flag.CommandLine = wasTerminal, wasOut, wasArgs, wasFlags }()
	ask := func(terminal bool) string {
		f, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		toTerminal = func(io.Writer) bool { return terminal }
		os.Stdout, os.Args = f, []string{"zhen-rag", "-q", "wotan"}
		flag.CommandLine = flag.NewFlagSet("zhen-rag", flag.ContinueOnError)
		main()
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := ask(true); !strings.Contains(got, "owned") || strings.ContainsAny(got, "\x1b\x07\u202e") {
		t.Errorf("on a terminal: %q", got)
	}
	if got := ask(false); got != hostile+"\n" {
		t.Errorf("in a pipe: %q", got)
	}
}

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

// The model's words, and what its tools read, are shown and logged on a
// terminal: they must not drive it.
func TestModelTextCannotDriveTheTerminal(t *testing.T) {
	const hostile = "a\x1b]0;owned\x07b\u202ec"
	root := t.TempDir()
	file := filepath.Join(root, hostile) // its name is in the action log
	if err := os.WriteFile(file, []byte(hostile), 0o600); err != nil {
		t.Fatal(err)
	}
	reply := func(v map[string]any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	turns := []string{
		reply(map[string]any{"thought": hostile, "tool_call": map[string]any{"name": "read_file", "args": map[string]any{"path": file, "note": hostile}}}),
		reply(map[string]any{"thought": hostile, "answer": hostile}),
	}
	asked := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "[]") })
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, _ *http.Request) {
		text := turns[min(asked%2, 1)]
		asked++
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": text}}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("VOR_URL", srv.URL)
	t.Setenv("LLAMA_URL", srv.URL)

	wasTerminal, wasOut, wasErr, wasArgs, wasFlags := toTerminal, os.Stdout, os.Stderr, os.Args, flag.CommandLine
	defer func() {
		toTerminal, os.Stdout, os.Stderr, os.Args, flag.CommandLine = wasTerminal, wasOut, wasErr, wasArgs, wasFlags
	}()
	run := func(terminal bool) string {
		f, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		toTerminal = func(io.Writer) bool { return terminal }
		os.Stdout, os.Stderr, os.Args = f, f, []string{"zhen-agent", "-q", "read x", "-project-root", root, "-show-trace"}
		flag.CommandLine = flag.NewFlagSet("zhen-agent", flag.ContinueOnError)
		main()
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	got := run(true)
	if !strings.Contains(got, "observation") || strings.Count(got, "owned") < 5 {
		t.Fatalf("the trace is not what this test needs:\n%q", got)
	}
	if strings.ContainsAny(got, "\x1b\x07\u202e") {
		t.Errorf("reached the terminal: %q", got)
	}
	if got := run(false); !strings.HasSuffix(got, hostile+"\n") {
		t.Errorf("a pipe gets the answer as it is, got %q", got)
	}
}

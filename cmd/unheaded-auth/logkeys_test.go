// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// main's logger puts "service" on every line; a line that adds it again has
// the key twice, and which one a reader keeps is its own affair.
func TestServiceIsLoggedOnce(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 10 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	var at []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for range strings.Count(string(b), `Str("service"`) {
			at = append(at, f)
		}
	}
	if len(at) != 1 || at[0] != "main.go" {
		t.Errorf("Str(\"service\" in %v, want main's logger only", at)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Running a Python generator leaves its compiled copy beside it, untracked.
// The copy generates nothing, and the gate must not ask for a row for it.
func TestGeneratorsSkipAnInterpretersCache(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"gen-keep.py", "__pycache__/gen-keep.cpython-314.pyc", "sub/generate-x.sh", "sub/__pycache__/generate-x.cpython-314.pyc"} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readGenerators(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"scripts/gen-keep.py", "scripts/sub/generate-x.sh"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("generators %v, want %v", got, want)
	}
}

// A directory that holds nothing but a cache has no generator: still refused.
func TestGeneratorsOnlyACacheIsNone(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "__pycache__", "gen-keep.cpython-314.pyc")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readGenerators(dir); err == nil {
		t.Fatal("a directory with only an interpreter's cache passed as having generators")
	}
}

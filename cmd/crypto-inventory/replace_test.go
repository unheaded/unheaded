// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// What another account left beside the textfile does not stop the write, and
// a write leaves nothing else behind.
func TestReplaceFile(t *testing.T) {
	dir := t.TempDir()
	inTheWay := filepath.Join(dir, ".x.prom.new")
	if err := os.MkdirAll(filepath.Join(inTheWay, "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "x.prom")
	for _, text := range []string{"one 1\n", "two 2\n"} {
		if err := replaceFile(path, text); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != text {
			t.Errorf("%q, %v", b, err)
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("%v, %v", info, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Errorf("left behind: %v, %v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(inTheWay, "full")); err != nil {
		t.Errorf("another account's directory was touched: %v", err)
	}
}

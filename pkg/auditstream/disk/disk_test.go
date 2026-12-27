// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package disk

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDir(t *testing.T) {
	dir := t.TempDir()
	fs, err := Dir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.MkdirAll("a/b"); err != nil {
		t.Fatal(err)
	}
	if err := Replace(fs, "a/b/x", []byte("one")); err != nil {
		t.Fatal(err)
	}
	// One that was left half done by a stop is not mixed with the next.
	left, err := fs.Append("a/b/x.new")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := left.Write([]byte("a longer one")); err != nil {
		t.Fatal(err)
	}
	if err := left.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Replace(fs, "a/b/x", []byte("2")); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadFile(fs, "a/b/x"); err != nil || string(b) != "2" {
		t.Errorf("%q %v", b, err)
	}
	f, err := fs.Append("a/b/y")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	_, _ = f.Write([]byte("abcdef"))
	if err := f.Truncate(3); err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("g")) // behind what is left, not where the last write ended
	if b, _ := ReadFile(fs, "a/b/y"); string(b) != "abcg" {
		t.Errorf("%q", b)
	}
	if names, err := fs.List("a/b"); err != nil || !slices.Equal(names, []string{"x", "y"}) {
		t.Errorf("%v %v", names, err)
	}
	if names, err := fs.List("none"); err != nil || len(names) != 0 {
		t.Errorf("%v %v", names, err)
	}
	for range 2 {
		if err := fs.Seal("a/b/y"); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := os.Stat(filepath.Join(dir, "a/b/y")); err != nil || st.Mode().Perm() != 0o400 {
		t.Errorf("sealed: %v %v", st.Mode(), err)
	}
	if free, total, err := fs.Space(); err != nil || free == 0 || total < free {
		t.Errorf("space %d of %d, %v", free, total, err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../x", "out", "/etc/hostname"} {
		if _, err := fs.Open(bad); err == nil {
			t.Errorf("%s leads out", bad)
		}
	}
}

func TestReadPath(t *testing.T) {
	name := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(name, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadPath(name, 6); err != nil || string(b) != "12345" {
		t.Errorf("%q %v", b, err)
	}
	if _, err := ReadPath(name, 5); err == nil {
		t.Error("a file that is too large is taken")
	}
}

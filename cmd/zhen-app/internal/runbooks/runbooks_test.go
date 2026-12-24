// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package runbooks

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("metadata:\n  name: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheRunbooksOfATree(t *testing.T) {
	top := t.TempDir()
	root := filepath.Join(top, "runbooks")
	for _, f := range []string{"observe/health-sweep.yaml", "a/z.yaml", "a-b/y.yaml", "a/deep/er.yaml", "top.yaml",
		"observe/notes.md", "observe/.hidden.yaml", ".git/x.yaml", "../outside.yaml", "../elsewhere/in.yaml"} {
		write(t, filepath.Join(root, f))
	}
	for link, to := range map[string]string{
		"observe/linked.yaml": "../../outside.yaml", "observe/absolute.yaml": filepath.Join(top, "outside.yaml"), "observe/gone.yaml": "nowhere.yaml",
		"observe/inside.yaml": "../a/z.yaml", "elsewhere": "../elsewhere",
	} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "observe/dir.yaml"), 0o750); err != nil {
		t.Fatal(err)
	}
	got, err := List(root)
	want := []Runbook{{"a-b/y", "a-b", "y"}, {"a/deep/er", "a", "er"}, {"a/z", "a", "z"}, {"observe/health-sweep", "observe", "health-sweep"},
		{"observe/inside", "observe", "inside"}, {"top", "", "top"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v\ngot  %+v\nwant %+v", err, got, want)
	}
	for name, known := range map[string]bool{"health-sweep": true, "z": true, "linked": false, "outside": false, "../outside": false, "..": false, "*": false,
		"health*": false, "[a-z]*": false, "?ealth-sweep": false, "a/z": false, "": false, "dir": false} {
		if r, ok := Find(got, name); ok != known || ok && r.Name != name {
			t.Errorf("%q: %+v, %v", name, r, ok)
		}
	}
}

func TestNoTree(t *testing.T) {
	if got, err := List(""); err != nil || got != nil {
		t.Errorf("none set: %v, %v", got, err)
	}
	if got, err := List(filepath.Join(t.TempDir(), "none")); err == nil || got != nil {
		t.Errorf("a tree that is not there: %v, %v", got, err)
	}
}

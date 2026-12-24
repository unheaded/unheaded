// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package runbooks

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	want := []Runbook{{"a-b/y", "a-b"}, {"a/deep/er", "a"}, {"a/z", "a"}, {"observe/health-sweep", "observe"}, {"observe/inside", "observe"}, {"top", ""}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v\ngot  %+v\nwant %+v", err, got, want)
	}
	for name, path := range map[string]string{"observe/health-sweep": "observe/health-sweep", "health-sweep": "observe/health-sweep", "z": "a/z", "a/z": "a/z", "top": "top",
		"er": "a/deep/er", "a/deep/er": "a/deep/er", "deep/er": "", "linked": "", "outside": "", "../outside": "", "..": "", "*": "", "a/*": "", "health*": "", "[a-z]*": "",
		"?ealth-sweep": "", "": "", "dir": "", "/top": "", "a/": "", "a//z": "", "a/z.yaml": "", "a-b/z": ""} {
		if r, err := Find(got, name); r.Path != path || (err == nil) != (path != "") || err != nil && !errors.Is(err, ErrUnknown) {
			t.Errorf("%q: %+v, %v", name, r, err)
		}
	}
}

// TestAFilesNameThatIsNotOneRunbooks: the page asks for the last element of a
// path, so one that two files have is neither, wherever they are.
func TestAFilesNameThatIsNotOneRunbooks(t *testing.T) {
	list := []Runbook{{"a/two", "a"}, {"b/two", "b"}, {"one", ""}, {"z/one", "z"}}
	for name, says := range map[string]string{"two": "a/two, b/two", "one": "one, z/one"} {
		if r, err := Find(list, name); err == nil || errors.Is(err, ErrUnknown) || !strings.Contains(err.Error(), says) || r != (Runbook{}) {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
	for _, path := range []string{"a/two", "b/two", "z/one"} {
		if r, err := Find(list, path); err != nil || r.Path != path {
			t.Errorf("%s: %+v, %v", path, r, err)
		}
	}
}

// TestEveryRunbookOfThisRepositoryRunsFromThePage: the page takes the name on
// the list and asks for its last element, so no two files may share one.
func TestEveryRunbookOfThisRepositoryRunsFromThePage(t *testing.T) {
	list, err := List("../../../../runbooks")
	if err != nil || len(list) < 10 {
		t.Fatalf("%d runbooks, %v", len(list), err)
	}
	for _, r := range list {
		if got, err := Find(list, r.file()); err != nil || got != r {
			t.Errorf("%s: %+v, %v", r.Path, got, err)
		}
	}
}

func TestTheNameARunbookGivesItself(t *testing.T) {
	r := Runbook{Path: "wotan/cluster-setup", Category: "wotan"}
	for name, want := range map[string]string{"": "", "cluster-setup": "", "wotan/cluster-setup": "", "wotan-cluster-setup": "wotan-cluster-setup", "setup": "setup"} {
		if got := (Metadata{Name: name}).OtherName(r); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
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

func TestARunbookIsRead(t *testing.T) {
	top := t.TempDir()
	root := filepath.Join(top, "runbooks")
	write(t, filepath.Join(root, "observe/a.yaml"))
	write(t, filepath.Join(root, "observe/long.yaml"))
	write(t, filepath.Join(top, "outside.yaml"))
	b, err := Read(root, Runbook{Path: "observe/a"})
	if err != nil || string(b) != "metadata:\n  name: x\n" {
		t.Errorf("%q, %v", b, err)
	}
	for size, taken := range map[int]bool{maxBytes: true, maxBytes + 1: false} {
		if err := os.WriteFile(filepath.Join(root, "observe/long.yaml"), []byte(strings.Repeat("#", size)), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, err := Read(root, Runbook{Path: "observe/long"}); (err == nil) != taken || taken && len(b) != size {
			t.Errorf("%d bytes: %d read, %v", size, len(b), err)
		}
	}
	// Listed as a file, a link by the time it is read.
	if err := os.Remove(filepath.Join(root, "observe/a.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../outside.yaml", filepath.Join(root, "observe/a.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"observe/a", "../outside", "observe/none"} {
		if b, err := Read(root, Runbook{Path: path}); err == nil {
			t.Errorf("%s was read: %q", path, b)
		}
	}
	if _, err := Read(filepath.Join(top, "none"), Runbook{Path: "observe/a"}); err == nil {
		t.Error("a tree that is not there")
	}
}

func TestWhatARunbookSaysOfItself(t *testing.T) {
	for text, want := range map[string]Metadata{
		"metadata:\n  name: a\n  description: d\n  risk: low\n  estimated_duration: 2m\n  owner: x\nsteps: []\n": {"a", "d", "low", "2m"},
		"metadata: {name: 7, estimated_duration: 90}":                                                            {"7", "", "", "90"},
		"metadata:\n":  {},
		"steps: [1]\n": {},
		"":             {},
	} {
		if got, err := Describe([]byte(text)); err != nil || got != want {
			t.Errorf("%q: %+v, %v", text, got, err)
		}
	}
	for _, text := range []string{"a: [", "- a\n", "metadata: [a]", "metadata: {risk: [low]}", "\tx: 1"} {
		if got, err := Describe([]byte(text)); err == nil || got != (Metadata{}) {
			t.Errorf("%q: %+v, %v", text, got, err)
		}
	}
}

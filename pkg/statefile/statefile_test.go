// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package statefile

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type state struct {
	Items map[string]int `json:"items"`
}

func TestRoundTrip(t *testing.T) {
	f := In(t.TempDir(), "state.json")
	var empty state
	if found, err := f.Load(&empty); found || err != nil {
		t.Fatalf("missing file: found=%v err=%v", found, err)
	}
	if err := f.Save(state{Items: map[string]int{"a": 1}}); err != nil {
		t.Fatal(err)
	}
	var got state
	if found, err := f.Load(&got); !found || err != nil || got.Items["a"] != 1 {
		t.Fatalf("load: found=%v err=%v got=%+v", found, err, got)
	}
	fi, err := os.Stat(f.Path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(f.Path), ".state.json.*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestDamagedFileIsAnError(t *testing.T) {
	f := In(t.TempDir(), "state.json")
	if err := os.WriteFile(f.Path, []byte(`{"items":`), 0o600); err != nil {
		t.Fatal(err)
	}
	var got state
	if _, err := f.Load(&got); err == nil {
		t.Fatal("damaged file loaded")
	}
}

func TestNoDir(t *testing.T) {
	if In("", "state.json") != nil {
		t.Fatal("empty dir should give no file")
	}
}

func TestSaveFailsWhenDirCannotExist(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := In(filepath.Join(blocker, "sub"), "state.json").Save(state{}); err == nil {
		t.Fatal("save under a file succeeded")
	}
}

// The bytes are on the disk before the name points at them, and the name
// after that. When the disk does not take them, the old file stays.
func TestWriteFileSyncsBeforeItRenames(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	if err := WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	real := syncFile
	t.Cleanup(func() { syncFile = real })
	var order []string
	syncFile = func(f *os.File) error {
		now, _ := os.ReadFile(path)
		what := "directory"
		if f.Name() != dir {
			b, _ := os.ReadFile(f.Name())
			what = "file " + string(b)
		}
		order = append(order, what+" while "+string(now))
		return real(f)
	}
	if err := WriteFile(path, []byte("new"), 0o640); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ", "); got != "file new while old, directory while new" {
		t.Errorf("synced: %s", got)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v %v", fi.Mode(), err)
	}
	syncFile = func(*os.File) error { return errors.New("no space left on device") }
	if err := WriteFile(path, []byte("newer"), 0o640); err == nil {
		t.Error("a write the disk did not take succeeded")
	}
	if b, _ := os.ReadFile(path); string(b) != "new" {
		t.Errorf("the old file is %q", b)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("left behind: %v", left)
	}
	if err := WriteFile(filepath.Join(dir, "none", "x"), nil, 0o600); err == nil {
		t.Error("wrote into a directory that is not there")
	}
}

// A killed run leaves its temporary file; the next write takes this account's
// own away, and nothing else.
func TestWriteSharedRemovesOldLeftovers(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	put := func(name string, at time.Time) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := errors.Join(os.WriteFile(p, []byte("x"), 0o600), os.Chtimes(p, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	put(".a.prom.123", old)
	put(".a.prom.456", time.Now().Add(-50*time.Minute)) // may still be written
	put(".b.prom.123", old)
	put("a.prom.123", old)
	if err := errors.Join(os.Mkdir(filepath.Join(dir, ".a.prom.dir"), 0o700), os.Symlink("a.prom.123", filepath.Join(dir, ".a.prom.link")),
		os.Chtimes(filepath.Join(dir, ".a.prom.dir"), old, old)); err != nil {
		t.Fatal(err)
	}
	if err := WriteShared(filepath.Join(dir, "a.prom"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if want := []string{".a.prom.456", ".a.prom.dir", ".a.prom.link", ".b.prom.123", "a.prom", "a.prom.123"}; !slices.Equal(got, want) {
		t.Errorf("left are %q, want %q", got, want)
	}
}

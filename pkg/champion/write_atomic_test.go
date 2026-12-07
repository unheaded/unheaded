// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package champion

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// snapStore records snapshots, and what the file held when each was saved.
type snapStore struct {
	mu    sync.Mutex
	path  string
	seen  []string // the file's content at each SaveSnapshot
	saves int
	fail  error
}

func (s *snapStore) SaveSnapshot(_ context.Context, _ int64, _, _, before, _ string, _ map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	b, _ := os.ReadFile(s.path)
	s.seen = append(s.seen, string(b))
	s.saves++
	return nil
}

func (s *snapStore) GetSnapshot(context.Context, int64) (string, string, error) {
	return "", "", errors.New("unused")
}

func atomicRig(t *testing.T) (*Champion, string, *snapStore) {
	t.Helper()
	requireOpenat2(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	store := &mockStore{nextID: 1}
	c, err := New(Config{ProjectRoot: dir}, store)
	if err != nil {
		t.Fatal(err)
	}
	snap := &snapStore{path: f}
	c.WithSnapshotStore(snap)
	return c, f, snap
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// Review 2026-12-02, M3: the snapshot is saved before the file changes, a
// write that fails halfway leaves the old file whole and no temporary file,
// and the file keeps its mode.
func TestWriteAtomic(t *testing.T) {
	for _, patch := range []bool{false, true} {
		c, f, snap := atomicRig(t)
		do := func() error {
			if patch {
				return c.PatchFile(context.Background(), f, "old", "new")
			}
			return c.WriteFile(context.Background(), f, "new")
		}
		c.writeFault = func() error { return errors.New("disk full") }
		if err := do(); err == nil || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("patch=%v: a failed write: %v", patch, err)
		}
		if b, _ := os.ReadFile(f); string(b) != "old" {
			t.Fatalf("patch=%v: the old file is %q", patch, b)
		}
		if got := entries(t, filepath.Dir(f)); len(got) != 1 {
			t.Fatalf("patch=%v: left behind %v", patch, got)
		}
		c.writeFault = nil
		if err := do(); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(f); string(b) != "new" {
			t.Fatalf("patch=%v: %q", patch, b)
		}
		for i, seen := range snap.seen {
			if seen != "old" {
				t.Fatalf("patch=%v: snapshot %d saved after the write (file held %q)", patch, i, seen)
			}
		}
		if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0o640 {
			t.Fatalf("patch=%v: mode %v %v", patch, st.Mode(), err)
		}
	}
}

// A snapshot that cannot be saved stops the write: it could not be reverted.
func TestWriteRefusedWithoutSnapshot(t *testing.T) {
	c, f, snap := atomicRig(t)
	snap.fail = errors.New("well down")
	if err := c.WriteFile(context.Background(), f, "new"); err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(f); string(b) != "old" {
		t.Fatalf("written without a snapshot: %q", b)
	}
}

// A new file is created whole, 0644, beside nothing temporary.
func TestWriteAtomicNewFile(t *testing.T) {
	c, f, _ := atomicRig(t)
	nf := filepath.Join(filepath.Dir(f), "sub", "n.txt")
	if err := c.WriteFile(context.Background(), nf, "hello"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(nf); err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("%v %v", st, err)
	}
	if got := entries(t, filepath.Dir(nf)); len(got) != 1 {
		t.Fatalf("left behind %v", got)
	}
}

// A file the daemon cannot read is never replaced: its snapshot would be
// empty and the write could not be reverted (review 2026-12-07, F2).
func TestWriteRefusesAnUnreadableTarget(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	c, f, snap := atomicRig(t)
	if err := os.Chmod(f, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f, 0o644) })
	if err := c.WriteFile(context.Background(), f, "new"); err == nil || !strings.Contains(err.Error(), "cannot read") {
		t.Fatalf("unreadable target written: %v", err)
	}
	if err := os.Chmod(f, 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); string(b) != "old" {
		t.Fatalf("unreadable file replaced: %q", b)
	}
	snap.mu.Lock()
	n := snap.saves
	snap.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d snapshots saved for a refused write", n)
	}
}

// Review 2026-12-07, F1: no revert is built, so RevertAction says so and
// touches nothing, instead of reporting a revert that did nothing.
func TestRevertRefusesUntilBuilt(t *testing.T) {
	c, f, _ := atomicRig(t)
	if err := c.WriteFile(context.Background(), f, "new"); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(context.Background(), 1); !errors.Is(err, ErrRevertNotBuilt) {
		t.Fatalf("RevertAction = %v, want ErrRevertNotBuilt", err)
	}
	if b, _ := os.ReadFile(f); string(b) != "new" {
		t.Fatalf("file %q after a refused revert", b)
	}
}

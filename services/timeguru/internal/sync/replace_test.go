// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package sync

import (
	"os"
	"path/filepath"
	"testing"

	"unheaded/services/timeguru/internal/timeline"
)

// A mirror is replaced, not written over: whoever has the old one open, or
// linked, keeps it whole.
func TestSyncReplacesTheMirror(t *testing.T) {
	dir := t.TempDir()
	s, err := NewSyncer(dir)
	if err != nil {
		t.Fatal(err)
	}
	path, old := filepath.Join(dir, "timeline.json"), filepath.Join(dir, "old")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, old); err != nil {
		t.Skip("no hard links here:", err)
	}
	if r := s.Sync(&timeline.Timeline{Version: "1"}); len(r.Errors) != 0 || len(r.FilesWritten) != 2 {
		t.Fatalf("%+v", r)
	}
	if b, _ := os.ReadFile(old); string(b) != "before" {
		t.Errorf("the old mirror was written over: %.40q", b)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("%v, %v; want mode 0640", fi, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".timeline*")); len(left) != 0 {
		t.Errorf("temporaries left: %v", left)
	}
}

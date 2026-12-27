// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"unheaded/services/timeguru/internal/storage"
)

// A changed file that is refused leaves the served timeline and is not
// announced as reloaded.
func TestReload_ARefusedFileIsNotAReload(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "timeline.md")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store := storage.New()
	write("### Age 1: First\n")
	if !reloadTimeline(ctx, path, store) {
		t.Fatal("a good file was refused")
	}
	write("") // an editor has cut it and not written it yet
	if reloadTimeline(ctx, path, store) {
		t.Error("an empty file was taken")
	}
	if tl, err := store.GetTimeline(ctx); err != nil || len(tl.Phases) != 1 || tl.Phases[0].Name != "First" {
		t.Errorf("served: %+v, %v", tl, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if reloadTimeline(ctx, path, store) {
		t.Error("a missing file was taken")
	}
	write("### Age 1: Second\n")
	if !reloadTimeline(ctx, path, store) {
		t.Error("the whole file was refused")
	}
}

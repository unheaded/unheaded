// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package parser

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// One line must not make the whole timeline invalid: the store refuses what
// Validate refuses, and then nothing of the file is served.
func TestNoLineMakesTheTimelineInvalid(t *testing.T) {
	for name, line := range map[string]string{
		"a milestone that is planned":     "### Age 1: A (PLANNED)\n#### Epoch 1.1: E\n(PLANNED)\n",
		"a percentage over 100":           "### Age 1: A\nthe parser is 300% faster\n",
		"the same in a milestone":         "### Age 1: A\n#### Epoch 1.1: E\ngrew 250% done\n",
		"a declared progress over 100":    "### Age 1: A\n**Progress:** 120%\n",
		"more digits than a number holds": "### Age 1: A\n**Progress:** 99999999999999999999999%\n",
		"a blocked phase":                 "### Age 1: A (BLOCKED)\n",
	} {
		tl, err := (&MarkdownParser{}).ParseContent(line)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := tl.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	tl, err := (&MarkdownParser{}).ParseContent("### Age 1: A\nabout 40% complete\n300% faster\n")
	if err != nil || tl.Phases[0].Progress != 40 {
		t.Errorf("progress %+v, %v; want 40", tl.Phases[0], err)
	}
}

// A file put back with its old times is a change.
func TestHasChanged_AnOlderFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "timeline.md")
	if err := os.WriteFile(path, []byte("### Age 1: A\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := NewFileWatcher(path)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := w.HasChanged(); err != nil || changed {
		t.Fatalf("unchanged: %v, %v", changed, err)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if changed, err := w.HasChanged(); err != nil || !changed {
		t.Errorf("an older file: %v, %v", changed, err)
	}
}

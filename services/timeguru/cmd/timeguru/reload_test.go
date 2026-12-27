// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/services/timeguru/internal/api"
	"unheaded/services/timeguru/internal/storage"
	tsync "unheaded/services/timeguru/internal/sync"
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

// The watcher takes a file that appears after the start and each change of it,
// and writes the mirrors.
func TestWatch_AFileThatComesLateAndChanges(t *testing.T) {
	old := fileWatchInterval
	fileWatchInterval = 5 * time.Millisecond
	dir := t.TempDir()
	path := filepath.Join(dir, "timeline.md")
	store := storage.New()
	h := api.NewHandler(store)
	syncer, err := tsync.NewSyncer(dir, tsync.FormatJSON)
	if err != nil {
		t.Fatal(err)
	}
	h.SetSyncer(syncer)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		watchTimelineFile(ctx, path, nil, store, nil, h)
	}()
	defer func() {
		cancel()
		<-stopped
		fileWatchInterval = old
	}()
	for i, name := range []string{"First", "Second"} {
		tmp := path + ".new"
		if err := os.WriteFile(tmp, []byte("### Age 1: "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(time.Duration(i) * time.Hour) // no two alike, whatever the clock's step
		if err := os.Chtimes(tmp, when, when); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			tl, err := store.GetTimeline(ctx)
			mirror, _ := os.ReadFile(filepath.Join(dir, "timeline.json"))
			if err == nil && tl.Phases[0].Name == name && strings.Contains(string(mirror), name) {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s is not served and mirrored: %v, %.200s", name, err, mirror)
			}
		}
	}
}

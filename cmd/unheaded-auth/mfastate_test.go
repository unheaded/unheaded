// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMFAState(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "mfa-state.json")
	st, err := loadMFAState(p)
	if err != nil {
		t.Fatalf("a missing file is empty: %v", err)
	}
	now := time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	id := []byte{1, 2, 3}
	if err := st.advance(id, 5, now); err != nil {
		t.Fatal(err)
	}
	if err := st.advance(id, 5, now); !errors.Is(err, errCounterRegressed) {
		t.Fatalf("the same count again = %v", err)
	}
	if err := st.advance(id, 4, now); !errors.Is(err, errCounterRegressed) {
		t.Fatalf("a lower count = %v", err)
	}
	// Keys without a counter send 0 every time.
	zero := []byte{9}
	if err := st.advance(zero, 0, now); err != nil {
		t.Fatal(err)
	}
	if err := st.advance(zero, 0, now.Add(time.Minute)); err != nil {
		t.Fatalf("0 then 0: %v", err)
	}
	if err := st.advance(id, 6, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Saved atomically, 0600, and read back the same.
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", fi.Mode(), err)
	}
	again, err := loadMFAState(p)
	if err != nil {
		t.Fatal(err)
	}
	if c, used := again.get(id); c != 6 || !used.Equal(now.Add(time.Hour)) {
		t.Fatalf("read back %d %v", c, used)
	}
	if err := again.advance(id, 6, now); !errors.Is(err, errCounterRegressed) {
		t.Fatal("the counter was forgotten across a restart")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("a temporary file was left: %v", entries)
	}
}

func TestMFAStateRefuses(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMFAState(corrupt); err == nil {
		t.Fatal("a corrupt state file was loaded")
	}
	open := filepath.Join(dir, "open.json")
	if err := os.WriteFile(open, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMFAState(open); err == nil {
		t.Fatal("a state file others can read was loaded")
	}
	// The cap on entries.
	st, err := loadMFAState(filepath.Join(dir, "full.json"))
	if err != nil {
		t.Fatal(err)
	}
	st.max = 3
	for i := byte(0); i < 3; i++ {
		if err := st.advance([]byte{i}, 1, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.advance([]byte{9}, 1, time.Now()); err == nil {
		t.Fatal("an entry past the cap was added")
	}
}

// Step 154: a start with enrolled keys and no state file is counted once;
// one with a state file, or with no keys, is not.
func TestMFAStateLostCounted(t *testing.T) {
	before := mfaStateReset.Value()
	r := newMFARig(t, nil) // boss has two keys, the state dir is empty
	if mfaStateReset.Value() != before+1 {
		t.Fatal("a start without the state file was not counted")
	}
	// A login writes the file; a restart on the same dir is not counted.
	r.touchToken(t)
	if _, err := newIssuer(r.iss.cfg); err != nil {
		t.Fatal(err)
	}
	if mfaStateReset.Value() != before+1 {
		t.Fatal("a start with the state file was counted")
	}
	// No keys enrolled anywhere: nothing lost.
	f := newFixture(t)
	_, _ = serve(t, f, func(c *issuerConfig) { c.StateDir = t.TempDir() })
	if mfaStateReset.Value() != before+1 {
		t.Fatal("a start with no keys was counted")
	}
}

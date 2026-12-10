// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeLockoutFile writes body with mode and makes the test's uid the owner
// loadLockoutLimits wants (root, in the binary).
func writeLockoutFile(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "lockout.conf")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLockoutFile(t *testing.T) {
	old := lockoutFileOwner
	t.Cleanup(func() { lockoutFileOwner = old })

	// No file: the defaults.
	if l, err := loadLockoutLimits(filepath.Join(t.TempDir(), "none.conf")); err != nil || l != defaultLockoutLimits() {
		t.Fatalf("no file: %+v %v", l, err)
	}
	if l, err := loadLockoutLimits("/no/such/dir/lockout.conf"); err != nil || l != defaultLockoutLimits() {
		t.Fatalf("no directory: %+v %v", l, err)
	}

	// The binary wants root: a file of this test's user is refused.
	lockoutFileOwner = 0
	if os.Getuid() != 0 {
		p := writeLockoutFile(t, "pair_failures = 20\n", 0o644)
		if _, err := loadLockoutLimits(p); err == nil || !strings.Contains(err.Error(), "not owned by root") {
			t.Fatalf("a file root does not own: %v", err)
		}
	}
	lockoutFileOwner = uint32(os.Getuid())

	good := writeLockoutFile(t, "# west\npair_failures = 20\nsource_failures=50\nwindow = 15m\n", 0o644)
	l, err := loadLockoutLimits(good)
	if err != nil || l != (lockoutLimits{20, 50, 15 * time.Minute}) {
		t.Fatalf("good file: %+v %v", l, err)
	}
	if l, err := loadLockoutLimits(writeLockoutFile(t, "window = 30m\n", 0o600)); err != nil || l.PerPair != defaultFailuresPerPair || l.Window != 30*time.Minute {
		t.Fatalf("one key: %+v %v", l, err)
	}

	for name, c := range map[string]struct {
		body string
		mode os.FileMode
		want string
	}{
		"group writable":    {"pair_failures = 20\n", 0o664, "writable by group or others"},
		"world writable":    {"pair_failures = 20\n", 0o646, "writable by group or others"},
		"unknown key":       {"pair_failure = 20\n", 0o644, "unknown key"},
		"twice":             {"window = 5m\nwindow = 6m\n", 0o644, "one key=value"},
		"no equals":         {"pair_failures 20\n", 0o644, "one key=value"},
		"too low":           {"pair_failures = 2\n", 0o644, "from 3 to 1000"},
		"too high":          {"source_failures = 5000\n", 0o644, "from 3 to 1000"},
		"not a number":      {"pair_failures = ten\n", 0o644, "from 3 to 1000"},
		"window too short":  {"window = 30s\n", 0o644, "from 1m to 24h"},
		"window too long":   {"window = 48h\n", 0o644, "from 1m to 24h"},
		"source under pair": {"pair_failures = 40\nsource_failures = 35\n", 0o644, "under pair_failures"},
		"too large":         {strings.Repeat("# x\n", 2000), 0o644, "over"},
	} {
		if _, err := loadLockoutLimits(writeLockoutFile(t, c.body, c.mode)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error saying %q", name, err, c.want)
		}
	}

	// A symlink is refused, even to a good file.
	link := filepath.Join(t.TempDir(), "lockout.conf")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, err := loadLockoutLimits(link); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("symlink: %v", err)
	}
}

// The limits from the file are the ones the lockout applies.
func TestLockoutUsesItsLimits(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newLockout(func() time.Time { return now }, lockoutLimits{PerPair: 3, PerSource: 5, Window: time.Minute})
	for i := 0; i < 3; i++ {
		if locked, _ := l.begin("ann", "10.0.0.1"); locked {
			t.Fatalf("attempt %d locked", i+1)
		}
	}
	if locked, wait := l.begin("ann", "10.0.0.1"); !locked || wait != time.Minute {
		t.Fatalf("fourth attempt: locked %v wait %v, want locked for 1m", locked, wait)
	}
	now = now.Add(time.Minute)
	if locked, _ := l.begin("ann", "10.0.0.1"); locked {
		t.Fatal("still locked after the window")
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package packet

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"unheaded/pkg/ebpf/objtrust"
)

// L17: the chaos object is checked before anything happens, pin directory
// included. A build tree is not the deb's install, so the lab reaches it through YALD_OBJ
// and says so with YALD_ALLOW_UNTRUSTED_OBJ.
func TestLinuxBackendLoad_ChecksTheObject(t *testing.T) {
	dir := t.TempDir()
	path, pins := filepath.Join(dir, "yaldabaoth-ebpf"), filepath.Join(dir, "pins")
	if err := os.WriteFile(path, []byte("not an object"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&LinuxBackend{}).Load(path, pins); !errors.Is(err, objtrust.ErrUntrusted) {
		t.Fatalf("err = %v, want objtrust.ErrUntrusted", err)
	}
	if _, err := os.Stat(pins); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pin dir created before the check: %v", err)
	}
}

func TestLinuxBackendLoad_OptOutSkipsOnlyTheCheck(t *testing.T) {
	dir := t.TempDir()
	path, pins := filepath.Join(dir, "yaldabaoth-ebpf"), filepath.Join(dir, "pins")
	if err := os.WriteFile(path, []byte("not an object"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := (&LinuxBackend{AllowUntrustedObject: true}).Load(path, pins)
	if err == nil || errors.Is(err, objtrust.ErrUntrusted) {
		t.Fatalf("err = %v, want the object itself refused", err)
	}
}

func TestNewLinuxBackend_OptOutComesFromTheEnvironment(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "true": false, "1": true} {
		t.Setenv("YALD_ALLOW_UNTRUSTED_OBJ", value)
		if got := NewLinuxBackend().AllowUntrustedObject; got != want {
			t.Errorf("YALD_ALLOW_UNTRUSTED_OBJ=%q: AllowUntrustedObject = %v, want %v", value, got, want)
		}
	}
}

// A pin that cannot be looked at is not a pin that is gone: the journal
// entry of a fault still in place was closed on it.
func TestLinuxBackend_WhatCannotBeReadCountsAsPinned(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := filepath.Join(t.TempDir(), "closed")
	pins := filepath.Join(root, "0123456789abcdef")
	if err := os.MkdirAll(pins, 0o700); err != nil {
		t.Fatal(err)
	}
	b := &LinuxBackend{}
	if !b.Pinned(pins) {
		t.Error("the pin directory is there and Pinned says no")
	}
	if b.Linked(pins) {
		t.Error("no link pin, and Linked says yes")
	}
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) }) // #nosec G302 -- a test directory
	if !b.Pinned(pins) || !b.Linked(pins) {
		t.Errorf("unreadable: Pinned %v, Linked %v; want both true", b.Pinned(pins), b.Linked(pins))
	}
	if gone := filepath.Join(t.TempDir(), "0123456789abcdef"); b.Pinned(gone) || b.Linked(gone) {
		t.Error("nothing there, and it counts as pinned")
	}
}

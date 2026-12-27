// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

//go:build unix

package auth

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A revoke replaces the file. The service that reads it, often through the
// file's group, must still be able to after an administrator revoked a key:
// a store it cannot open refuses every key.
func TestAPIKeyStore_FileRevokeKeepsModeAndGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apikeys.jsonl")
	s, err := NewFileAPIKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	_, rec, err := s.Create(context.Background(), "ci", RoleService, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	group := os.Getgid()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if g != group && os.Chown(path, -1, g) == nil {
			group = g
			break
		}
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Revoke(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode().Perm(); got != 0o640 {
		t.Errorf("mode after a revoke = %#o, want 0640", got)
	}
	if got := int(st.Sys().(*syscall.Stat_t).Gid); got != group {
		t.Errorf("group after a revoke = %d, want %d", got, group)
	}
}

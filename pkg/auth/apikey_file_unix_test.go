// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

//go:build unix

package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// Whoever owns the file can write keys into it, whatever its mode says: a
// service takes it from root or from its own user, at open and at every read
// after. The command-line tool keeps the file for the service and takes any.
func TestAPIKeyStore_FileOwnerIsRootOrTheService(t *testing.T) {
	const service, stranger = 4242, 4343
	owner := os.Geteuid()
	as := func(uid int) { serviceUID = func() int { return uid } }
	t.Cleanup(func() { serviceUID = os.Geteuid })
	path := filepath.Join(t.TempDir(), "apikeys.jsonl")
	tool, err := NewFileAPIKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := tool.Create(context.Background(), "ci", RoleService, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if owner == 0 { // root's own file is always taken: give it away
		if owner = stranger; os.Chown(path, owner, -1) != nil {
			t.Fatal("root cannot give the file away")
		}
	}
	forgetShared()
	as(service)
	_, err = NewFileAPIKeyStore(path)
	if !errors.Is(err, ErrAPIKeyStoreOwner) {
		t.Fatalf("a store of uid %d opened by uid %d: %v", owner, service, err)
	}
	for _, want := range []string{path, fmt.Sprintf("owned by uid %d", owner), "root", fmt.Sprintf("uid %d)", service)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}

	forgetShared()
	as(owner)
	s, err := NewFileAPIKeyStore(path)
	if err != nil {
		t.Fatalf("the service's own file: %v", err)
	}
	if _, err := s.Authenticate(context.Background(), key); err != nil {
		t.Fatalf("a key of the service's own file: %v", err)
	}
	as(service) // the file changed hands after the open
	if _, err := s.Authenticate(context.Background(), key); !errors.Is(err, ErrAPIKeyStoreOwner) {
		t.Fatalf("a key of a file that is a stranger's now: %v", err)
	}

	forgetShared()
	if _, err := NewFileAPIKeyStore(path, WithAnyAPIKeyFileOwner()); err != nil {
		t.Fatalf("the command-line tool: %v", err)
	}
	if _, err := NewFileAPIKeyStore(path); err == nil {
		t.Fatal("a service took the tool's unchecked reader")
	}
}

func TestStoreOwnerOK(t *testing.T) {
	for _, tc := range []struct {
		uid     uint32
		service int
		ok      bool
	}{{0, 16736, true}, {16736, 16736, true}, {0, 0, true}, {1000, 16736, false}, {16736, 0, false}, {^uint32(0), -1, false}} {
		if got := storeOwnerOK(tc.uid, tc.service); got != tc.ok {
			t.Errorf("a file of uid %d read by uid %d: %v, want %v", tc.uid, tc.service, got, tc.ok)
		}
	}
}

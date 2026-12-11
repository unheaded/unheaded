// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/identity"
)

// S-FEDERATE Step 90: the host commands for federated users.

func withFedStore(t *testing.T) *identity.MemStore {
	t.Helper()
	m := identity.NewMemStore(time.Now)
	prev := openFedStore
	openFedStore = func() (identity.Store, func(), error) { return m, func() {}, nil }
	prevRev := openFedRevoker
	fedTestRevoker = &fakeRevoker{}
	openFedRevoker = func() (sessionRevoker, func(), error) { return fedTestRevoker, func() {}, nil }
	t.Cleanup(func() { openFedStore = prev; openFedRevoker = prevRev })
	return m
}

var fedTestRevoker *fakeRevoker

func runFedCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(append([]string{"fed"}, args...), strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func TestFedUserCommands(t *testing.T) {
	m := withFedStore(t)
	ctx := context.Background()
	if code, _, errs := runFedCmd(t, "user", "add", "acme", "00u1", "--roles", "operator,viewer", "--display", "Jo Doe"); code != 0 {
		t.Fatalf("add: %d %s", code, errs)
	}
	u, err := m.Lookup(ctx, "acme", "00u1")
	if err != nil || strings.Join(u.Roles, ",") != "operator,viewer" || u.DisplayName != "Jo Doe" {
		t.Fatalf("added %+v %v", u, err)
	}
	if code, _, _ := runFedCmd(t, "user", "add", "acme", "00u1"); code == 0 {
		t.Fatal("a second add of the same person succeeded")
	}
	code, out, _ := runFedCmd(t, "user", "list")
	if code != 0 || !strings.Contains(out, "acme:00u1") || !strings.Contains(out, "operator,viewer") || !strings.Contains(out, "active") {
		t.Fatalf("list: %d %q", code, out)
	}
	if code, _, errs := runFedCmd(t, "user", "roles", "acme:00u1", "admin"); code != 0 {
		t.Fatalf("roles: %d %s", code, errs)
	}
	if u, _ := m.Lookup(ctx, "acme", "00u1"); strings.Join(u.Roles, ",") != "admin" {
		t.Fatalf("roles after: %v", u.Roles)
	}
	if code, _, _ := runFedCmd(t, "user", "roles", "acme:00u1", "service"); code == 0 {
		t.Fatal("the service role was granted")
	}
	if code, _, _ := runFedCmd(t, "user", "roles", "acme:00u1", "none"); code != 0 {
		t.Fatal("roles none")
	}
	if u, _ := m.Lookup(ctx, "acme", "00u1"); len(u.Roles) != 0 {
		t.Fatalf("roles after none: %v", u.Roles)
	}
	if code, _, _ := runFedCmd(t, "user", "disable", "acme:00u1"); code != 0 {
		t.Fatal("disable")
	}
	if u, _ := m.Lookup(ctx, "acme", "00u1"); u.Status != identity.StatusDisabled {
		t.Fatal("not disabled")
	}
	// Review F7: the sessions end with the disable.
	if len(fedTestRevoker.calls) != 1 || fedTestRevoker.calls[0] != (revokeCall{"acme:00u1", "fed:acme"}) {
		t.Fatalf("revoke calls %v", fedTestRevoker.calls)
	}
	if code, _, _ := runFedCmd(t, "user", "enable", "acme:00u1"); code != 0 {
		t.Fatal("enable")
	}
	kinds := []string{}
	for _, e := range m.Events() {
		kinds = append(kinds, e.Kind)
	}
	if strings.Join(kinds, ",") != "created,role,role,disabled,enabled" {
		t.Fatalf("events %v", kinds)
	}
	for _, bad := range [][]string{
		{"user", "add", "Acme", "x"}, {"user", "add", "local", "x"}, {"user", "add", "acme"}, {"user", "disable", "admin"},
		{"user", "disable", "acme:nobody"}, {"user", "frob"}, {"nope"}, {"user", "add", "acme", "x", "--roles", "root"},
	} {
		if code, _, _ := runFedCmd(t, bad...); code == 0 {
			t.Errorf("%v succeeded", bad)
		}
	}
}

func TestFedEnrolCode(t *testing.T) {
	withFedStore(t)
	state := t.TempDir()
	if code, _, _ := runFedCmd(t, "user", "add", "acme", "boss", "--roles", "admin"); code != 0 {
		t.Fatal("add")
	}
	code, out, errs := runFedCmd(t, "user", "enrol-code", "acme:boss", "--state-dir", state)
	if code != 0 || !strings.Contains(out, "acme:boss") {
		t.Fatalf("enrol-code: %d %q %s", code, out, errs)
	}
	if st, err := os.Stat(filepath.Join(state, enrolCodesFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("codes file: %v", err)
	}
	if code, _, _ := runFedCmd(t, "user", "enrol-code", "acme:nobody", "--state-dir", state); code == 0 {
		t.Fatal("a code for nobody")
	}
}

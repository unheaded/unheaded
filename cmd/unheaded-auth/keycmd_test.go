// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	wt "unheaded/pkg/webauthn/webauthntest"
)

// keyRig is a users file with one admin holding two keys, and a state dir.
func keyRig(t *testing.T) (usersPath, stateDir string, k1, k2 keyRecord) {
	t.Helper()
	dir := t.TempDir()
	usersPath = filepath.Join(dir, "users.json")
	stateDir = filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	k1, k2 = keyJSON(t, "yubikey-5", wt.ES256), keyJSON(t, "solo", wt.EdDSA)
	k2.UVRequired = true
	uf := usersFile{Users: []userRecord{
		{Username: "stevie", Hash: testHash(t, "pw"), Roles: []string{"admin"}, WebAuthn: []keyRecord{k1, k2}},
		{Username: "other", Hash: testHash(t, "pw"), Roles: []string{"viewer"}},
	}}
	if err := writeUsersFile(usersPath, uf); err != nil {
		t.Fatal(err)
	}
	return usersPath, stateDir, k1, k2
}

func runKey(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := runUser(args, strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func TestUserKeyList(t *testing.T) {
	users, state, k1, _ := keyRig(t)
	st, err := loadMFAState(filepath.Join(state, mfaStateFile))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := decodeB64(k1.ID)
	if err := st.advance(id, 3, time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runKey(t, "key", "list", "stevie", "--users-file", users, "--state-dir", state)
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	for _, want := range []string{"yubikey-5\tES256\tuv=no\tadded 2026-12-10T23:00:00Z\tlast used 2026-12-10T22:00:00Z", "solo\tEdDSA\tuv=yes\tadded 2026-12-10T23:00:00Z\tlast used never"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, k1.COSEKey) || strings.Contains(out, k1.ID) {
		t.Error("the list prints a key or its id")
	}
	if code, _, _ := runKey(t, "key", "list", "nobody", "--users-file", users, "--state-dir", state); code == 0 {
		t.Error("listed an unknown user")
	}
}

func TestUserKeyDel(t *testing.T) {
	users, state, _, _ := keyRig(t)
	if code, _, errs := runKey(t, "key", "del", "stevie", "solo", "--users-file", users, "--state-dir", state); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	u := loadOne(t, users, "stevie")
	if len(u.keys) != 1 || u.keys[0].name != "yubikey-5" {
		t.Fatalf("keys %+v", u.keys)
	}
	if code, _, _ := runKey(t, "key", "del", "stevie", "solo", "--users-file", users, "--state-dir", state); code == 0 {
		t.Error("removed an unknown key name")
	}
}

func loadOne(t *testing.T, path, name string) user {
	t.Helper()
	users, err := loadUsers(path)
	if err != nil {
		t.Fatal(err)
	}
	u, ok := users[name]
	if !ok {
		t.Fatalf("no user %s", name)
	}
	return u
}

var codeShape = regexp.MustCompile(`^[A-Z2-7]{4}(-[A-Z2-7]{4}){9}$`)

func TestUserKeyEnrolCode(t *testing.T) {
	users, state, _, _ := keyRig(t)
	code, out, errs := runKey(t, "key", "enrol-code", "stevie", "--users-file", users, "--state-dir", state)
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	var printed string
	for _, line := range strings.Split(out, "\n") {
		if codeShape.MatchString(strings.TrimSpace(line)) {
			printed = strings.TrimSpace(line)
		}
	}
	if printed == "" {
		t.Fatalf("no code of 10 groups of 4 in\n%s", out)
	}
	raw, err := os.ReadFile(filepath.Join(state, enrolCodesFile))
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(state, enrolCodesFile))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("codes file %v", fi.Mode())
	}
	if bytes.Contains(raw, []byte(printed)) || bytes.Contains(raw, []byte(strings.ReplaceAll(printed, "-", ""))) {
		t.Fatal("the code itself is stored")
	}
	var codes map[string]enrolCode
	if err := json.Unmarshal(raw, &codes); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(normaliseCode(printed)))
	c := codes["stevie"]
	if c.SHA256 != hex.EncodeToString(sum[:]) || time.Until(c.Expires) > 10*time.Minute || time.Until(c.Expires) < 9*time.Minute {
		t.Fatalf("stored %+v", c)
	}
	// A second code replaces the first.
	if code, _, _ := runKey(t, "key", "enrol-code", "stevie", "--users-file", users, "--state-dir", state); code != 0 {
		t.Fatal("second code")
	}
	raw, _ = os.ReadFile(filepath.Join(state, enrolCodesFile))
	codes = nil
	_ = json.Unmarshal(raw, &codes)
	if len(codes) != 1 || codes["stevie"].SHA256 == c.SHA256 {
		t.Fatalf("codes after a second one: %+v", codes)
	}
	if code, _, _ := runKey(t, "key", "enrol-code", "nobody", "--users-file", users, "--state-dir", state); code == 0 {
		t.Error("a code for an unknown user")
	}
}

func TestUserMFAReset(t *testing.T) {
	users, state, _, _ := keyRig(t)
	// Without --yes and without the word, nothing changes.
	prev := readConfirmWord
	readConfirmWord = func() (string, error) { return "no", nil }
	t.Cleanup(func() { readConfirmWord = prev })
	if code, _, _ := runKey(t, "mfa", "reset", "stevie", "--users-file", users, "--state-dir", state); code == 0 {
		t.Fatal("reset without the word")
	}
	if u := loadOne(t, users, "stevie"); len(u.keys) != 2 {
		t.Fatal("keys removed without the word")
	}
	readConfirmWord = func() (string, error) { return "reset", nil }
	code, out, errs := runKey(t, "mfa", "reset", "stevie", "--users-file", users, "--state-dir", state)
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	if !strings.Contains(out, "removed 2 keys") {
		t.Errorf("out %q", out)
	}
	uf, err := readUsersFile(users)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range uf.Users {
		if r.Username == "stevie" && (len(r.WebAuthn) != 0 || r.MFAResetAt == "") {
			t.Fatalf("after reset %+v", r)
		}
	}
	// --yes skips the question.
	readConfirmWord = func() (string, error) { t.Fatal("asked with --yes"); return "", nil }
	if code, _, errs := runKey(t, "mfa", "reset", "other", "--yes", "--users-file", users, "--state-dir", state); code != 0 {
		t.Fatalf("--yes: %d %s", code, errs)
	}
}

// Every write of the users file holds its lock: a second writer waits.
func TestUsersFileLock(t *testing.T) {
	users, _, _, _ := keyRig(t)
	unlock, err := lockUsersFile(users)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int)
	go func() {
		code, _, _ := runKey(t, "key", "del", "stevie", "solo", "--users-file", users, "--state-dir", t.TempDir())
		done <- code
	}()
	select {
	case <-done:
		t.Fatal("a write ran while the lock was held")
	case <-time.After(200 * time.Millisecond):
	}
	unlock()
	if code := <-done; code != 0 {
		t.Fatalf("after the lock: %d", code)
	}
}

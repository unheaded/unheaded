// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const issuerUID = 735

// playRoot runs the host commands as root would run them: owners holds who
// owns a path (root when not named), and what is given away is recorded by
// the name it was opened under, a temporary file under its directory.
func playRoot(t *testing.T, owners map[string]int) map[string]int {
	t.Helper()
	oe, oo, oc, of := hostEUID, ownerOf, chownFile, fileOwner
	t.Cleanup(func() { hostEUID, ownerOf, chownFile, fileOwner = oe, oo, oc, of })
	given := map[string]int{}
	hostEUID = func() int { return 0 }
	ownerOf = func(p string) (int, int, error) {
		if _, err := os.Lstat(p); err != nil {
			return 0, 0, err
		}
		p = strings.TrimSuffix(p, "/.")
		if uid := owners[p]; uid != 0 {
			return uid, uid + 1, nil
		}
		return 0, 0, nil
	}
	fileOwner = func(*os.File) (int, int, error) { return 0, 0, nil } // a lock found is root's
	chownFile = func(f *os.File, uid, gid int) error {
		if gid != uid+1 {
			t.Errorf("%s given to %d:%d", f.Name(), uid, gid)
		}
		name := filepath.Base(f.Name())
		if strings.HasPrefix(name, ".") {
			name = name[:strings.LastIndex(name, "-")]
			name = strings.TrimSuffix(name, ".json")
			if strings.HasSuffix(name, ".lock") {
				name = name[1:]
			}
		}
		given[name] = uid
		return nil
	}
	return given
}

// Every host command that writes, run as root, leaves the file and its lock
// with the account the directory is for.
func TestRootLeavesTheIssuersFilesToTheIssuer(t *testing.T) {
	cheapDefaults(t)
	for name, args := range map[string][]string{
		"add":       {"add", "newone", "--roles", "viewer", "--password-stdin"},
		"passwd":    {"passwd", "stevie", "--password-stdin"},
		"key del":   {"key", "del", "stevie", "solo"},
		"mfa reset": {"mfa", "reset", "stevie", "--yes"},
		"del":       {"del", "other"},
	} {
		users, _, _, _ := keyRig(t)
		given := playRoot(t, map[string]int{filepath.Dir(users): issuerUID})
		code, _, errs := runCmd(t, newPassword+"\n", append(append([]string{"user"}, args...), "--users-file", users)...)
		if code != 0 || given["users.json.lock"] != issuerUID || given[".users"] != issuerUID {
			t.Errorf("%s: exit %d %s, given %v", name, code, errs, given)
		}
	}
	users, state, _, _ := keyRig(t)
	dir := filepath.Dir(users)
	given := playRoot(t, map[string]int{state: issuerUID})
	code, _, errs := runKey(t, "key", "enrol-code", "stevie", "--users-file", users, "--state-dir", state)
	if code != 0 || given["enrol-codes.json.lock"] != issuerUID || given[".enrol-codes"] != issuerUID {
		t.Errorf("enrol-code: exit %d %s, given %v", code, errs, given)
	}
	// A file that has an owner of its own keeps it.
	given = playRoot(t, map[string]int{dir: issuerUID, users: 900})
	if code, _, errs := runCmd(t, newPassword+"\n", "user", "passwd", "stevie", "--password-stdin", "--users-file", users); code != 0 || given[".users"] != 900 || given["users.json.lock"] != 900 {
		t.Errorf("an owned file: exit %d %s, given %v", code, errs, given)
	}
}

// In a directory that is root's, a host command changes nothing, asks for
// no password and says what to run.
func TestRootRefusesRootsDirectory(t *testing.T) {
	cheapDefaults(t)
	users, state, _, _ := keyRig(t)
	old := readPassword
	t.Cleanup(func() { readPassword = old })
	readPassword = func(io.Writer, string) (string, error) {
		t.Error("asked for a password")
		return newPassword, nil
	}
	given := playRoot(t, nil)
	tree := func() string {
		var b strings.Builder
		_ = filepath.WalkDir(filepath.Dir(users), func(p string, d fs.DirEntry, _ error) error {
			raw, _ := os.ReadFile(p)
			b.WriteString(p + "\n" + string(raw))
			return nil
		})
		return b.String()
	}
	before := tree()
	for _, args := range [][]string{
		{"add", "newone", "--roles", "viewer"},
		{"passwd", "stevie"},
		{"key", "del", "stevie", "solo"},
		{"mfa", "reset", "stevie", "--yes"},
		{"del", "other"},
		{"key", "enrol-code", "stevie", "--state-dir", state},
	} {
		code, out, errs := runKey(t, append(args, "--users-file", users)...)
		dir := filepath.Dir(users)
		if args[1] == "enrol-code" {
			dir = state
		}
		if code != 1 || out != "" || !strings.Contains(errs, "nothing was changed") || !strings.Contains(errs, "chown -h unheaded-auth:unheaded-auth "+dir) {
			t.Errorf("%v: exit %d out %q err %q", args, code, out, errs)
		}
	}
	if tree() != before || len(given) != 0 {
		t.Error("a refused command changed something")
	}
}

// A lock that is the issuer's already stays the file it is.
func TestRootKeepsAGoodLock(t *testing.T) {
	cheapDefaults(t)
	users, _, _, _ := keyRig(t)
	mustWrite(t, users+".lock", nil)
	before, err := os.Lstat(users + ".lock")
	mustDo(t, err)
	given := playRoot(t, map[string]int{filepath.Dir(users): issuerUID})
	fileOwner = func(*os.File) (int, int, error) { return issuerUID, issuerUID + 1, nil }
	if code, _, errs := runCmd(t, newPassword+"\n", "user", "passwd", "stevie", "--password-stdin", "--users-file", users); code != 0 {
		t.Fatal(errs)
	}
	after, err := os.Lstat(users + ".lock")
	if err != nil || !os.SameFile(before, after) || given["users.json.lock"] != 0 {
		t.Errorf("the lock was replaced: %v, given %v", err, given)
	}
}

// A lock the account cannot open says what to run, at the command and in
// the issuer's log.
func TestLockOfAnotherAccountSaysWhatToRun(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	cheapDefaults(t)
	r := newMFARig(t, nil)
	logs := captureLog(t)
	code := r.hostCode(t, "nokey")
	for _, p := range []string{r.f.usersFile + ".lock", filepath.Join(r.state, enrolCodesFile+".lock")} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
	}
	if c, _, errs := runCmd(t, newPassword+"\n", "user", "passwd", "boss", "--password-stdin", "--users-file", r.f.usersFile); c != 1 || !strings.Contains(errs, "sudo unheaded-auth user fix-owner --users-file "+r.f.usersFile) {
		t.Errorf("exit %d %q", c, errs)
	}
	if c, _ := r.post(t, "/mfa/enrol/begin", r.tokenOf(t, "nokey"), map[string]any{"password": mfaPassword, "code": code}); c != 401 {
		t.Errorf("begin: %d", c)
	}
	if !strings.Contains(logs.String(), "host codes cannot be read") || !strings.Contains(logs.String(), "sudo unheaded-auth user fix-owner --state-dir "+r.state) {
		t.Errorf("the issuer's log does not say why:\n%s", logs)
	}
}

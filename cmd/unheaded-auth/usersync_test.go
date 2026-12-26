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
)

// Review finding F6 of S-KEY-GATE (closed 2026-12-22): what the host
// commands write to the users file is in force at the next login, with no
// SIGHUP, and a reset is counted across a restart. No test here calls
// ReloadUsers: the issuer has to notice the file by itself.

func confirmReset(t *testing.T) {
	t.Helper()
	prev := readConfirmWord
	readConfirmWord = func() (string, error) { return "reset", nil }
	t.Cleanup(func() { readConfirmWord = prev })
}

// A key removed at the host no longer logs in, and the other still does
// (the review's probe TestProbeKeyDelTakesEffectFinding).
func TestKeyDelTakesEffectWithoutReload(t *testing.T) {
	r := newMFARig(t, nil)
	if c, _, errs := runKey(t, "key", "del", "boss", "k1", "--users-file", r.f.usersFile); c != 0 {
		t.Fatalf("key del: %s", errs)
	}
	_, out := r.first(t, "boss")
	if out["mfa_required"] != true {
		t.Fatalf("first step after key del: %v", out)
	}
	pk, _ := out["public_key"].(map[string]any)
	if allow, _ := pk["allowCredentials"].([]any); len(allow) != 1 {
		t.Fatalf("the options still name the removed key: %v", pk["allowCredentials"])
	}
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out))); code != 401 {
		t.Fatalf("a key removed at the host: %d, want 401", code)
	}
	_, out = r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k2, challengeOf(t, out))); code != 200 {
		t.Fatalf("the key that was kept: %d, want 200", code)
	}
}

// A ticket given before the key was removed does not let that key in: the
// key step reads the file as it is now.
func TestKeyDelBetweenTheTwoSteps(t *testing.T) {
	r := newMFARig(t, nil)
	_, out := r.first(t, "boss")
	if c, _, errs := runKey(t, "key", "del", "boss", "k1", "--users-file", r.f.usersFile); c != 0 {
		t.Fatalf("key del: %s", errs)
	}
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out))); code != 401 {
		t.Fatalf("a key removed after the password step: %d, want 401", code)
	}
}

// A reset at the host: the next login is the enrol-only one, the old key is
// gone, and the reset is counted once with its audit line.
func TestMFAResetTakesEffectWithoutReload(t *testing.T) {
	r := newMFARig(t, nil)
	logs := captureLog(t)
	confirmReset(t)
	before := mfaResets.Value()
	_, held := r.first(t, "boss") // a ticket from before the reset
	if code, _, errs := runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile, "--state-dir", r.state); code != 0 {
		t.Fatal(errs)
	}
	if code, _ := r.second(t, held["ticket"].(string), assertionOf(r.k1, challengeOf(t, held))); code != 401 {
		t.Fatalf("a key removed by the reset: %d, want 401", code)
	}
	code, out := r.first(t, "boss")
	if code != 200 || out["mfa_required"] != nil || out["access_token"] == nil {
		t.Fatalf("after the reset: %d %v", code, out)
	}
	if id := r.claims(t, out["access_token"].(string)); len(id.Roles) != 0 {
		t.Fatalf("after the reset the token holds roles %v", id.Roles)
	}
	r.first(t, "boss")
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("resets counted: %v, want %v", got, before+1)
	}
	if n := strings.Count(logs.String(), `"event":"auth.mfa_reset"`); n != 1 {
		t.Fatalf("%d auth.mfa_reset lines, want 1:\n%s", n, logs)
	}
}

// A service's key check (mfa_assert.go) reads the file as it is now too.
func TestKeyDelTakesEffectForAService(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd")
	agentd := f.Bearer("zhen-agentd", serviceName)
	chal, c64 := newChallenge(t)
	if code, out := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": c64, "auth_time": r.clock.Now().Unix()}); code != 200 {
		t.Fatalf("begin: %d %v", code, out)
	}
	if c, _, errs := runKey(t, "key", "del", "boss", "k1", "--users-file", r.f.usersFile); c != 0 {
		t.Fatalf("key del: %s", errs)
	}
	if code, _ := r.postAuth(t, "/mfa/assert/verify", agentd, map[string]any{"user": "boss", "challenge": c64, "assertion": assertionOf(r.k1, chal)}); code != 401 {
		t.Fatalf("a removed key for a service: %d, want 401", code)
	}
	confirmReset(t)
	if code, _, errs := runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile, "--state-dir", r.state); code != 0 {
		t.Fatal(errs)
	}
	_, c64 = newChallenge(t)
	if code, _ := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": c64, "auth_time": r.clock.Now().Unix()}); code != 404 {
		t.Fatalf("begin after the reset: %d, want 404 (no keys)", code)
	}
}

// user add and user del are in force at the next login as well: the same
// check stands before every read of the users.
func TestUserAddDelTakeEffectWithoutReload(t *testing.T) {
	r := newMFARig(t, nil)
	if code, _, errs := runKey(t, "del", "dev", "--users-file", r.f.usersFile); code != 0 {
		t.Fatal(errs)
	}
	if code, _ := r.first(t, "dev"); code != 401 {
		t.Fatalf("a removed user: %d, want 401", code)
	}
}

// A changed file the issuer cannot use is refused as at SIGHUP: the users
// already loaded stay, it is said once and not at every login, and the
// file is taken when it is good again.
func TestChangedUsersFileRefusedKeepsTheOld(t *testing.T) {
	r := newMFARig(t, nil)
	logs := captureLog(t)
	good, err := os.ReadFile(r.f.usersFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.f.usersFile, []byte(`{"users":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_, out := r.first(t, "boss")
		if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k2, challengeOf(t, out))); code != 200 {
			t.Fatalf("login while the file on disk is broken: %d, want 200 (the users already loaded)", code)
		}
	}
	if usersFileRefused.Value() != 1 {
		t.Fatal("unheaded_auth_users_file_refused is not 1 while the file on disk is refused")
	}
	if n := strings.Count(logs.String(), "auth.users_file_refused"); n != 1 {
		t.Fatalf("the refusal was logged %d times, want once:\n%s", n, logs)
	}
	// The repaired file, one key fewer: taken at the next login.
	if err := os.WriteFile(r.f.usersFile, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if c, _, errs := runKey(t, "key", "del", "boss", "k2", "--users-file", r.f.usersFile); c != 0 {
		t.Fatalf("key del: %s", errs)
	}
	_, out := r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k2, challengeOf(t, out))); code != 401 {
		t.Fatalf("the removed key once the file is good again: %d, want 401", code)
	}
	if usersFileRefused.Value() != 0 {
		t.Fatal("unheaded_auth_users_file_refused stays 1 after a good load")
	}
}

// A refusal that was not the file's fault (the review of 2026-12-22 ran the
// issuer out of descriptors) must not be kept as "looked at": the same file
// is read again at the next look, and the key removed in it is then gone.
func TestRefusedUsersFileIsReadAgain(t *testing.T) {
	r := newMFARig(t, nil)
	logs := captureLog(t)
	if c, _, errs := runKey(t, "key", "del", "boss", "k1", "--users-file", r.f.usersFile); c != 0 {
		t.Fatalf("key del: %s", errs)
	}
	real := loadUsersForIssuer
	t.Cleanup(func() { loadUsersForIssuer = real })
	loadUsersForIssuer = func(string) (map[string]user, error) { return nil, os.ErrPermission }
	for range 2 {
		r.iss.syncUsers() // refused twice, the file unchanged
	}
	if usersFileRefused.Value() != 1 {
		t.Fatal("unheaded_auth_users_file_refused is not 1 after a refused load")
	}
	if n := strings.Count(logs.String(), "auth.users_file_refused"); n != 1 {
		t.Fatalf("one file refused twice was logged %d times, want once:\n%s", n, logs)
	}
	loadUsersForIssuer = real
	_, out := r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out))); code != 401 {
		t.Fatalf("the removed key after a refusal that has passed: %d, want 401 (the file must be read again though it did not change)", code)
	}
	if usersFileRefused.Value() != 0 {
		t.Fatal("unheaded_auth_users_file_refused stays 1 after the file loaded")
	}
}

// A refused file first met by SIGHUP is in the log too, once, and a second,
// different bad file is logged as well (second review, 2026-12-22).
func TestRefusalIsLoggedOncePerVersionByEveryRoad(t *testing.T) {
	r := newMFARig(t, nil)
	logs := captureLog(t)
	count := func() int { return strings.Count(logs.String(), "auth.users_file_refused") }
	if err := os.WriteFile(r.f.usersFile, []byte(`{"users":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.iss.ReloadUsers(); err == nil {
		t.Fatal("SIGHUP's reload took a malformed file")
	}
	r.iss.syncUsers()
	r.iss.syncUsers()
	if n := count(); n != 1 {
		t.Fatalf("a bad file met by SIGHUP and then twice by a look: logged %d times, want once", n)
	}
	if err := os.WriteFile(r.f.usersFile, []byte(`{"users": 7, "x": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.iss.syncUsers()
	if n := count(); n != 2 {
		t.Fatalf("a second, different bad file: %d lines in all, want 2", n)
	}
}

// Every part of a stamp counts: a repair by chown changes only the owner
// and the change time, a restore from a copy may change only the inode.
func TestFileStampTellsVersionsApart(t *testing.T) {
	base := fileStamp{seen: true, dev: 1, ino: 2, mtime: 3, ctime: 4, size: 5, mode: 0o600, uid: 6, gid: 7}
	for name, change := range map[string]func(*fileStamp){
		"seen": func(s *fileStamp) { s.seen = false }, "dev": func(s *fileStamp) { s.dev++ },
		"ino": func(s *fileStamp) { s.ino++ }, "mtime": func(s *fileStamp) { s.mtime++ },
		"ctime": func(s *fileStamp) { s.ctime++ }, "size": func(s *fileStamp) { s.size++ },
		"mode": func(s *fileStamp) { s.mode = 0o640 }, "uid": func(s *fileStamp) { s.uid++ },
		"gid": func(s *fileStamp) { s.gid++ },
	} {
		other := base
		change(&other)
		if other == base {
			t.Errorf("a stamp that differs in %s reads as the same file", name)
		}
	}
	// A real file: its stamp has every part, and a chmod (which moves
	// only mode and change time) is another version.
	f := filepath.Join(t.TempDir(), "users.json")
	if err := os.WriteFile(f, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	one := stampOf(f)
	if !one.seen || one.ino == 0 || one.ctime == 0 || one.mtime == 0 || one.size != 2 {
		t.Fatalf("stamp of a real file: %+v", one)
	}
	if err := os.Chmod(f, 0o640); err != nil {
		t.Fatal(err)
	}
	if stampOf(f) == one {
		t.Fatal("a chmod left the stamp unchanged")
	}
	if (stampOf(filepath.Join(t.TempDir(), "absent")) != fileStamp{}) {
		t.Fatal("a missing file has a stamp")
	}
}

// A file that group or others can read is refused when it changes, as it is
// at start; and a file that is gone keeps the users already loaded.
func TestChangedUsersFileUnreadableKeepsTheOld(t *testing.T) {
	r := newMFARig(t, nil)
	if c, _, errs := runKey(t, "key", "del", "boss", "k1", "--users-file", r.f.usersFile); c != 0 {
		t.Fatalf("key del: %s", errs)
	}
	if err := os.Chmod(r.f.usersFile, 0o644); err != nil {
		t.Fatal(err)
	}
	// The file with k1 removed was never loaded: k1 is still in force. This
	// is the SIGHUP rule, and the gauge says the file on disk is not in use.
	_, out := r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out))); code != 200 {
		t.Fatalf("login while the file is refused for its mode: %d, want 200", code)
	}
	if usersFileRefused.Value() != 1 {
		t.Fatal("unheaded_auth_users_file_refused is not 1")
	}
	// A chmod alone is a change the issuer sees.
	if err := os.Chmod(r.f.usersFile, 0o600); err != nil {
		t.Fatal(err)
	}
	_, out = r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out))); code != 401 {
		t.Fatalf("the removed key once the mode is right: %d, want 401", code)
	}
	if err := os.Remove(r.f.usersFile); err != nil {
		t.Fatal(err)
	}
	_, out = r.first(t, "boss")
	if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k2, challengeOf(t, out))); code != 200 {
		t.Fatalf("login while the file is gone: %d, want 200", code)
	}
	if usersFileRefused.Value() != 1 {
		t.Fatal("unheaded_auth_users_file_refused is not 1 while the file is gone")
	}
}

// With nobody logging in, the watcher still sees the reset: the mail does
// not wait for the next login.
func TestWatchUsersCountsAResetWithNoLogin(t *testing.T) {
	r := newMFARig(t, nil)
	confirmReset(t)
	before := mfaResets.Value()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.iss.watchUsers(ctx, 5*time.Millisecond)
	if code, _, errs := runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile, "--state-dir", r.state); code != 0 {
		t.Fatal(errs)
	}
	deadline := time.Now().Add(5 * time.Second)
	for mfaResets.Value() != before+1 {
		if time.Now().After(deadline) {
			t.Fatal("the watcher did not count the reset")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A reset followed by a restart instead of a reload is counted at the start
// (the review's probe TestProbeResetAfterRestartFinding), and only once.
func TestMFAResetCountedAfterRestart(t *testing.T) {
	r := newMFARig(t, nil)
	logs := captureLog(t)
	confirmReset(t)
	before := mfaResets.Value()
	if code, _, errs := runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile, "--state-dir", r.state); code != 0 {
		t.Fatal(errs)
	}
	// The issuer restarts (docker compose restart) and never saw the file.
	serve(t, r.f, func(c *issuerConfig) { c.StateDir = r.state })
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("a reset followed by a restart: counted %v, want %v", got, before+1)
	}
	if n := strings.Count(logs.String(), `"event":"auth.mfa_reset"`); n != 1 {
		t.Fatalf("%d auth.mfa_reset lines, want 1:\n%s", n, logs)
	}
	// A second restart, and the first issuer's own next look at the file:
	// the same reset is not counted again.
	serve(t, r.f, func(c *issuerConfig) { c.StateDir = r.state })
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("one reset counted again at the next restart: %v", got)
	}
}

// A reset the running issuer counted is not counted again at the restart.
func TestMFAResetCountedOnceAcrossRestart(t *testing.T) {
	r := newMFARig(t, nil)
	confirmReset(t)
	before := mfaResets.Value()
	if code, _, errs := runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile, "--state-dir", r.state); code != 0 {
		t.Fatal(errs)
	}
	r.first(t, "boss")
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("the running issuer counted %v, want %v", got, before+1)
	}
	serve(t, r.f, func(c *issuerConfig) { c.StateDir = r.state })
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("counted again at the restart: %v", got)
	}
}

// The first start with no record (a deployment that ran before the record
// existed): the resets already in the users file are the baseline, never
// one event for each. The record is written, so the next reset counts.
func TestMFAResetBaselineOnFirstStart(t *testing.T) {
	r := newMFARig(t, nil)
	confirmReset(t)
	if code, _, errs := runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile, "--state-dir", r.state); code != 0 {
		t.Fatal(errs)
	}
	fresh := t.TempDir() // a state directory with no record
	before := mfaResets.Value()
	serve(t, r.f, func(c *issuerConfig) { c.StateDir = fresh })
	if got := mfaResets.Value(); got != before {
		t.Fatalf("an old reset counted at the first start: %v, want %v", got, before)
	}
	raw, err := os.ReadFile(filepath.Join(fresh, mfaResetsFile))
	if err != nil {
		t.Fatalf("the record was not written at the first start: %v", err)
	}
	if !strings.Contains(string(raw), `"boss"`) {
		t.Fatalf("the record does not hold the baseline: %s", raw)
	}
	if st, err := os.Stat(filepath.Join(fresh, mfaResetsFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the record's mode: %v %v", st.Mode().Perm(), err)
	}
	// A later reset of another user, then a restart: counted.
	if code, _, errs := runKey(t, "mfa", "reset", "nokey", "--users-file", r.f.usersFile, "--state-dir", fresh); code != 0 {
		t.Fatal(errs)
	}
	serve(t, r.f, func(c *issuerConfig) { c.StateDir = fresh })
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("a reset after the baseline, then a restart: %v, want %v", got, before+1)
	}
}

// A record that cannot be read refuses the start, as the counters' file
// does; a state directory that cannot be written does not (a deployment
// with no keys may have none), and resets are then counted as before, from
// one reload to the next.
func TestMFAResetRecordBadOrUnwritable(t *testing.T) {
	r := newMFARig(t, nil)
	cfg := r.iss.cfg
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, mfaResetsFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = bad
	if _, err := newIssuer(cfg); err == nil {
		t.Fatal("started on a corrupt record of counted resets")
	}
	open := t.TempDir()
	if err := os.WriteFile(filepath.Join(open, mfaResetsFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = open
	if _, err := newIssuer(cfg); err == nil {
		t.Fatal("started on a record others can read")
	}
	cfg.StateDir = filepath.Join(t.TempDir(), "absent")
	iss, err := newIssuer(cfg)
	if err != nil {
		t.Fatalf("no state directory refused the start: %v", err)
	}
	confirmReset(t)
	before := mfaResets.Value()
	if code, _, errs := runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile, "--state-dir", r.state); code != 0 {
		t.Fatal(errs)
	}
	iss.syncUsers()
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("with no state directory a reset seen while running: %v, want %v", got, before+1)
	}
}

// A users file put back from a backup holds an older mfa_reset_at: that is
// not a reset. The record follows the file, so the newer reset counts again
// if the file comes back.
func TestMFAResetNotCountedWhenTheFileGoesBack(t *testing.T) {
	r := newMFARig(t, nil)
	edit := func(at string) {
		t.Helper()
		uf, err := readUsersFile(r.f.usersFile)
		if err != nil {
			t.Fatal(err)
		}
		findUser(&uf, "nokey").MFAResetAt = at
		if err := writeUsersFile(r.f.usersFile, uf); err != nil {
			t.Fatal(err)
		}
		r.iss.syncUsers()
	}
	before := mfaResets.Value()
	edit("2026-12-20T10:00:00Z")
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("a reset written into the file: %v, want %v", got, before+1)
	}
	edit("2026-12-01T10:00:00Z")
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("an older mfa_reset_at counted as a reset: %v", got)
	}
	edit("")
	if got := mfaResets.Value(); got != before+1 {
		t.Fatalf("a removed mfa_reset_at counted as a reset: %v", got)
	}
}

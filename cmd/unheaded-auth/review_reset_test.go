// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/webauthn/webauthntest"
)

// The security review of the password reset (2026-12-26).

// hostAct is one change of boss's factors at the host.
var hostActs = map[string]func(t *testing.T, r *mfaRig){
	"key del": func(t *testing.T, r *mfaRig) { r.host(t, "", "key", "del", "boss", "k1") },
	"passwd":  func(t *testing.T, r *mfaRig) { r.host(t, mfaPassword+"\n", "passwd", "boss", "--password-stdin") },
	"mfa reset": func(t *testing.T, r *mfaRig) {
		r.host(t, "", "mfa", "reset", "boss", "--yes")
	},
	"user del and add": func(t *testing.T, r *mfaRig) {
		r.host(t, "", "del", "boss")
		r.host(t, mfaPassword+"\n", "add", "boss", "--roles", "admin", "--password-stdin")
	},
}

func (r *mfaRig) host(t *testing.T, stdin string, args ...string) {
	t.Helper()
	cheapDefaults(t)
	if c, _, errs := runCmd(t, stdin, append(append([]string{"user"}, args...), "--users-file", r.f.usersFile)...); c != 0 {
		t.Fatalf("%v: %d %s", args, c, errs)
	}
}

// Finding 2: a login made before a change of the person's factors begins no
// enrolment, though its password and its touch were good, and a restart
// does not forget it.
func TestAnOldLoginBeginsNoEnrolment(t *testing.T) {
	for name, act := range hostActs {
		for _, restart := range []bool{false, true} {
			r := newMFARig(t, nil)
			touch := r.touchToken(t)
			act(t, r)
			if restart {
				r.ts, r.iss = serve(t, r.f, func(c *issuerConfig) { *c = r.iss.cfg })
			}
			// With a code too, for the acts that leave no key: it is the
			// login that is too old.
			code := r.hostCode(t, "boss")
			if c, out := r.post(t, "/mfa/enrol/begin", touch, map[string]any{"password": mfaPassword, "code": code}); c != 401 {
				t.Errorf("%s (restart %v): %d %v, want 401", name, restart, c, out)
			}
		}
	}
	// A login after the act does.
	r := newMFARig(t, nil)
	hostActs["mfa reset"](t, r)
	r.clock.Add(2 * time.Second)
	if c, out := r.enrol(t, r.tokenOf(t, "boss"), map[string]any{"password": mfaPassword, "code": r.hostCode(t, "boss")}, webauthntest.New(webauthntest.ES256, mfaRPID, mfaOrigin), "new"); c != 200 {
		t.Fatalf("after a new login: %d %v", c, out)
	}
}

// Another person's change does not make boss's login old.
func TestAnothersChangeLeavesALoginGood(t *testing.T) {
	r := newMFARig(t, nil)
	touch := r.touchToken(t)
	r.host(t, "", "mfa", "reset", "nokey", "--yes")
	if c, out := r.enrol(t, touch, map[string]any{"password": mfaPassword}, webauthntest.New(webauthntest.ES256, mfaRPID, mfaOrigin), "k3"); c != 200 {
		t.Fatalf("%d %v", c, out)
	}
}

// Finding 2, the step-up: a key check for a service is begun only for a
// login made after the last change. A caller that does not say when the
// person logged in is refused.
func TestAnOldLoginBeginsNoKeyCheck(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd")
	svc := f.Bearer("zhen-agentd", serviceName)
	begin := func(authTime int64) int {
		_, c64 := newChallenge(t)
		body := map[string]any{"user": "boss", "challenge": c64}
		if authTime != 0 {
			body["auth_time"] = authTime
		}
		c, _ := r.postAuth(t, "/mfa/assert/begin", svc, body)
		return c
	}
	login := r.clock.Now().Unix()
	if c := begin(login); c != 200 {
		t.Fatalf("before any change: %d", c)
	}
	if c := begin(0); c != 403 {
		t.Errorf("no auth_time: %d, want 403", c)
	}
	hostActs["key del"](t, r)
	if c := begin(login); c != 403 {
		t.Errorf("a login from before the change: %d, want 403", c)
	}
	if c := begin(login + 2); c != 200 {
		t.Errorf("a login from after the change: %d, want 200", c)
	}
}

// Finding 3: a one-time code dies with the factors it was made under.
func TestTheCodeDiesWithTheFactors(t *testing.T) {
	for name, act := range hostActs {
		r := newMFARig(t, func(c *issuerConfig) { c.MFAMinKeys = 3 }) // boss is below the floor before and after
		code := r.hostCode(t, "boss")
		act(t, r)
		r.clock.Add(2 * time.Second)
		if c, out := r.post(t, "/mfa/enrol/begin", r.tokenOf(t, "boss"), map[string]any{"password": mfaPassword, "code": code}); c != 401 {
			t.Errorf("%s: %d %v, want 401", name, c, out)
		}
		if c, out := r.post(t, "/mfa/enrol/begin", r.tokenOf(t, "boss"), map[string]any{"password": mfaPassword, "code": r.hostCode(t, "boss")}); c != 200 {
			t.Errorf("%s, a new code: %d %v, want 200", name, c, out)
		}
	}
}

// Finding 6: the mark is of the keys, not of how many there are.
func TestAKeySwappedEndsAnEnrolment(t *testing.T) {
	r := newMFARig(t, nil)
	e := r.beginEnrolment(t, r.touchToken(t), map[string]any{"password": mfaPassword})
	uf, err := readUsersFile(r.f.usersFile)
	if err != nil {
		t.Fatal(err)
	}
	findUser(&uf, "boss").WebAuthn[0] = keyRecordFor(webauthntest.New(webauthntest.ES256, mfaRPID, mfaOrigin), "k1")
	if err := writeUsersFile(r.f.usersFile, uf); err != nil {
		t.Fatal(err)
	}
	if c, out := r.post(t, "/mfa/enrol/finish", e.tok, e.finish); c != 401 {
		t.Fatalf("%d %v, want 401", c, out)
	}
}

// Finding 5: what is added is told as what is removed is.
func TestAdditionsAreAudited(t *testing.T) {
	r := newMFARig(t, nil)
	logs := captureLog(t)
	uf, err := readUsersFile(r.f.usersFile)
	if err != nil {
		t.Fatal(err)
	}
	dev := findUser(&uf, "dev")
	dev.Roles = []string{"admin", "operator"}
	dev.WebAuthn = []keyRecord{keyRecordFor(webauthntest.New(webauthntest.ES256, mfaRPID, mfaOrigin), "planted")}
	if err := writeUsersFile(r.f.usersFile, uf); err != nil {
		t.Fatal(err)
	}
	r.host(t, newPassword+"\n", "add", "newone", "--roles", "viewer", "--password-stdin")
	// Told once, by the next start.
	for range 2 {
		serve(t, r.f, func(c *issuerConfig) { *c = r.iss.cfg })
	}
	if got := events(t, logs, "auth.roles_changed"); len(got) != 1 || got[0]["user"] != "dev" || len(got[0]["roles"].([]any)) != 2 || got[0]["before"].([]any)[0] != "operator" {
		t.Errorf("roles_changed: %v", got)
	}
	if got := events(t, logs, "auth.key_added"); len(got) != 1 || got[0]["user"] != "dev" || got[0]["key"] != "planted" {
		t.Errorf("key_added: %v", got)
	}
	if got := events(t, logs, "auth.user_added"); len(got) != 1 || got[0]["user"] != "newone" || got[0]["roles"].([]any)[0] != "viewer" {
		t.Errorf("user_added: %v", got)
	}
}

// Findings 1 and 4: whatever the issuer put where root looks for the lock,
// root gives none of it away and follows none of it. It puts a lock of its
// own there.
func TestRootMakesItsOwnLock(t *testing.T) {
	secret := []byte("root's own")
	for name, plant := range map[string]func(t *testing.T, lock, target string){
		"a file with a secret renamed there": func(t *testing.T, lock, _ string) { mustWrite(t, lock, secret) },
		"an empty file root may still fill":  func(t *testing.T, lock, _ string) { mustWrite(t, lock, nil) },
		"a link to a file outside":           func(t *testing.T, lock, target string) { mustDo(t, os.Symlink(target, lock)) },
		"a link to a file beside it": func(t *testing.T, lock, _ string) {
			beside := filepath.Join(filepath.Dir(lock), "backup")
			mustWrite(t, beside, secret)
			mustDo(t, os.Symlink("backup", lock))
		},
		"a link to nothing": func(t *testing.T, lock, target string) { mustDo(t, os.Symlink(target+".absent", lock)) },
		"a hard link":       func(t *testing.T, lock, target string) { mustDo(t, os.Link(target, lock)) },
		"a pipe":            func(t *testing.T, lock, _ string) { mustDo(t, syscall.Mkfifo(lock, 0o600)) },
	} {
		t.Run(name, func(t *testing.T) {
			users, _, _, _ := keyRig(t)
			lock, target := users+".lock", filepath.Join(t.TempDir(), "target")
			mustWrite(t, target, secret)
			plant(t, lock, target)
			planted, err := os.Lstat(lock)
			mustDo(t, err)
			// ext4 gives a freed inode's number to the next file, which would
			// then read as the planted one: a second name keeps it in use.
			mustDo(t, os.Link(lock, lock+".kept"))
			playRoot(t, map[string]int{filepath.Dir(users): issuerUID})
			chownFile = func(f *os.File, _, _ int) error {
				st, err := f.Stat()
				if err != nil {
					return err
				}
				if os.SameFile(st, planted) || st.Size() != 0 {
					t.Errorf("gave away what was there: %s", f.Name())
				}
				if tst, _ := os.Stat(target); os.SameFile(st, tst) {
					t.Error("gave away the target")
				}
				return nil
			}
			cheapDefaults(t)
			if code, _, errs := runCmd(t, newPassword+"\n", "user", "passwd", "stevie", "--password-stdin", "--users-file", users); code != 0 {
				t.Fatalf("exit %d %s", code, errs)
			}
			now, err := os.Lstat(lock)
			if err != nil || os.SameFile(now, planted) || !now.Mode().IsRegular() || now.Size() != 0 || now.Mode().Perm() != 0o600 {
				t.Errorf("the lock afterwards: %v %v", now, err)
			}
			if raw, _ := os.ReadFile(target); !bytes.Equal(raw, secret) {
				t.Error("the target changed")
			}
			if _, err := os.Lstat(target + ".absent"); err == nil {
				t.Error("made the target of a link")
			}
		})
	}
}

// The account's own command follows no link either.
func TestTheLockIsNoLink(t *testing.T) {
	users, _, _, _ := keyRig(t)
	target := filepath.Join(filepath.Dir(users), "other")
	mustWrite(t, target, nil)
	mustDo(t, os.Symlink("other", users+".lock"))
	if unlock, err := lockUsersFile(users); err == nil {
		unlock()
		t.Fatal("locked through a link")
	}
	mustDo(t, os.Remove(users+".lock"))
	mustDo(t, syscall.Mkfifo(users+".lock", 0o600))
	if unlock, err := lockUsersFile(users); err == nil {
		unlock()
		t.Fatal("locked a pipe")
	}
}

// A users file or a code file that is a link: root reads nothing through it.
func TestRootReadsThroughNoLink(t *testing.T) {
	users, state, _, _ := keyRig(t)
	other, _, _, _ := keyRig(t)
	mustDo(t, os.Remove(users))
	mustDo(t, os.Symlink(other, users))
	dir := filepath.Dir(users)
	playRoot(t, map[string]int{dir: issuerUID, state: issuerUID, filepath.Dir(other): issuerUID})
	cheapDefaults(t)
	if code, _, _ := runCmd(t, newPassword+"\n", "user", "passwd", "stevie", "--password-stdin", "--users-file", users); code != 1 {
		t.Errorf("passwd through a link: exit %d, want 1", code)
	}
	mustDo(t, os.Symlink(other, filepath.Join(state, enrolCodesFile)))
	if code, _, _ := runKey(t, "key", "enrol-code", "stevie", "--users-file", other, "--state-dir", state); code != 1 {
		t.Errorf("enrol-code through a link: exit %d, want 1", code)
	}
	// Root's own link in root's own directory is an administrator's choice.
	playRoot(t, nil)
	if _, err := loadUsers(users); err != nil {
		t.Errorf("root's own link: %v", err)
	}
}

// A waiter that held on to a lock file since replaced takes the new one.
func TestAReplacedLockIsTakenAgain(t *testing.T) {
	users, _, _, _ := keyRig(t)
	unlock, err := lockUsersFile(users)
	mustDo(t, err)
	got := make(chan func(), 1)
	go func() {
		u, err := lockUsersFile(users)
		if err != nil {
			t.Error(err)
			u = func() {}
		}
		got <- u
	}()
	time.Sleep(200 * time.Millisecond) // the waiter is on the first file
	mustWrite(t, users+".new", nil)
	mustDo(t, os.Rename(users+".new", users+".lock"))
	held, err := os.OpenFile(users+".lock", os.O_RDWR, 0)
	mustDo(t, err)
	defer held.Close()
	mustDo(t, syscall.Flock(int(held.Fd()), syscall.LOCK_EX))
	unlock()
	select {
	case <-got:
		t.Fatal("two holders: one of the old lock file, one of the new")
	case <-time.After(300 * time.Millisecond):
	}
	mustDo(t, syscall.Flock(int(held.Fd()), syscall.LOCK_UN))
	(<-got)()
}

// The lock root puts in the place of another is held, not only there.
func TestRootsNewLockIsHeld(t *testing.T) {
	users, _, _, _ := keyRig(t)
	mustWrite(t, users+".lock", nil)
	playRoot(t, map[string]int{filepath.Dir(users): issuerUID})
	unlock, err := lockUsersFile(users)
	mustDo(t, err)
	f, err := os.OpenFile(users+".lock", os.O_RDWR, 0)
	mustDo(t, err)
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Error("the new lock is free while root writes")
	}
	unlock()
	mustDo(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
}

// A role changed alone is told too.
func TestARoleChangedAloneIsAudited(t *testing.T) {
	r := newMFARig(t, nil)
	logs := captureLog(t)
	uf, err := readUsersFile(r.f.usersFile)
	mustDo(t, err)
	findUser(&uf, "dev").Roles = []string{"admin"}
	mustDo(t, writeUsersFile(r.f.usersFile, uf))
	r.iss.syncUsers()
	if got := events(t, logs, "auth.roles_changed"); len(got) != 1 || got[0]["user"] != "dev" {
		t.Fatalf("roles_changed: %v", got)
	}
}

// The file replaced between the issuer's look and its read: the change is
// dated by the file that was read, not by the one looked at.
func TestAChangeBetweenLookAndReadIsDatedLate(t *testing.T) {
	r := newMFARig(t, nil)
	time.Sleep(1100 * time.Millisecond) // the file looked at is a second older than the login
	r.clock.Add(time.Since(r.clock.Now()))
	touch := r.touchToken(t)
	old := loadUsersForIssuer
	t.Cleanup(func() { loadUsersForIssuer = old })
	loadUsersForIssuer = func(p string) (map[string]user, error) {
		loadUsersForIssuer = old
		hostActs["key del"](t, r)
		return old(p)
	}
	mustDo(t, r.iss.ReloadUsers())
	if c, out := r.post(t, "/mfa/enrol/begin", touch, map[string]any{"password": mfaPassword}); c != 401 {
		t.Fatalf("%d %v, want 401", c, out)
	}
}

// A code with no mark, of an older command, is refused.
func TestACodeWithoutAMarkIsRefused(t *testing.T) {
	r := newMFARig(t, nil)
	code := r.hostCode(t, "nokey")
	path := filepath.Join(r.state, enrolCodesFile)
	codes, err := readEnrolCodes(path)
	mustDo(t, err)
	c := codes["nokey"]
	c.Mark = ""
	codes["nokey"] = c
	raw, err := json.Marshal(codes)
	mustDo(t, err)
	mustWrite(t, path, raw)
	if c, out := r.post(t, "/mfa/enrol/begin", r.tokenOf(t, "nokey"), map[string]any{"password": mfaPassword, "code": code}); c != 401 {
		t.Fatalf("%d %v, want 401", c, out)
	}
}

// A user the issuer has no record of: no login of theirs is new enough.
func TestAnUnrecordedUsersLoginIsOld(t *testing.T) {
	r := newMFARig(t, nil)
	now := r.clock.Now().Unix()
	if r.iss.loginIsOld("boss", now) {
		t.Fatal("a recorded user's login of today reads as old")
	}
	if !r.iss.loginIsOld("nobody", now) || !r.iss.loginIsOld("", now) {
		t.Fatal("a login of a user with no record reads as new")
	}
}

// The lock is held and not let go (a stuck command, or an issuer that is
// not to be trusted): each command that needs it gives up, changes nothing
// and says who holds it.
func TestAHeldLockIsNotWaitedForForever(t *testing.T) {
	t.Setenv(envLockWait, "300ms")
	cheapDefaults(t)
	users, state, _, _ := keyRig(t)
	unlock, err := lockUsersFile(users)
	mustDo(t, err)
	defer unlock()
	before, err := os.ReadFile(users)
	mustDo(t, err)
	who := fmt.Sprintf("process %d", os.Getpid())
	for name, root := range map[string]bool{"as the account": false, "as root": true} {
		for _, args := range [][]string{
			{"mfa", "reset", "stevie", "--yes"},
			{"key", "del", "stevie", "solo"},
			{"passwd", "stevie", "--password-stdin"},
			{"del", "other"},
			{"fix-owner"},
		} {
			if args[0] == "fix-owner" && !root {
				continue
			}
			func() {
				if root {
					oe, oo, oc, of := hostEUID, ownerOf, chownFile, fileOwner
					defer func() { hostEUID, ownerOf, chownFile, fileOwner = oe, oo, oc, of }()
					playRoot(t, map[string]int{filepath.Dir(users): issuerUID})
				}
				start := time.Now()
				code, out, errs := runCmd(t, newPassword+"\n", append(append([]string{"user"}, args...), "--users-file", users)...)
				if code != 1 || out != "" || time.Since(start) > 5*time.Second {
					t.Errorf("%s %v: exit %d %q after %v", name, args, code, out, time.Since(start))
				}
				for _, want := range []string{who, "300ms", "nothing was changed"} {
					if !strings.Contains(errs, want) {
						t.Errorf("%s %v: does not say %q: %s", name, args, want, errs)
					}
				}
			}()
		}
	}
	if after, _ := os.ReadFile(users); !bytes.Equal(before, after) {
		t.Error("a command that gave up changed the file")
	}
	// The issuer's own wait is bounded too: an enrolment is refused, not hung.
	iss := &issuer{cfg: issuerConfig{UsersFile: users}}
	if err := iss.addKey("stevie", "", keyRecord{}); err == nil || !strings.Contains(err.Error(), who) {
		t.Errorf("addKey: %v", err)
	}
	t.Setenv(envLockWait, "soon")
	if _, err := lockUsersFile(filepath.Join(state, "x")); err == nil {
		t.Error("a wait that cannot be read was taken")
	}
}

func TestFixOwner(t *testing.T) {
	users, state, _, _ := keyRig(t)
	before, _ := os.ReadFile(users)
	codes := filepath.Join(state, enrolCodesFile)
	if c, _, errs := runKey(t, "key", "enrol-code", "stevie", "--users-file", users, "--state-dir", state); c != 0 {
		t.Fatal(errs)
	}
	codesBefore, _ := os.ReadFile(codes)
	if c, _, _ := runKey(t, "fix-owner", "--users-file", users); c != 2 {
		t.Errorf("not root: exit %d, want 2", c)
	}
	// The files are a third account's: the directory says whose they are.
	given := playRoot(t, map[string]int{filepath.Dir(users): issuerUID, state: issuerUID, users: 900, codes: 900})
	if c, _, errs := runKey(t, "fix-owner", "--users-file", users, "--state-dir", state); c != 0 {
		t.Fatal(errs)
	}
	for _, n := range []string{"users.json.lock", ".users", "enrol-codes.json.lock", ".enrol-codes"} {
		if given[n] != issuerUID {
			t.Errorf("%s given to %d", n, given[n])
		}
	}
	after, _ := os.ReadFile(users)
	codesAfter, _ := os.ReadFile(codes)
	if !bytes.Equal(before, after) || !bytes.Equal(codesBefore, codesAfter) {
		t.Error("the content changed")
	}
	// --state-dir alone is about the codes alone, not the default users file.
	if c, out, errs := runKey(t, "fix-owner", "--state-dir", state); c != 0 || strings.Contains(out, "users.json") {
		t.Errorf("--state-dir alone: exit %d %q %s", c, out, errs)
	}
	// A file that is not a users file is not handed over.
	mustWrite(t, users, []byte("root's own"))
	given = playRoot(t, map[string]int{filepath.Dir(users): issuerUID})
	if c, _, _ := runKey(t, "fix-owner", "--users-file", users); c != 1 || given[".users"] != 0 {
		t.Errorf("a file that is no users file: exit %d, given %v", c, given)
	}
	playRoot(t, nil)
	if c, _, _ := runKey(t, "fix-owner", "--users-file", users); c != 1 {
		t.Errorf("root's directory: exit %d, want 1", c)
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p string, b []byte) {
	t.Helper()
	mustDo(t, os.WriteFile(p, b, 0o600))
}

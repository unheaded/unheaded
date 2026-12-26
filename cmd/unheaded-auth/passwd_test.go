// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	wt "unheaded/pkg/webauthn/webauthntest"
)

// `user passwd` changes a password and nothing else in the row: the second
// factors stay, and what was begun under the old password ends.

const newPassword = "a brand new passphrase"

// passwd resets name's password in path to newPassword and returns what was
// said.
func passwd(t *testing.T, path, name string) string {
	t.Helper()
	cheapDefaults(t)
	code, out, errs := runCmd(t, newPassword+"\n", "user", "passwd", name, "--password-stdin", "--users-file", path)
	if code != 0 {
		t.Fatalf("user passwd %s: exit %d %s", name, code, errs)
	}
	return out
}

func recordOf(t *testing.T, path, name string) userRecord {
	t.Helper()
	uf, err := readUsersFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r := findUser(&uf, name)
	if r == nil {
		t.Fatalf("no user %s", name)
	}
	return *r
}

func TestPasswdKeepsTheRow(t *testing.T) {
	users, _, _, _ := keyRig(t)
	uf, err := readUsersFile(users)
	if err != nil {
		t.Fatal(err)
	}
	findUser(&uf, "stevie").MFAResetAt = "2026-12-01T00:00:00Z"
	if err := writeUsersFile(users, uf); err != nil {
		t.Fatal(err)
	}
	before, other := recordOf(t, users, "stevie"), recordOf(t, users, "other")

	out := passwd(t, users, "stevie")

	after := recordOf(t, users, "stevie")
	if after.Hash == before.Hash {
		t.Fatal("the hash did not change")
	}
	if u := loadOne(t, users, "stevie"); !u.hash.verify(newPassword) || u.hash.verify("pw") {
		t.Fatal("the new password, and it alone, must verify")
	}
	after.Hash = before.Hash
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("more than the hash changed:\n%+v\n%+v", before, after)
	}
	if !reflect.DeepEqual(recordOf(t, users, "other"), other) {
		t.Fatal("another user's row changed")
	}
	if st, err := os.Stat(users); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
	// Whoever resets after a theft is told what still works and how to end it.
	for _, want := range []string{
		"2 security keys remain", "yubikey-5, solo",
		"unheaded-auth user key del stevie <key-name>", "unheaded-auth user mfa reset stevie",
		"15 minutes", "unheaded session revoke-all --subject stevie",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, newPassword) {
		t.Error("the output holds the password")
	}
	if out := passwd(t, users, "other"); !strings.Contains(out, "0 security keys remain") {
		t.Errorf("a user with no key: %q", out)
	}
}

func TestPasswdRefusals(t *testing.T) {
	cheapDefaults(t)
	users, _, _, _ := keyRig(t)
	before, _ := os.ReadFile(users)
	for name, c := range map[string]struct {
		stdin string
		args  []string
	}{
		"unknown user":  {newPassword + "\n", []string{"nobody", "--password-stdin"}},
		"short":         {"fourteen chars\n", []string{"stevie", "--password-stdin"}},
		"empty":         {"\n", []string{"stevie", "--password-stdin"}},
		"too long":      {strings.Repeat("x", maxPasswordLen+1) + "\n", []string{"stevie", "--password-stdin"}},
		"no name":       {newPassword + "\n", []string{"--password-stdin"}},
		"two names":     {newPassword + "\n", []string{"stevie", "other", "--password-stdin"}},
		"roles":         {newPassword + "\n", []string{"stevie", "--roles", "viewer", "--password-stdin"}},
		"federated":     {newPassword + "\n", []string{"corp:123", "--password-stdin"}},
		"password args": {newPassword + "\n", []string{"stevie", newPassword, "--password-stdin"}},
	} {
		if code, _, _ := runCmd(t, c.stdin, append([]string{"user", "passwd", "--users-file", users}, c.args...)...); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
	if after, _ := os.ReadFile(users); !bytes.Equal(before, after) {
		t.Error("a refused passwd changed the file")
	}
	missing := filepath.Join(t.TempDir(), "users.json")
	if code, _, _ := runCmd(t, newPassword+"\n", "user", "passwd", "stevie", "--password-stdin", "--users-file", missing); code != 2 {
		t.Errorf("no users file: exit %d, want 2", code)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("passwd made a users file")
	}
}

// The lock is not held while a person types, and the file is read again
// under it: a key enrolled during the prompt is neither blocked nor lost,
// and is in the count.
func TestPasswdKeepsAKeyEnrolledDuringThePrompt(t *testing.T) {
	cheapDefaults(t)
	r := newMFARig(t, nil)
	k3 := wt.New(wt.ES256, mfaRPID, mfaOrigin)
	touch := r.touchToken(t)
	old := readPassword
	t.Cleanup(func() { readPassword = old })
	asked := 0
	readPassword = func(io.Writer, string) (string, error) {
		if asked++; asked == 1 {
			if c, out := r.enrol(t, touch, map[string]any{"password": mfaPassword}, k3, "k3"); c != 200 {
				t.Errorf("enrol during the prompt: %d %v", c, out)
			}
		}
		return newPassword, nil
	}
	code, out, errs := runKey(t, "passwd", "boss", "--users-file", r.f.usersFile)
	if code != 0 {
		t.Fatal(errs)
	}
	if !strings.Contains(out, "3 security keys remain") || !strings.Contains(out, "k1, k2, k3") {
		t.Errorf("out %q", out)
	}
	if n := len(recordOf(t, r.f.usersFile, "boss").WebAuthn); n != 3 {
		t.Fatalf("%d keys in the file, want 3", n)
	}
}

// passwd's write waits for the file's lock.
func TestPasswdTakesTheLock(t *testing.T) {
	cheapDefaults(t)
	users, _, _, _ := keyRig(t)
	unlock, err := lockUsersFile(users)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		var out, errb bytes.Buffer
		done <- runUser([]string{"passwd", "stevie", "--password-stdin", "--users-file", users}, strings.NewReader(newPassword+"\n"), &out, &errb)
	}()
	// Another writer's change, made while passwd waits, must survive it.
	uf, err := readUsersFile(users)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("passwd wrote while the lock was held")
	case <-time.After(300 * time.Millisecond):
	}
	findUser(&uf, "stevie").WebAuthn = findUser(&uf, "stevie").WebAuthn[:1]
	if err := writeUsersFile(users, uf); err != nil {
		t.Fatal(err)
	}
	unlock()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	u := loadOne(t, users, "stevie")
	if len(u.keys) != 1 || !u.hash.verify(newPassword) {
		t.Fatalf("a removed key came back or the password did not change: %d keys", len(u.keys))
	}
}

func (r *mfaRig) firstWith(t *testing.T, user, password string) (int, map[string]any) {
	t.Helper()
	resp, out := login(t, r.ts, `{"username":"`+user+`","password":"`+password+`"}`)
	return resp.StatusCode, out
}

// After a reset the new password alone gives no token at all, not even the
// enrol-only one, and with an old key it logs in.
func TestPasswdKeyStillAskedAndStillGood(t *testing.T) {
	r := newMFARig(t, nil)
	passwd(t, r.f.usersFile, "boss")
	if code, _ := r.first(t, "boss"); code != 401 {
		t.Fatalf("the old password: %d, want 401", code)
	}
	code, out := r.firstWith(t, "boss", newPassword)
	if code != 200 || out["mfa_required"] != true || out["access_token"] != nil {
		t.Fatalf("the new password alone: %d %v", code, out)
	}
	if code, out := r.second(t, out["ticket"].(string), assertionOf(r.k2, challengeOf(t, out))); code != 200 || out["access_token"] == nil {
		t.Fatalf("the new password and a kept key: %d %v", code, out)
	}
}

// A key step begun with the old password ends at the reset. When a reset
// dropped the keys this was so by itself.
func TestPasswdEndsAnOpenKeyStep(t *testing.T) {
	r := newMFARig(t, nil)
	_, held := r.first(t, "boss")
	passwd(t, r.f.usersFile, "boss")
	if code, out := r.second(t, held["ticket"].(string), assertionOf(r.k1, challengeOf(t, held))); code != 401 || out["access_token"] != nil {
		t.Fatalf("a ticket of the old password and a kept key: %d %v, want 401", code, out)
	}
	// Another user's reset ends nothing of boss's.
	_, held = r.firstWith(t, "boss", newPassword)
	passwd(t, r.f.usersFile, "dev")
	if code, _ := r.second(t, held["ticket"].(string), assertionOf(r.k1, challengeOf(t, held))); code != 200 {
		t.Fatalf("another user's reset ended boss's key step: %d", code)
	}
}

// The same at the provider's own page.
func TestPasswdEndsAnOpenPageKeyStep(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "st", newPKCE(t)))
	ticket, chal := keyStepData(t, r.password(t, c, req, csrf, "boss", mfaPassword).body)
	passwd(t, r.f.usersFile, "boss")
	body, _ := json.Marshal(map[string]any{"req": req, "csrf": csrf, "ticket": ticket, "assertions": []assertionJSON{assertionOf(r.k1, chal)}})
	resp, err := c.Post(r.ts.URL+"/authorize/mfa", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a page ticket of the old password: %d, want 401", resp.StatusCode)
	}
}

// An enrolment begun with the old password adds no key after the reset: the
// number of keys the reset said is the number there is.
func TestPasswdEndsAnOpenEnrolment(t *testing.T) {
	r := newMFARig(t, nil)
	tok := r.touchToken(t)
	code, out := r.post(t, "/mfa/enrol/begin", tok, map[string]any{"password": mfaPassword})
	if code != 200 {
		t.Fatalf("begin: %d %v", code, out)
	}
	passwd(t, r.f.usersFile, "boss")
	chal, _ := base64.RawURLEncoding.DecodeString(out["public_key"].(map[string]any)["challenge"].(string))
	cd, att := wt.New(wt.ES256, mfaRPID, mfaOrigin).Register(chal)
	e := base64.RawURLEncoding.EncodeToString
	if code, out := r.post(t, "/mfa/enrol/finish", tok, map[string]any{"enrol_ticket": out["enrol_ticket"], "name": "late", "client_data_json": e(cd), "attestation_object": e(att)}); code != 401 {
		t.Fatalf("finish after the reset: %d %v, want 401", code, out)
	}
	if n := len(recordOf(t, r.f.usersFile, "boss").WebAuthn); n != 2 {
		t.Fatalf("%d keys, want 2", n)
	}
}

// What the running issuer writes for each act, by event.
func events(t *testing.T, logs fmt.Stringer, event string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(logs.String(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["event"] == event {
			out = append(out, m)
		}
	}
	return out
}

func TestHostActsAreAudited(t *testing.T) {
	r := newMFARig(t, nil)
	confirmReset(t)
	logs := captureLog(t)
	resets := mfaResets.Value()

	passwd(t, r.f.usersFile, "boss")
	r.iss.syncUsers()
	r.iss.syncUsers()
	got := events(t, logs, "auth.password_changed")
	if len(got) != 1 || got[0]["user"] != "boss" || got[0]["keys_left"] != float64(2) {
		t.Fatalf("password_changed: %v", got)
	}
	if n := len(events(t, logs, "auth.key_removed")); n != 0 || mfaResets.Value() != resets {
		t.Fatalf("a password change reads as %d removed keys, resets %v", n, mfaResets.Value()-resets)
	}

	code, out, errs := runKey(t, "key", "del", "boss", "k1", "--users-file", r.f.usersFile)
	if code != 0 || !strings.Contains(out, "removed key k1 of boss") || !strings.Contains(out, "1 security key remains") {
		t.Fatalf("key del: %d %q %s", code, out, errs)
	}
	// The issuer restarts before it sees the file: the act is still audited.
	serve(t, r.f, func(c *issuerConfig) { c.StateDir = r.state })
	got = events(t, logs, "auth.key_removed")
	if len(got) != 1 || got[0]["user"] != "boss" || got[0]["key"] != "k1" || got[0]["keys_left"] != float64(1) {
		t.Fatalf("key_removed: %v", got)
	}
	serve(t, r.f, func(c *issuerConfig) { c.StateDir = r.state })
	if n := len(events(t, logs, "auth.key_removed")); n != 1 {
		t.Fatalf("one removal told %d times", n)
	}

	code, out, errs = runKey(t, "mfa", "reset", "boss", "--users-file", r.f.usersFile)
	if code != 0 || !strings.Contains(out, "removed 1 keys of boss (k2)") {
		t.Fatalf("mfa reset does not name what it removed: %d %q %s", code, out, errs)
	}
	_, iss := serve(t, r.f, func(c *issuerConfig) { c.StateDir = r.state })
	got = events(t, logs, "auth.key_removed")
	if len(got) != 2 || got[1]["key"] != "k2" || len(events(t, logs, "auth.mfa_reset")) != 1 {
		t.Fatalf("after the reset: %v", got)
	}

	// Removing the person takes their keys, and says so.
	if code, _, errs := runKey(t, "del", "dev", "--users-file", r.f.usersFile); code != 0 {
		t.Fatal(errs)
	}
	iss.syncUsers()
	if got := events(t, logs, "auth.user_removed"); len(got) != 1 || got[0]["user"] != "dev" {
		t.Fatalf("user_removed: %v", got)
	}
	if strings.Contains(logs.String(), "argon2id") {
		t.Fatal("a hash is in the log")
	}
}

func TestUserDelNamesTheKeysThatGo(t *testing.T) {
	users, _, _, _ := keyRig(t)
	code, out, errs := runKey(t, "del", "stevie", "--users-file", users)
	if code != 0 || !strings.Contains(out, "2 security keys went with it: yubikey-5, solo") {
		t.Fatalf("%d %q %s", code, out, errs)
	}
	if !strings.Contains(out, "unheaded session revoke-all --subject stevie") {
		t.Errorf("sessions not named: %q", out)
	}
}

// The record of what was seen: the first start takes the file as it stands,
// it is 0600 and holds no hash, a bad one refuses the start, and a state
// directory that cannot be written does not.
func TestUsersSeenRecord(t *testing.T) {
	r := newMFARig(t, nil)
	logs := captureLog(t)
	fresh := t.TempDir()
	serve(t, r.f, func(c *issuerConfig) { c.StateDir = fresh })
	for _, e := range []string{"auth.password_changed", "auth.key_removed", "auth.user_removed"} {
		if n := len(events(t, logs, e)); n != 0 {
			t.Fatalf("a first start told %d %s", n, e)
		}
	}
	path := filepath.Join(fresh, usersSeenFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	hash := recordOf(t, r.f.usersFile, "boss").Hash
	if parts := strings.Split(hash, "$"); bytes.Contains(raw, []byte(parts[4])) || bytes.Contains(raw, []byte(parts[5])) {
		t.Fatal("the record holds a hash or its salt")
	}
	cfg := r.iss.cfg
	cfg.StateDir = fresh
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newIssuer(cfg); err == nil {
		t.Fatal("started on a corrupt record")
	}
	cfg.StateDir = filepath.Join(t.TempDir(), "absent")
	iss, err := newIssuer(cfg)
	if err != nil {
		t.Fatalf("no state directory refused the start: %v", err)
	}
	passwd(t, r.f.usersFile, "boss")
	iss.syncUsers()
	if n := len(events(t, logs, "auth.password_changed")); n != 1 {
		t.Fatalf("with no state directory: %d lines, want 1", n)
	}
}

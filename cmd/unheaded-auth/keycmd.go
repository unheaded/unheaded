// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"unheaded/pkg/webauthn"
)

// The host commands for security keys (ADR-157 section 2): list and remove
// a user's keys, give a one-time code for enrolling the first key, and the
// breakglass that removes them all. They run on the host as the issuer's
// account or root; nothing here is reachable over the network.

// defaultStateDir is AUTH_STATE_DIR's default; a variable so no test writes
// to the host's.
var defaultStateDir = "/var/lib/unheaded/auth"

const (
	mfaStateFile   = "mfa-state.json"
	enrolCodesFile = "enrol-codes.json"
	enrolCodeTTL   = 10 * time.Minute
	// enrolCodeBytes is 200 bits from crypto/rand: 40 base32 characters,
	// shown as 10 groups of 4.
	enrolCodeBytes = 25
)

// enrolCode is what is kept of a code: its SHA-256 and when it lapses.
type enrolCode struct {
	SHA256  string    `json:"sha256"`
	Expires time.Time `json:"expires"`
}

// readConfirmWord reads one line from the controlling terminal, never stdin;
// a variable so tests need no terminal.
var readConfirmWord = func() (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = tty.Close() }()
	_, _ = io.WriteString(tty, "type reset to remove every key of this user: ")
	line, err := bufio.NewReader(tty).ReadString('\n')
	return strings.TrimSpace(line), err
}

func decodeB64(s string) ([]byte, error) { return base64.RawURLEncoding.Strict().DecodeString(s) }

// lockUsersFile takes an exclusive lock on a file beside the users file, so
// two writers (two host commands, or a command and the issuer's enrolment)
// never interleave a read and a write.
func lockUsersFile(path string) (func(), error) {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	f, err := dir.OpenFile(filepath.Base(path)+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	_ = dir.Close()
	if errors.Is(err, os.ErrPermission) {
		return nil, fmt.Errorf("%w (made by another account, root most likely; run: sudo chown --reference=%s %s.lock)", err, filepath.Dir(path), path)
	}
	if err != nil {
		return nil, err
	}
	if err := giveToIssuer(f, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// normaliseCode is how a typed code is compared: upper case, no dashes or
// spaces.
func normaliseCode(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '-' || r == ' ':
			return -1
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		}
		return r
	}, s)
}

func algName(alg int) string {
	switch alg {
	case webauthn.AlgES256:
		return "ES256"
	case webauthn.AlgEdDSA:
		return "EdDSA"
	}
	return fmt.Sprint(alg)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func findUser(uf *usersFile, name string) *userRecord {
	for i := range uf.Users {
		if uf.Users[i].Username == name {
			return &uf.Users[i]
		}
	}
	return nil
}

func keyList(usersPath, stateDir, name string, stdout, stderr io.Writer) int {
	users, err := loadUsers(usersPath)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	u, ok := users[name]
	if !ok {
		fmt.Fprintf(stderr, "unheaded-auth: no user %q\n", name)
		return 2
	}
	st, err := loadMFAState(filepath.Join(stateDir, mfaStateFile))
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	for _, k := range u.keys {
		last := "never"
		if _, used := st.get(k.cred.ID); !used.IsZero() {
			last = used.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(stdout, "%s\t%s\tuv=%s\tadded %s\tlast used %s\n", k.name, algName(k.cred.Alg), yesNo(k.cred.UVRequired), k.added.UTC().Format(time.RFC3339), last)
	}
	if len(u.keys) == 0 {
		fmt.Fprintf(stdout, "%s has no security key\n", name)
	}
	return 0
}

func keyDel(usersPath, name, keyName string, stdout, stderr io.Writer) int {
	uf, err := readUsersFile(usersPath)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	r := findUser(&uf, name)
	if r == nil {
		fmt.Fprintf(stderr, "unheaded-auth: no user %q\n", name)
		return 2
	}
	kept := r.WebAuthn[:0]
	found := false
	for _, k := range r.WebAuthn {
		if k.Name == keyName {
			found = true
			continue
		}
		kept = append(kept, k)
	}
	if !found {
		fmt.Fprintf(stderr, "unheaded-auth: %s has no key %q\n", name, keyName)
		return 2
	}
	r.WebAuthn = kept
	if err := writeUsersFile(usersPath, uf); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: write %s: %v\n", usersPath, err)
		return 1
	}
	fmt.Fprintf(stdout, "removed key %s of %s; a running issuer reads the file again before its next login, and records the removal (event auth.key_removed)\n  %s\n  %s\n", keyName, name, keysRemain(kept), sessionsRemain(name))
	return 0
}

func keyEnrolCode(usersPath, stateDir, name string, stdout, stderr io.Writer) int {
	users, err := loadUsers(usersPath)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	if _, ok := users[name]; !ok {
		fmt.Fprintf(stderr, "unheaded-auth: no user %q\n", name)
		return 2
	}
	return writeEnrolCode(stateDir, name, stdout, stderr)
}

// writeEnrolCode makes a one-time enrolment code for name (a local or a
// federated user) in the state directory and shows it once.
func writeEnrolCode(stateDir, name string, stdout, stderr io.Writer) int {
	path := filepath.Join(stateDir, enrolCodesFile)
	if err := checkHostWrite(path); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	raw := make([]byte, enrolCodeBytes)
	if _, err := rand.Read(raw); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	sum := sha256.Sum256([]byte(code))
	unlock, err := lockUsersFile(path) // the issuer spends codes under the same lock
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: lock %s: %v\n", path, err)
		return 1
	}
	defer unlock()
	codes := map[string]enrolCode{}
	if b, err := readPrivateFile(path, 1<<20); err == nil {
		if err := json.Unmarshal(b, &codes); err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: %s: %v\n", path, err)
			return 1
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	now := time.Now().UTC()
	for u, c := range codes { // lapsed codes go
		if now.After(c.Expires) {
			delete(codes, u)
		}
	}
	codes[name] = enrolCode{SHA256: hex.EncodeToString(sum[:]), Expires: now.Add(enrolCodeTTL)}
	out, err := json.Marshal(codes)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	if err := writeFileAtomic(path, ".enrol-codes-*.json", out); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: write %s: %v\n", path, err)
		return 1
	}
	var groups []string
	for i := 0; i < len(code); i += 4 {
		groups = append(groups, code[i:i+4])
	}
	fmt.Fprintf(stdout, "one-time code for %s to enrol a security key, good for %v, shown once:\n\n  %s\n\n", name, enrolCodeTTL, strings.Join(groups, "-"))
	return 0
}

func mfaReset(usersPath, name string, yes bool, stdout, stderr io.Writer) int {
	uf, err := readUsersFile(usersPath)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	r := findUser(&uf, name)
	if r == nil {
		fmt.Fprintf(stderr, "unheaded-auth: no user %q\n", name)
		return 2
	}
	if !yes {
		w, err := readConfirmWord()
		if err != nil || w != "reset" {
			fmt.Fprintln(stderr, "unheaded-auth: not confirmed; nothing changed (type reset, or pass --yes)")
			return 1
		}
	}
	gone := r.WebAuthn
	r.WebAuthn = nil
	r.MFAResetAt = time.Now().UTC().Format(time.RFC3339)
	if err := writeUsersFile(usersPath, uf); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: write %s: %v\n", usersPath, err)
		return 1
	}
	named := ""
	if len(gone) > 0 {
		named = " (" + recordNames(gone) + ")"
	}
	fmt.Fprintf(stdout, "removed %d keys of %s%s; a running issuer reads the file again before its next login, and counts the reset (alert AuthMFAReset). %s now logs in with the password and can only enrol a key.\n  %s\n", len(gone), name, named, name, sessionsRemain(name))
	return 0
}

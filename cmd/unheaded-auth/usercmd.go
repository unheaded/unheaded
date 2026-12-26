// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// readPassword reads a password without echo from the terminal; a
// variable so tests never need a tty.
var readPassword = readPasswordTTY

// userUsage lists the user subcommands.
const userUsage = "usage: unheaded-auth user add|passwd|list|del ... | user key list|del|enrol-code ... | user mfa reset <name> [--yes] | user fix-owner [--state-dir dir]"

// runUser implements `unheaded-auth user add|passwd|list|del`, the security
// key commands `user key list|del|enrol-code` and the breakglass `user mfa
// reset` (ADR-157 section 2).
func runUser(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, userUsage)
		return 2
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("unheaded-auth user "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	usersFile := fs.String("users-file", defaultUsersFile, "users file")
	var stateDir *string
	var yes *bool
	if sub == "key" || sub == "mfa" {
		stateDir = fs.String("state-dir", defaultStateDir, "the issuer's state directory (AUTH_STATE_DIR): key counters and enrolment codes")
	}
	if sub == "fix-owner" {
		stateDir = fs.String("state-dir", "", "also the enrolment codes in this state directory (AUTH_STATE_DIR); without --users-file, only those")
	}
	if sub == "mfa" {
		yes = fs.Bool("yes", false, "do not ask for the word reset on the terminal")
	}
	var roles *string
	var pwStdin *bool
	if sub == "add" {
		roles = fs.String("roles", "", "comma-separated roles: admin, operator, viewer, observer, guest (required)")
	}
	if sub == "add" || sub == "passwd" {
		pwStdin = fs.Bool("password-stdin", false, "read the password from the first line of stdin instead of the terminal")
	}
	pos, err := parseInterspersed(fs, rest)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	// Every command that writes the users file holds its lock from the read
	// to the write (passwd takes it itself, after the password is typed).
	writes := (sub == "add" || sub == "del") && len(pos) == 1 ||
		sub == "key" && len(pos) == 3 && pos[0] == "del" ||
		sub == "mfa" && len(pos) == 2 && pos[0] == "reset"
	if writes || sub == "passwd" && len(pos) == 1 {
		if err := checkHostWrite(*usersFile); err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
			return 1
		}
	}
	if writes {
		unlock, err := lockUsersFile(*usersFile)
		if err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: lock %s: %v\n", *usersFile, err)
			return 1
		}
		defer unlock()
	}

	switch sub {
	case "key":
		switch {
		case len(pos) == 2 && pos[0] == "list":
			return keyList(*usersFile, *stateDir, pos[1], stdout, stderr)
		case len(pos) == 3 && pos[0] == "del":
			return keyDel(*usersFile, pos[1], pos[2], stdout, stderr)
		case len(pos) == 2 && pos[0] == "enrol-code":
			return keyEnrolCode(*usersFile, *stateDir, pos[1], stdout, stderr)
		}
		fmt.Fprintln(stderr, "usage: unheaded-auth user key list <name> | key del <name> <key-name> | key enrol-code <name> [--state-dir dir]")
		return 2
	case "mfa":
		if len(pos) != 2 || pos[0] != "reset" {
			fmt.Fprintln(stderr, "usage: unheaded-auth user mfa reset <name> [--yes]")
			return 2
		}
		return mfaReset(*usersFile, pos[1], *yes, stdout, stderr)
	case "add":
		if len(pos) != 1 {
			fmt.Fprintln(stderr, "usage: unheaded-auth user add <name> --roles r1,r2 [--password-stdin]")
			return 2
		}
		return userAdd(*usersFile, pos[0], *roles, *pwStdin, stdin, stdout, stderr)
	case "passwd":
		if len(pos) != 1 {
			fmt.Fprintln(stderr, "usage: unheaded-auth user passwd <name> [--password-stdin]")
			return 2
		}
		return userPasswd(*usersFile, pos[0], *pwStdin, stdin, stdout, stderr)
	case "fix-owner":
		if len(pos) != 0 {
			fmt.Fprintln(stderr, "usage: unheaded-auth user fix-owner [--users-file file] [--state-dir dir]")
			return 2
		}
		named := false
		fs.Visit(func(f *flag.Flag) { named = named || f.Name == "users-file" })
		if *stateDir != "" && !named {
			*usersFile = ""
		}
		return fixOwner(*usersFile, *stateDir, stdout, stderr)
	case "list":
		if len(pos) != 0 {
			fmt.Fprintln(stderr, "usage: unheaded-auth user list")
			return 2
		}
		return userList(*usersFile, stdout, stderr)
	case "del":
		if len(pos) != 1 {
			fmt.Fprintln(stderr, "usage: unheaded-auth user del <name>")
			return 2
		}
		return userDel(*usersFile, pos[0], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unheaded-auth user: unknown subcommand %q (add, passwd, list, del, key, mfa, fix-owner)\n", sub)
		return 2
	}
}

// parseInterspersed lets flags follow positional arguments
// (`user add bob --roles viewer`), which the flag package alone stops at.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// minPasswordLen is the shortest password user add and user passwd take: this
// login has one factor, so length is what the password has to offer, and NIST
// SP 800-63B-4 asks 15 of a single factor. An account set under a lower floor
// keeps working: login tells it so (issuer.go), and `user passwd` replaces it.
const minPasswordLen = 15

func userAdd(path, name, roleList string, pwStdin bool, stdin io.Reader, stdout, stderr io.Writer) int {
	if !validUsername(name) {
		fmt.Fprintf(stderr, "unheaded-auth: bad username %q (lower-case letters, digits, . _ - @; at most %d)\n", name, maxUsernameLen)
		return 2
	}
	roles, err := validateRoles(splitList(roleList))
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: --roles: %v\n", err)
		return 2
	}
	uf, err := readUsersFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	for _, u := range uf.Users {
		if u.Username == name {
			fmt.Fprintf(stderr, "unheaded-auth: user %q exists (user passwd changes the password; user del first to replace the user, keys included)\n", name)
			return 2
		}
	}
	h, code := newPasswordHash(name, pwStdin, stdin, stderr)
	if code != 0 {
		return code
	}
	uf.Users = append(uf.Users, userRecord{Username: name, Hash: h, Roles: roles})
	if err := writeUsersFile(path, uf); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: write %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintf(stdout, "added %s (%s) to %s; a running issuer reads the file again before its next login\n", name, strings.Join(roles, ","), path)
	return 0
}

// newPasswordHash reads a new password for name (twice from the terminal, or
// one line of stdin), holds it to the floor and the ceiling, and hashes it.
// A code other than 0 is the exit status; the reason is on stderr.
func newPasswordHash(name string, pwStdin bool, stdin io.Reader, stderr io.Writer) (string, int) {
	var pw string
	var err error
	if pwStdin {
		line, err := bufio.NewReader(io.LimitReader(stdin, maxPasswordLen+2)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintf(stderr, "unheaded-auth: read password: %v\n", err)
			return "", 1
		}
		pw = strings.TrimRight(line, "\r\n")
	} else {
		if pw, err = readPassword(stderr, "Password for "+name+": "); err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: %v (use --password-stdin in scripts)\n", err)
			return "", 1
		}
		again, err := readPassword(stderr, "Again: ")
		if err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
			return "", 1
		}
		if again != pw {
			fmt.Fprintln(stderr, "unheaded-auth: passwords differ")
			return "", 2
		}
	}
	if pw == "" {
		fmt.Fprintln(stderr, "unheaded-auth: empty password refused")
		return "", 2
	}
	if utf8.RuneCountInString(pw) < minPasswordLen {
		fmt.Fprintf(stderr, "unheaded-auth: password shorter than %d characters\n", minPasswordLen)
		return "", 2
	}
	if len(pw) > maxPasswordLen {
		fmt.Fprintf(stderr, "unheaded-auth: password longer than %d bytes\n", maxPasswordLen)
		return "", 2
	}
	h, err := hashPassword(pw, defaultParams)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return "", 1
	}
	return h, 0
}

// userPasswd replaces name's password hash and nothing else: roles, security
// keys and mfa_reset_at stay. Before it, a password was changed with user del
// and user add, which dropped the keys because the row was made anew. The
// password is read before the file is locked, so a prompt left open holds up
// no enrolment, and the file is read again under the lock. What was begun at
// the issuer under the old password ends with it (rowMark).
func userPasswd(path, name string, pwStdin bool, stdin io.Reader, stdout, stderr io.Writer) int {
	uf, err := readUsersFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	if findUser(&uf, name) == nil {
		fmt.Fprintf(stderr, "unheaded-auth: no user %q in %s\n", name, path)
		return 2
	}
	h, code := newPasswordHash(name, pwStdin, stdin, stderr)
	if code != 0 {
		return code
	}
	unlock, err := lockUsersFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: lock %s: %v\n", path, err)
		return 1
	}
	defer unlock()
	if uf, err = readUsersFile(path); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	r := findUser(&uf, name)
	if r == nil {
		fmt.Fprintf(stderr, "unheaded-auth: no user %q in %s\n", name, path)
		return 2
	}
	r.Hash = h
	if err := writeUsersFile(path, uf); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: write %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintf(stdout, "changed the password of %s in %s; a running issuer reads the file again before its next login\n", name, path)
	fmt.Fprintf(stdout, "  %s\n", keysRemain(r.WebAuthn))
	if len(r.WebAuthn) > 0 {
		fmt.Fprintf(stdout, "  after a theft, remove one: unheaded-auth user key del %s <key-name>; or all: unheaded-auth user mfa reset %s\n", name, name)
	}
	fmt.Fprintf(stdout, "  %s\n", sessionsRemain(name))
	return 0
}

// keysRemain says how many keys a user still has, and their names.
func keysRemain(keys []keyRecord) string {
	switch len(keys) {
	case 0:
		return "0 security keys remain"
	case 1:
		return "1 security key remains and still works: " + recordNames(keys)
	}
	return fmt.Sprintf("%d security keys remain and still work: %s", len(keys), recordNames(keys))
}

func recordNames(keys []keyRecord) string {
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		names = append(names, k.Name)
	}
	return strings.Join(names, ", ")
}

// sessionsRemain says what a change to the users file does not end.
func sessionsRemain(name string) string {
	return "not ended by this: tokens already issued (they expire within 15 minutes) and server-side browser sessions; end those with: unheaded session revoke-all --subject " + name
}

func userList(path string, stdout, stderr io.Writer) int {
	uf, err := readUsersFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	for _, u := range uf.Users {
		fmt.Fprintf(stdout, "%s\t%s\n", u.Username, strings.Join(u.Roles, ","))
	}
	return 0
}

func userDel(path, name string, stdout, stderr io.Writer) int {
	uf, err := readUsersFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	kept := uf.Users[:0]
	found := false
	var keys []keyRecord
	for _, u := range uf.Users {
		if u.Username == name {
			found, keys = true, u.WebAuthn
			continue
		}
		kept = append(kept, u)
	}
	if !found {
		fmt.Fprintf(stderr, "unheaded-auth: no user %q\n", name)
		return 2
	}
	uf.Users = kept
	if err := writeUsersFile(path, uf); err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: write %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintf(stdout, "removed %s from %s; a running issuer reads the file again before its next login\n", name, path)
	switch len(keys) {
	case 0:
	case 1:
		fmt.Fprintf(stdout, "  1 security key went with it: %s\n", recordNames(keys))
	default:
		fmt.Fprintf(stdout, "  %d security keys went with it: %s\n", len(keys), recordNames(keys))
	}
	fmt.Fprintf(stdout, "  %s\n", sessionsRemain(name))
	return 0
}

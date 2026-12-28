// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The mode and the owner a manifest names for a file. Either may be left out:
// then only the content is watched.

import (
	"errors"
	"fmt"
	"io/fs"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// ErrPackages refuses a manifest that lists packages: it would pass for a
// check that is not made.
var ErrPackages = errors.New("the manifest names packages (spec.packages), which are not checked yet: take them out")

var (
	modePattern  = regexp.MustCompile(`^0?[0-7]{3,4}$`)
	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*\$?(:[A-Za-z0-9_][A-Za-z0-9_.-]*\$?)?$`)
)

// checkAttrs refuses a mode or an owner that could never be compared. Whether
// the user exists is a question for the scan: accounts come and go.
func checkAttrs(path, mode, owner string) error {
	if mode != "" && !modePattern.MatchString(mode) {
		return fmt.Errorf("%s: mode %q is not octal permissions such as 0644", path, mode)
	}
	if owner != "" && !ownerPattern.MatchString(owner) {
		return fmt.Errorf("%s: owner %q is not USER or USER:GROUP", path, owner)
	}
	return nil
}

// attrDrift says how a file's mode and owner differ from what the manifest
// names, "" when they do not. An owner the host does not know is a difference:
// the file cannot be theirs.
func attrDrift(fi fs.FileInfo, mode, owner string) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		if mode == "" && owner == "" {
			return ""
		}
		return "mode and owner cannot be read"
	}
	var out []string
	if mode != "" {
		want, err := strconv.ParseUint(mode, 8, 32)
		if got := uint64(st.Mode) & 0o7777; err != nil || got != want {
			out = append(out, fmt.Sprintf("mode %04o, want %04o", got, want))
		}
	}
	if owner != "" {
		name, group, hasGroup := strings.Cut(owner, ":")
		uid, uerr := idOf(name, func(n string) (string, error) {
			u, err := user.Lookup(n)
			if err != nil {
				return "", err
			}
			return u.Uid, nil
		})
		if uerr != nil || uid != uint64(st.Uid) {
			out = append(out, fmt.Sprintf("owner uid %d, want %s", st.Uid, name))
		}
		if hasGroup {
			gid, gerr := idOf(group, func(n string) (string, error) {
				g, err := user.LookupGroup(n)
				if err != nil {
					return "", err
				}
				return g.Gid, nil
			})
			if gerr != nil || gid != uint64(st.Gid) {
				out = append(out, fmt.Sprintf("group gid %d, want %s", st.Gid, group))
			}
		}
	}
	return strings.Join(out, "; ")
}

// idOf reads a numeric id, or looks the name up.
func idOf(name string, lookup func(string) (string, error)) (uint64, error) {
	if id, err := strconv.ParseUint(name, 10, 32); err == nil {
		return id, nil
	}
	s, err := lookup(name)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(s, 10, 32)
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWikiLockoutLimits: the lockout.conf that wiki/Service-Auth.md shows is
// one the issuer takes, and says its defaults; so do the page's sentence on
// them and the sums' row. The page said 10 and 25 for weeks after the code
// went to 12 and 30, and its example had remarks after the values, which the
// issuer refuses.
//
// Not parallel: it sets lockoutFileOwner.
func TestWikiLockoutLimits(t *testing.T) {
	raw, err := os.ReadFile("../../wiki/Service-Auth.md")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	_, block, ok := strings.Cut(page, "\n```\n# key = value;")
	if !ok {
		t.Fatal("wiki/Service-Auth.md shows no lockout.conf")
	}
	conf, _, ok := strings.Cut("#"+block, "```")
	if !ok || !strings.Contains(conf, "\npair_failures") || !strings.Contains(conf, "\nsource_failures") || !strings.Contains(conf, "\nwindow") {
		t.Fatalf("the lockout.conf in wiki/Service-Auth.md does not show the three keys:\n%s", conf)
	}
	path := filepath.Join(t.TempDir(), "lockout.conf")
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	old := lockoutFileOwner
	lockoutFileOwner = uint32(os.Getuid()) // #nosec G115 -- a uid
	defer func() { lockoutFileOwner = old }()
	got, err := loadLockoutLimits(path)
	if err != nil {
		t.Fatalf("the issuer refuses the page's lockout.conf: %v", err)
	}
	if want := defaultLockoutLimits(); got != want {
		t.Errorf("wiki/Service-Auth.md shows the limits %+v, the defaults are %+v", got, want)
	}
	for _, want := range []string{
		fmt.Sprintf("after %d failed logins for one username, or %d across usernames, within %d minutes", defaultFailuresPerPair, defaultFailuresPerSource, int(defaultLockoutWindow.Minutes())),
		fmt.Sprintf("(issuer: %d)", defaultFailuresPerPair),
		fmt.Sprintf("(issuer: %d)", defaultFailuresPerSource),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("wiki/Service-Auth.md does not say %q", want)
		}
	}
}

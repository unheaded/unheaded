// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"os/exec"
	"testing"
)

// TestLoginJSAnswers runs testdata/loginjs_answers.cjs under node: a key step
// the issuer failed at is not shown as a key it refused. Without node it is
// skipped, but not in CI.
func TestLoginJSAnswers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil && os.Getenv("CI") != "" {
		t.Fatal("node is not installed, and CI is set: the page's check has to run here")
	}
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "testdata/loginjs_answers.cjs", "static/login.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

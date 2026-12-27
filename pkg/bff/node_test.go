// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The page checks need node. A machine without it skips them; CI fails, for a
// skip there would read as a pass.
func TestPageChecks_FailInCIWithoutNode(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ ci, want string }{{"CI=true", "--- FAIL: TestAuthJSBase"}, {"CI=", "--- SKIP: TestAuthJSBase"}} {
		cmd := exec.Command(self, "-test.run=^TestAuthJSBase$", "-test.v")
		cmd.Env = append(os.Environ(), "PATH="+t.TempDir(), tc.ci)
		out, err := cmd.CombinedOutput()
		if (err != nil) != (tc.ci == "CI=true") || !strings.Contains(string(out), tc.want) {
			t.Errorf("%s, no node: %v, want %q in\n%s", tc.ci, err, tc.want, out)
		}
	}
}

// Every Go test that looks for node keeps to that rule.
func TestPageChecks_EveryOneAsksWhetherThisIsCI(t *testing.T) {
	found := 0
	for _, dir := range []string{"cmd", "pkg", "services", "tests"} {
		err := filepath.WalkDir(filepath.Join("..", "..", dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, "_test.go") {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			look := strings.Count(string(src), `exec.LookPath("no`+`de")`)
			found += look
			if look != strings.Count(string(src), `err != nil && os.Getenv("C`+`I") != "" {`) {
				t.Errorf("%s looks for node and does not fail in CI without it", p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found < 6 {
		t.Errorf("%d tests that look for node found, want at least 6: is this scan looking in the right place?", found)
	}
}

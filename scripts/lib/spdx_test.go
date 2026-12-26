// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package scriptlib

import (
	"os"
	"os/exec"
	"testing"
)

// TestSpdxFilesGitFails: a git that fails is not an empty tree. The gate said
// "OK 0 file(s)" of a repository it could not read.
func TestSpdxFilesGitFails(t *testing.T) {
	for _, tc := range []struct {
		name, git, want string
		ok              bool
	}{
		{"fails", "exit 128", "", false},
		{"lists", "echo a.go; echo vendor/b.go", "a.go\n", true},
		{"only excluded", "echo vendor/b.go", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(dir+"/git", []byte("#!/bin/sh\n"+tc.git+"\n"), 0o700); err != nil { // #nosec G306 -- a stub to run
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-c", `set -euo pipefail; . ./spdx.sh; files=$(spdx_files go) || exit 2; printf '%s' "${files:+$files
}"`)
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
			out, err := cmd.Output()
			if (err == nil) != tc.ok || string(out) != tc.want {
				t.Fatalf("got %q, %v; want %q, ok=%v", out, err, tc.want, tc.ok)
			}
		})
	}
}

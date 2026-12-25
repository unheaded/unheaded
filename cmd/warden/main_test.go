// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const repo = "../.."

func call(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

func TestCommandLine(t *testing.T) {
	for _, c := range []struct {
		args        []string
		code        int
		out, errout string
	}{
		{[]string{"--version"}, 0, "warden (unheaded)", ""},
		{[]string{"--help"}, 0, "check", ""},
		{[]string{"--man"}, 0, ".TH", ""},
		{nil, 2, "", "Try 'warden --help'"},
		{[]string{"chek"}, 2, "", "chek"},
		{[]string{"check", "--help"}, 0, "--host", ""},
		{[]string{"check", "--hosts", "x"}, 2, "", "hosts"},
		{[]string{"check", "extra"}, 2, "", "extra"},
	} {
		code, out, errout := call(c.args...)
		if code != c.code || !strings.Contains(out, c.out) || !strings.Contains(errout, c.errout) {
			t.Errorf("warden %v: exit %d, want %d\nstdout: %s\nstderr: %s", c.args, code, c.code, out, errout)
		}
	}
}

func TestCheckCountsTheRepositorysRegistry(t *testing.T) {
	code, out, errout := call("check", "--root", repo)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errout)
	}
	for _, w := range []string{`(?m)^west\s+timer\s`, `(?m)^east\s+unit\s`, `(?m)^all\s+all\s`} {
		if !regexp.MustCompile(w).MatchString(out) {
			t.Errorf("no line %s in:\n%s", w, out)
		}
	}
	_, east, _ := call("check", "--root", repo, "--host", "east")
	if strings.Contains(east, "west") || !strings.Contains(east, "east") {
		t.Errorf("--host east printed:\n%s", east)
	}
	if code, _, errout := call("check", "--root", repo, "--host", "north"); code != 2 || !strings.Contains(errout, "north") {
		t.Errorf("an unknown host: exit %d, %s", code, errout)
	}
}

func TestCheckRefusesABadRegistry(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "e.yaml")
	if err := os.WriteFile(bad, []byte("schema: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errout := call("check", "--root", repo, "--registry", bad); code != 1 || out != "" || !strings.Contains(errout, "schema") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errout)
	}
	if code, _, _ := call("check", "--root", repo, "--registry", bad+".gone"); code != 1 {
		t.Errorf("a missing registry: exit %d", code)
	}
}

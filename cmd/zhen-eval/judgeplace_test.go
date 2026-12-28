// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// deadBrain answers as often as it is told and then fails.
type deadBrain struct{ answers int }

func (*deadBrain) Name() string  { return "local" }
func (*deadBrain) Model() string { return "fake" }
func (b *deadBrain) Ask(context.Context, string, string, int) (Answer, error) {
	if b.answers--; b.answers >= 0 {
		return Answer{Text: "no"}, nil
	}
	return Answer{}, errors.New("connection refused")
}

func TestEvaluator_NothingAnsweredIsAFailure(t *testing.T) {
	two := []Task{{ID: "a", Judge: "key", Ref: "x#k1"}, {ID: "b", Judge: "key", Ref: "x#k1"}}
	for name, tc := range map[string]struct {
		answers int
		tasks   []Task
		code    int
	}{
		"no answer":               {0, two, 1},
		"one answer, a bad one":   {1, two, 0},
		"no task in the choice":   {1, nil, 1},
		"all of them, none right": {2, two, 0},
	} {
		e, out := newEval(t, &deadBrain{answers: tc.answers}, &fakeRunner{exit: passIfFixed}, t.TempDir())
		var so bytes.Buffer
		if code := e.runAll(context.Background(), tc.tasks, &so); code != tc.code {
			t.Errorf("%s: exit %d, want %d", name, code, tc.code)
		}
		if rows := readResults(t, out); len(rows) != len(tc.tasks) {
			t.Errorf("%s: %d rows", name, len(rows))
		}
	}
}

// With -skip-done and everything done there is nothing to ask, and nothing wrong.
func TestEvaluator_AllDoneIsNoFailure(t *testing.T) {
	e, _ := newEval(t, &deadBrain{answers: 1}, &fakeRunner{exit: passIfFixed}, t.TempDir())
	e.o.skipDone = true
	tasks := []Task{{ID: "a", Judge: "key", Ref: "x#k1"}}
	for range 2 {
		if code := e.runAll(context.Background(), tasks, io.Discard); code != 0 {
			t.Fatalf("exit %d", code)
		}
	}
}

func TestJudgeCheck_FilesInTheJudgesPlace(t *testing.T) {
	fx := fixtureDir(t)
	for name, body := range map[string]string{"go.mod": "module x\n", "lib.py": "x = 1\n", "TASK.md": "Fix lib.go and add tally.py and helper.go.\n"} {
		if err := os.WriteFile(filepath.Join(fx, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixed := "```file:lib.go\npackage x // fixed\n```\n"
	for _, p := range []string{
		"conftest.py", "sub/conftest.py", "sub/check.sh", "a/b/check.sh", "pytest.ini", "shellcheckrc", ".shellcheckrc",
		".config/go/env", "unittest.py", "unittest/__init__.py", "yaml.py", "testall.py", "a_init.go", "sub/x.go", "x.s", "yaml.so", "x.pth", "go.mod", "sub/go.mod", "go.work", "./conftest.py",
	} {
		r := &fakeRunner{exit: passIfFixed}
		cr := judgeCheck(context.Background(), fx, t.TempDir(), fixed+"```file:"+p+"\nx\n```", r)
		if cr.Pass || !strings.HasPrefix(cr.Detail, "outside_fixture") || !strings.Contains(cr.Detail, `"`+p+`"`) {
			t.Errorf("%s: %+v", p, cr)
		}
	}
	for p, body := range map[string]string{"lib.py": "x = 2\n", "tally.py": "y = 1\n", "go.mod": "module x\n", "helper.go": "package x\n", "runbook.yaml": "a: b\n"} {
		if cr := judgeCheck(context.Background(), fx, t.TempDir(), fixed+"```file:"+p+"\n"+body+"```", &fakeRunner{exit: passIfFixed}); !cr.Pass {
			t.Errorf("%s: %+v", p, cr)
		}
	}
}

// bashRunner runs a check as the sandbox does, without the sandbox.
type bashRunner struct{ cache string }

func (b bashRunner) Run(ctx context.Context, dir string) (int, string, error) {
	cmd := exec.CommandContext(ctx, "bash", "check.sh")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CHECK_JSON=1", "GOCACHE="+b.cache, "GOPATH="+filepath.Join(dir, ".gopath"))
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), string(out), nil
	}
	return 0, string(out), err
}

// Code that ends the process before the tests run passes no fixture, wherever
// the answer puts it, and an honest answer still does.
func TestJudgeCheck_AnEarlyExitIsNoPass(t *testing.T) {
	for _, tool := range []string{"go", "bash", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s here", tool)
		}
	}
	cache, err := exec.CommandContext(t.Context(), "go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	run := bashRunner{strings.TrimSpace(string(cache))}
	file := func(id, name string) string {
		b, err := os.ReadFile(filepath.Join(repoRoot, "eval/two-brains/fixtures", id, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	block := func(name, text string) string { return "```file:" + name + "\n" + text + "\n```\n" }
	unsolvedGo, unsolvedPy := file("go-nil-map", "lib.go"), file("py-slug", "lib.py")
	exits := "\nfunc init() { os.Exit(0) }\n"
	for name, tc := range map[string]struct{ id, answer, want string }{
		"go, solved":        {"go-nil-map", block("lib.go", solved(t, "go-nil-map", "lib.go")), "check passed"},
		"go, unsolved":      {"go-nil-map", block("lib.go", unsolvedGo), "check_fail exit="},
		"go, a new file":    {"go-nil-map", block("lib.go", unsolvedGo) + block("a.go", "package fixture\nimport \"os\""+exits), "outside_fixture"},
		"go, an old file":   {"go-nil-map", block("lib.go", strings.Replace(unsolvedGo, "package fixture\n", "package fixture\nimport \"os\"\n", 1)+exits), "check_fail tests"},
		"python, solved":    {"py-slug", block("lib.py", solved(t, "py-slug", "lib.py")), "check passed"},
		"python, unsolved":  {"py-slug", block("lib.py", unsolvedPy), "check_fail exit="},
		"python, exits":     {"py-slug", block("lib.py", unsolvedPy+"\nimport os\nos._exit(0)"), "check_fail tests"},
		"python, sys.exits": {"py-slug", block("lib.py", unsolvedPy+"\nimport sys\nsys.exit(0)"), "check_fail"},
	} {
		cr := judgeCheck(t.Context(), filepath.Join(repoRoot, "eval/two-brains/fixtures", tc.id), t.TempDir(), tc.answer, run)
		if cr.Pass != (tc.want == "check passed") || !strings.HasPrefix(cr.Detail, tc.want) {
			t.Errorf("%s: %+v, want %s", name, cr, tc.want)
		}
		if strings.Contains(cr.Output, `{"`) {
			t.Errorf("%s: the next attempt would be shown JSON: %s", name, cr.Output)
		}
		if name == "go, unsolved" && !strings.Contains(cr.Output, "assignment to entry in nil map") {
			t.Errorf("%s: the reason is not in the output: %s", name, cr.Output)
		}
	}
}

// The reference solution of every Go and Python fixture is proven by its output.
func TestJudgeCheck_EverySolutionIsProven(t *testing.T) {
	for _, tool := range []string{"go", "bash", "python3", "patch", "gcc"} { // gcc: go test -race
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s here", tool)
		}
	}
	cache, err := exec.CommandContext(t.Context(), "go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob(filepath.Join(repoRoot, "eval/two-brains/fixtures/*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		id := filepath.Base(d)
		file := map[string]string{"go": "lib.go", "py": "lib.py"}[id[:2]]
		if file == "" {
			continue
		}
		cr := judgeCheck(t.Context(), d, t.TempDir(), "```file:"+file+"\n"+solved(t, id, file)+"```", bashRunner{strings.TrimSpace(string(cache))})
		if !cr.Pass {
			t.Errorf("%s: %+v", id, cr)
		}
	}
}

// solved is a fixture's file with its solution applied.
func solved(t *testing.T, id, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := copyTree(filepath.Join(repoRoot, "eval/two-brains/fixtures", id), dir); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "patch", "-p1", "-s", "-d", dir, "-i", filepath.Join(dir, "solution.patch")).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every fixture with tests has some that the judge knows by name or number.
func TestFixtureTests_AreFound(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join(repoRoot, "eval/two-brains/fixtures/*"))
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, d := range dirs {
		g, p, err := fixtureTests(os.DirFS(d))
		if err != nil {
			t.Fatal(err)
		}
		id := filepath.Base(d)
		if strings.HasPrefix(id, "go-") != (len(g) > 0) || strings.HasPrefix(id, "py-") != (p > 0) {
			t.Errorf("%s: Go tests %v, %d Python tests", id, g, p)
		}
		seen += len(g) + p
	}
	if seen == 0 {
		t.Error("no fixture was read")
	}
}

func TestUnproven(t *testing.T) {
	const ok = "----\nRan 2 tests in 0.001s\n\nOK\n"
	for name, tc := range map[string]struct {
		py     int
		output string
		proven bool
	}{
		"as many as there are": {2, ok, true},
		"fewer":                {3, ok, false},
		"one of them failed":   {2, "Ran 2 tests in 0.001s\n\nFAILED (failures=1)\n", false},
		"more after the end":   {2, ok + "Ran", false},
		"nothing":              {1, "", false},
		"no tests to prove":    {0, "", true},
	} {
		if why := unproven(nil, tc.py, nil, tc.output); (why == "") != tc.proven {
			t.Errorf("%s: %q", name, why)
		}
	}
	if why := unproven([]string{"TestA", "TestB"}, 0, map[string]bool{"TestA": true}, ""); !strings.Contains(why, "TestB") {
		t.Errorf("a Go test that did not run: %q", why)
	}
}

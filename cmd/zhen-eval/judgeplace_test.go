// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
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
	for name, body := range map[string]string{"go.mod": "module x\n", "lib.py": "x = 1\n", "TASK.md": "Fix lib.go and add tally.py.\n"} {
		if err := os.WriteFile(filepath.Join(fx, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixed := "```file:lib.go\npackage x // fixed\n```\n"
	for _, p := range []string{
		"conftest.py", "sub/conftest.py", "sub/check.sh", "a/b/check.sh", "pytest.ini", "shellcheckrc", ".shellcheckrc",
		".config/go/env", "unittest.py", "unittest/__init__.py", "yaml.py", "testall.py", "yaml.so", "x.pth", "go.mod", "sub/go.mod", "go.work", "./conftest.py",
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

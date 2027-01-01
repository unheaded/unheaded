// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/chronicle/internal/record"
	"unheaded/cmd/chronicle/internal/source"
)

var now = time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)

const small = `{"ages":[{"from":"2026-01-01","to":"","short":"1","name":"Age 1"}],
"tracks":[{"name":"T","items":[{"date":"2026-01-01","label":"kept","state":"done","detail":"d","src":"file:a.md#hello"},
{"date":"2026-01-01","label":"lost","state":"done","src":"file:a.md#gone"}]}],
"series":[],"places":[],"ahead":[],"queue":[{"name":"Q","does":"x","closed":true}],"upc":[],"let_go":[]}`

const evidence = `{"records":[
{"source":{"kind":"gate-script","ref":"a.sh"},"verdict":"pass","observed_at":"2026-12-24T02:00:00Z","detail":"exit 0"},
{"source":{"kind":"gate-script","ref":"a.sh"},"verdict":"fail","observed_at":"2026-12-23T02:00:00Z","detail":"exit 1"},
{"source":{"kind":"host-probe","ref":"h:b"},"verdict":"fail","observed_at":"2026-12-22T02:00:00Z","detail":"no"}]}`

func fixture(t *testing.T) (repo, contentFile string) {
	t.Helper()
	repo = t.TempDir()
	put := func(p, s string) {
		p = filepath.Join(repo, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("a.md", "hello")
	put("docs/adr/ADR-INDEX.md", "**Total:** 9 entries\n| [001](ADR-001-x.md) | X | Accepted | 2026-01-01 |\n")
	put("docs/adr/ADR-001-x.md", "# ADR-001: The first\n")
	put("compliance/findings/register.yaml", "findings:\n  - id: FND-1\n    title: A title\n    severity: high\n  - source: gate-script:a.sh\n    title: Fixed\n    severity: low\n  - id: FND-2\n    title: Gone\n    severity: low\n    resolved: 2026-01-01\n")
	put("docs/battle-plans/S-X-battle-plan.md", "## PHASE 0: START (Steps 1 to 2)\n- [x] a\n- [ ] b\n## PHASE 1: END\n- [ ] c\n")
	put("references/timeline.json", `{"milestones":[{"id":"phase-3-a","name":"Ship","status":"pending"}],"metadata":{}}`)
	for _, p := range []string{"references/timeline.md", "wiki/Roadmap.md", "docs/BENCHMARKS.md", "docs/battle-plans/S-ROLL-CALL-battle-plan.md", "docs/battle-plans/S-WEST-GROUND-battle-plan.md", "docs/battle-plans/SPRINT-SERIES-2026-11-15-ADR-147.md"} {
		put(p, "x\n")
	}
	for _, a := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "x", "--date=2026-01-01T12:00:00Z"}} {
		c := exec.Command("git", append([]string{"-C", repo}, a...)...)
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", a, b)
		}
	}
	put("a.md", "not committed, must not be read")
	contentFile = filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(contentFile, []byte(small), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo, contentFile
}

func do(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var o, e bytes.Buffer
	return run(args, &o, &e, now), o.String(), e.String()
}

func TestRecord(t *testing.T) {
	repo, c := fixture(t)
	dir := t.TempDir()
	ev := filepath.Join(dir, "evidence.json")
	if err := os.WriteFile(ev, []byte(evidence), 0o600); err != nil {
		t.Fatal(err)
	}
	build := func(more ...string) (string, record.Record) {
		out := filepath.Join(dir, "record.json")
		code, _, errs := do(t, append([]string{"-repo", repo, "-content", c, "-out", out}, more...)...)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errs)
		}
		if !strings.Contains(errs, `a.md no longer says "gone"`) || strings.Contains(errs, "hello") {
			t.Errorf("the commit's own text was not what was checked: %s", errs)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		var r record.Record
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		return string(b), r
	}
	first, r := build("-evidence", ev)
	if again, _ := build("-evidence", ev); again != first {
		t.Error("the same commit and time gave different bytes")
	}
	if len(r.AllPlans) != 1 || r.AllPlans[0].Name != "S-X" || r.AllPlans[0].Done != 1 || r.AllPlans[0].All != 3 || r.AllPlans[0].Changed != "2026-01-01" ||
		len(r.AllPlans[0].Phases) != 2 || r.AllPlans[0].Phases[0] != (source.Phase{N: 0, Name: "START (Steps 1 to 2)", Done: 1, All: 2}) {
		t.Errorf("plans: %+v", r.AllPlans)
	}
	if len(r.Register) != 2 || r.Register[0].Title != "A title" {
		t.Errorf("a resolved finding is listed, or an open one is not: %+v", r.Register)
	}
	if len(r.Milestones) != 1 || r.Milestones[0] != (source.Mile{Phase: "3", Name: "Ship", Status: "pending"}) {
		t.Errorf("milestones: %+v", r.Milestones)
	}
	if e := r.Evidence; e == nil || e.Counts["pass"] != 1 || e.Counts["fail"] != 1 || len(e.Not) != 1 || e.Not[0].Key != "host-probe:h:b" || e.At != "2026-12-24T02:00:00Z" {
		t.Errorf("evidence: the last result of each check, not the last line: %+v", e)
	}
	if !strings.Contains(first, "Passed on 2026-12-24 (evidence)") {
		t.Error("an open finding whose check passes is not in the Mirror")
	}
	if r.Unpushed != -1 {
		t.Errorf("no origin was read, and unpushed is %d", r.Unpushed)
	}
	// Evidence that cannot be read is said, never shown as none failing.
	if _, r = build("-evidence", filepath.Join(dir, "absent")); r.Evidence != nil || !strings.Contains(strings.Join(r.Problems, "\n"), "evidence: ") {
		t.Errorf("unread evidence: %+v %v", r.Evidence, r.Problems)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".record-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	b, _ := exec.Command("git", "-C", repo, "status", "--short").Output()
	if strings.TrimSpace(string(b)) != "M a.md" {
		t.Errorf("the repository changed: %s", b)
	}
}

func TestMergesAndBranches(t *testing.T) {
	repo, _ := fixture(t)
	git := func(a ...string) {
		t.Helper()
		b, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, a...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", a, b)
		}
	}
	git("branch", "-M", "develop")
	git("checkout", "-qb", "feat/in")
	git("commit", "-qm", "in", "--allow-empty")
	git("checkout", "-q", "develop")
	git("merge", "-q", "--no-ff", "-m", "Merge feat/in", "feat/in")
	git("checkout", "-qb", "feat/out")
	git("commit", "-qm", "out", "--allow-empty")
	g := source.Git{Dir: repo}
	if m, err := g.Merges("develop", 5); err != nil || len(m) != 1 || m[0].Subject != "Merge feat/in" {
		t.Error(m, err)
	}
	if u, err := g.Unmerged("develop"); err != nil || len(u) != 1 || u[0].Name != "feat/out" || u[0].Ahead != 1 {
		t.Error(u, err)
	}
}

func TestCheckAndUsage(t *testing.T) {
	repo, c := fixture(t)
	if code, out, _ := do(t, "-check", "-repo", repo, "-content", c); code != 1 || !strings.Contains(out, "9 (index header)") {
		t.Errorf("exit %d: %s", code, out)
	}
	for _, a := range [][]string{{}, {"nope"}, {"-out", "x"}, {"-content", c}, {"-content", c, "-check", "-out", "x"},
		{"-check", "-content", c, "-repo", "/nonexistent"}, {"-check", "-content", c, "-repo", repo, "-ref", "--all"}, {"-check", "-content", "/nonexistent"}} {
		if code, _, _ := do(t, a...); code != 2 {
			t.Errorf("%v: exit %d, want 2", a, code)
		}
	}
}

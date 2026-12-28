// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenroute

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"unheaded/pkg/claudebridge"
	"unheaded/pkg/claudebridge/privacy"
)

func llama(t *testing.T, answer string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		b, _ := json.Marshal(map[string]any{"model": "qwen.gguf", "choices": []any{map[string]any{"finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": answer}}}, "usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 2}})
		_, _ = w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func routing() *claudebridge.RoutingConfig {
	return &claudebridge.RoutingConfig{Version: 1, Families: map[string]claudebridge.FamilyRoute{
		"docs": {Route: claudebridge.RouteClaudeDirect, MaxClaudeUSD: 0.25},
	}, Default: claudebridge.FamilyRoute{Route: claudebridge.RouteClaudeDirect, MaxClaudeUSD: 0.25}}
}

func stubFilter(t *testing.T) *privacy.Filter {
	t.Helper()
	p := filepath.Join(t.TempDir(), "scanner")
	if err := os.WriteFile(p, []byte("#!/bin/sh\ncat >/dev/null\necho '[]'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := privacy.NewRedactor(privacy.RedactorConfig{Scanner: p})
	if err != nil {
		t.Fatal(err)
	}
	return &privacy.Filter{Redactor: r, Mode: privacy.ModeStandard}
}

func TestRun_CardBudgetOnlyLowers(t *testing.T) {
	var got claudebridge.NanoUSD
	leg := func(_ context.Context, in ClaudeInput) (claudebridge.ClaudeResult, error) {
		got = in.Budget
		return claudebridge.ClaudeResult{Text: "ok"}, nil
	}
	f := stubFilter(t)
	for _, c := range []struct {
		card float64
		want claudebridge.NanoUSD
	}{{0, 250_000_000}, {0.1, 100_000_000}, {3, 250_000_000}} {
		out, err := Run(context.Background(), Config{Routing: routing(), Claude: leg, Privacy: f, LocalURL: llama(t, "x")},
			Task{Family: "docs", Prompt: "p", MaxClaudeUSD: c.card})
		if err != nil || out.RouteReason != "claude_direct" {
			t.Fatalf("card %v: %+v %v", c.card, out, err)
		}
		if got != c.want {
			t.Errorf("card %v: budget %d, want %d", c.card, got, c.want)
		}
	}
}

func TestRun_NoPrivacyNoClaude(t *testing.T) {
	called := false
	leg := func(context.Context, ClaudeInput) (claudebridge.ClaudeResult, error) {
		called = true
		return claudebridge.ClaudeResult{}, nil
	}
	_, err := Run(context.Background(), Config{Routing: routing(), Claude: leg, PrivacyErr: errors.New("no scanner"), LocalURL: llama(t, "x")},
		Task{Family: "docs", Prompt: "p"})
	if err == nil || called {
		t.Errorf("err %v, called %v", err, called)
	}
}

func TestRun_LocalOnlyNeverCallsClaude(t *testing.T) {
	called := false
	leg := func(context.Context, ClaudeInput) (claudebridge.ClaudeResult, error) {
		called = true
		return claudebridge.ClaudeResult{}, nil
	}
	out, err := Run(context.Background(), Config{Routing: routing(), Claude: leg, LocalURL: llama(t, "local answer")},
		Task{Family: "docs", Prompt: "p", LocalOnly: true})
	if err != nil || called || out.Route != claudebridge.RouteLocalOnly || out.Text != "local answer" {
		t.Errorf("out %+v err %v called %v", out, err, called)
	}
}

func TestRun_NotAnAgentWorktree(t *testing.T) {
	_, err := Run(context.Background(), Config{Routing: routing(), LocalURL: llama(t, "x")},
		Task{Family: "docs", Prompt: "p", Worktree: t.TempDir(), AgentRoot: t.TempDir(), LocalOnly: true})
	if !errors.Is(err, ErrNotAgentWorktree) {
		t.Errorf("err = %v", err)
	}
}

func TestRun_CheckNeedsWorktree(t *testing.T) {
	if _, err := Run(context.Background(), Config{Routing: routing()}, Task{Family: "docs", Prompt: "p", Check: "go-test"}); err == nil {
		t.Error("a check without a worktree ran")
	}
}

func TestFakeClaude(t *testing.T) {
	r, err := FakeClaude()(context.Background(), ClaudeInput{Reason: "claude_direct"})
	if err != nil || r.Cost != 0 || !strings.Contains(r.Text, "fake") {
		t.Errorf("%+v %v", r, err)
	}
}

func TestApplyDraft_RefusesProtected(t *testing.T) {
	for _, p := range []string{"check.sh", "sub/check.sh", "../x", "/etc/passwd", "TASK.md"} {
		if err := ApplyDraft(context.Background(), nil, "/tmp", "```file:"+p+"\nx\n```", nil); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
	if err := ApplyDraft(context.Background(), nil, "/tmp", "```file:a_test.go\nx\n```", map[string]bool{"a_test.go": true}); err == nil {
		t.Error("a protected test accepted")
	}
}

// A per-task cap below one request's worst case at max_tokens 4096 must
// shrink max_tokens, not stop every Claude leg at escalation_budget
// before anything is sent (Step 219a).
func TestFitMaxTokens(t *testing.T) {
	const outRate = 25_000 // nano-USD per output token, the table's highest
	cases := []struct {
		capNano claudebridge.NanoUSD
		want    int64
	}{
		{250_000_000, 4096}, // $0.25: the configured maximum fits
		{100_000_000, 2800}, // $0.10: 70 % of the cap at the highest rate
		{50_000_000, 1400},  // $0.05: the repo-task family cap
		{30_000_000, 0},     // under the 1024-token floor: no request
	}
	for _, c := range cases {
		if got := fitMaxTokens(c.capNano, outRate, 4096); got != c.want {
			t.Errorf("cap %d: %d, want %d", c.capNano, got, c.want)
		}
	}
	if a, b := fitMaxTokens(250_000_000, 0, 4096), fitMaxTokens(-1, outRate, 4096); a != 0 || b != 0 {
		t.Errorf("no price: %d, no money: %d, want no request", a, b)
	}
}

func TestRun_RedactionMatchNeverCallsClaude(t *testing.T) {
	called := false
	leg := func(context.Context, ClaudeInput) (claudebridge.ClaudeResult, error) {
		called = true
		return claudebridge.ClaudeResult{}, nil
	}
	out, err := Run(context.Background(), Config{Routing: routing(), Claude: leg, LocalURL: llama(t, "local answer")},
		Task{Family: "docs", Prompt: "why does password=hunter2hunter2 fail"})
	if err != nil || called || out.Route != claudebridge.RouteLocalOnly {
		t.Errorf("out %+v err %v called %v", out, err, called)
	}
}

// An agent worktree's Champion reaches the worktree and nothing else: the
// default allowed paths include /var/zhen/, and a model works here with
// no confirmation.
func TestWorktreeChampion_OnlyTheWorktree(t *testing.T) {
	agent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(agent, "card-7")
	if err := os.Mkdir(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "zhen/card-7"},
		{"config", "user.email", "t@example.invalid"},
		{"config", "user.name", "t"},
		{"commit", "-q", "--allow-empty", "--no-gpg-sign", "-m", "base"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", wt}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
	}
	root, champ, err := worktreeChampion(context.Background(), Config{}, Task{Worktree: wt, AgentRoot: agent}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if root != wt || champ.BranchSandbox() != "zhen/card-7" {
		t.Fatalf("root %q, branch %q", root, champ.BranchSandbox())
	}
	if err := champ.CheckPath(filepath.Join(wt, "lib.go")); err != nil {
		t.Errorf("inside the worktree: %v", err)
	}
	for _, p := range []string{"/var/zhen/notes.md", filepath.Join(agent, "other", "x.go")} {
		if err := champ.CheckPath(p); err == nil {
			t.Errorf("%s passes Rule 1", p)
		}
	}
}

// H4: the route lists a worktree between sandboxed checks, so that git is
// host-side git too: it runs nothing the worktree's config names.
func TestWorktreeFiles_RunsNoProgramTheRepositoryNames(t *testing.T) {
	wt := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.fsmonitor", "touch " + marker + " #"}} {
		if out, err := exec.Command("git", append([]string{"-C", wt}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
	}
	if _, err := WorktreeFiles(context.Background(), wt, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("listing the worktree ran a program from its config")
	}
}

// A task's own limits hold for a family the routing file does not name too.
func TestRun_LimitsHoldForAnUnlistedFamily(t *testing.T) {
	calls, budget := 0, claudebridge.NanoUSD(0)
	leg := func(_ context.Context, in ClaudeInput) (claudebridge.ClaudeResult, error) {
		calls, budget = calls+1, in.Budget
		return claudebridge.ClaudeResult{Text: "ok"}, nil
	}
	cfg := Config{Routing: routing(), Claude: leg, Privacy: stubFilter(t), LocalURL: llama(t, "local answer")}
	out, err := Run(context.Background(), cfg, Task{Family: "new", Prompt: "p", LocalOnly: true})
	if err != nil || calls != 0 || out.Route != claudebridge.RouteLocalOnly {
		t.Errorf("local only: %+v, %v, %d calls", out, err, calls)
	}
	if _, err := Run(context.Background(), cfg, Task{Family: "new", Prompt: "p", MaxClaudeUSD: 0.1}); err != nil || calls != 1 || budget != 100_000_000 {
		t.Errorf("a budget: %v, %d calls, %d", err, calls, budget)
	}
	if _, ok := cfg.Routing.Families["new"]; ok {
		t.Error("the task changed the shared routing")
	}
	cfg.Privacy = nil
	if _, err := Run(context.Background(), cfg, Task{Family: "docs", Prompt: "p"}); err == nil || calls != 1 {
		t.Errorf("no filter and no error saying so: %v, %d calls", err, calls)
	}
}

// The model reads the tracked files but not the check, the task's answer or
// what git does not track; with fixture-check the tests are protected.
func TestWorktreeFilesAndProtectedSet(t *testing.T) {
	wt := t.TempDir()
	for name, text := range map[string]string{"lib.go": "package lib", "sub/x.py": "x = 1\n", "lib_test.go": "package lib // test\n", "sub/test_x.py": "# test\n",
		"check.sh": "SECRET-CHECK\n", "solution.patch": "SECRET-ANSWER\n", "TASK.md": "SECRET-TASK\n", "untracked.go": "UNTRACKED\n"} {
		p := filepath.Join(wt, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", ".", ":!untracked.go"}} {
		if out, err := exec.Command("git", append([]string{"-C", wt}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	all, err := WorktreeFiles(context.Background(), wt, ".")
	if err != nil || !strings.Contains(all, "```file:lib.go\npackage lib\n```\n") || !strings.Contains(all, "file:sub/x.py") {
		t.Errorf("all: %q, %v", all, err)
	}
	if strings.Contains(all, "SECRET") || strings.Contains(all, "UNTRACKED") {
		t.Errorf("the model sees what it must not: %q", all)
	}
	if sub, err := WorktreeFiles(context.Background(), wt, "sub"); err != nil || strings.Contains(sub, "lib.go") || !strings.Contains(sub, "file:sub/x.py") {
		t.Errorf("sub: %q, %v", sub, err)
	}
	three := []string{"sub/check.sh", "sub/TASK.md", "sub/solution.patch"}
	if got := protectedSet(context.Background(), wt, "sub", "go-test"); !reflect.DeepEqual(got, three) {
		t.Errorf("go-test: %q", got)
	}
	if got := protectedSet(context.Background(), wt, "sub", "fixture-check"); !reflect.DeepEqual(got, append(three, "lib_test.go", "sub/test_x.py")) {
		t.Errorf("fixture-check: %q", got)
	}
}

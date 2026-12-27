// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// A run that a crash cut short leaves half a line. -skip-done must not take
// the file for empty: every task in it would be paid for again.
func TestEvaluator_SkipDoneRefusesAResultsFileItCannotRead(t *testing.T) {
	b := &fakeBrain{name: "claude", replies: []string{"==="}}
	e, out := newEval(t, b, &fakeRunner{exit: passIfFixed}, t.TempDir())
	e.o.skipDone = true
	tasks := []Task{{ID: "k1", Family: "review", Judge: "key", Ref: "x#k1"}}
	if code := e.runAll(context.Background(), tasks, io.Discard); code != 0 || len(b.prompts) != 1 {
		t.Fatalf("a first run, with no file yet: exit %d, %d asked", code, len(b.prompts))
	}
	f, err := os.OpenFile(out, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"task":"k2","fam`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if code := e.runAll(context.Background(), tasks, io.Discard); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if len(b.prompts) != 1 {
		t.Errorf("asked %d times, want 1: a finished task was paid for again", len(b.prompts))
	}
}

// Every system prompt the evaluator sends has its bridge.
func TestClaudeBrain_HasABridgeForEverySystemPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", home)
	t.Setenv("ANTHROPIC_API_KEY", "not-a-key")
	t.Setenv("ZHEN_SECRET_SCANNER", "/bin/false")
	o := &options{model: "claude-opus-5-5", effort: "low", claudeKeyTok: 10, claudeRepoTok: 10, dailyCapUSD: 1, ledger: filepath.Join(home, "ledger.json")}
	b, err := newClaudeBrain(context.Background(), o, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for name, system := range map[string]string{"key": systemKey, "repo": systemRepo, "runbook": systemRunbook} {
		if b.bridges[system] == nil {
			t.Errorf("no bridge for the %s prompt: each of its tasks fails", name)
		}
	}
}

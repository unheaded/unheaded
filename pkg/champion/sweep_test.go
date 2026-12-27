// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package champion

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A tool that decodes its input into a struct reads "Path" as path, so Rule 1
// must not pass a call because it is spelled another way.
func TestRule1_JudgesNoOtherSpellingOfPath(t *testing.T) {
	c, _ := newTestChampion(t)
	in := filepath.Join(c.config.ProjectRoot, "ok.txt")
	for _, args := range []map[string]any{
		{"Path": "/etc/shadow"}, {"path": in, "PATH": "/etc/shadow"},
	} {
		if d, err := c.AcceptToolCall(context.Background(), ToolCall{Name: "file_read", Args: args}); err == nil || d.Allow {
			t.Errorf("%v accepted", args)
		}
	}
	if d, err := c.AcceptToolCall(context.Background(), ToolCall{Name: "file_read", Args: map[string]any{"path": in}}); err != nil || !d.Allow {
		t.Errorf("a plain read refused: %v", err)
	}
}

// dry_run "true" was read as no dry_run at all: a live run.
func TestRunbookExecute_ADryRunThatIsNotABooleanIsRefused(t *testing.T) {
	c, _ := newTestChampion(t)
	for _, v := range []any{"true", 1.0, nil} {
		tc := ToolCall{Name: "runbook_execute", Args: map[string]any{"name": "infra/x", "dry_run": v}, standing: true,
			Justification: []Reference{{SourceTrust: "direct-user"}}}
		if _, err := c.Dispatch(context.Background(), tc); err == nil || !strings.Contains(err.Error(), "dry_run") {
			t.Errorf("Dispatch with dry_run %#v: %v", v, err)
		}
		if _, err := c.dispatchUnderlying(context.Background(), tc); err == nil || !strings.Contains(err.Error(), "dry_run") {
			t.Errorf("confirmed with dry_run %#v: %v", v, err)
		}
	}
}

func TestConfirmCall_NoDeadlineIsExpired(t *testing.T) {
	c, _ := newTestChampion(t)
	p, err := c.PendingCallFor(ToolCall{Name: "write_file", Args: map[string]any{"path": filepath.Join(c.config.ProjectRoot, "a.txt"), "content": "x"}}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p.ExpiresAt = time.Time{}
	if _, err := c.ConfirmCall(context.Background(), p, p.SHA256, QueuePrincipal); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("a call with no deadline: %v", err)
	}
}

// A misspelt fail_on_output was dropped, and gofmt -l then always passed.
func TestParseChecks_RefusesAnUnknownField(t *testing.T) {
	if _, err := ParseChecks([]byte("version: 1\nchecks:\n  gofmt-l:\n    argv: [gofmt, -l, \"{path}\"]\n    fail_on_ouput: true\n")); err == nil {
		t.Error("a misspelt field was accepted")
	}
}

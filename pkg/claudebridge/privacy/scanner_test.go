// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package privacy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scannerSaying is a redactor whose secret scanner prints report.
func scannerSaying(t *testing.T, report string) *Redactor {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report"), []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	scanner := filepath.Join(dir, "scanner")
	if err := os.WriteFile(scanner, []byte("#!/bin/sh\ncat >/dev/null\ncat '"+dir+"/report'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := NewRedactor(RedactorConfig{Scanner: scanner, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A secret of a shape none of this package's own patterns know is removed
// because the scanner found it.
func TestRedact_WhatOnlyTheScannerKnows(t *testing.T) {
	// Made-up words, put in by name so that the repository's own scan does not
	// take them for a secret.
	const long, short = "vermilion-otter-zq81", "vermilion"
	const text = "deploy with " + long + " today, then " + short + " again"
	for name, report := range map[string]string{
		"secret":             `[{"Secret":"` + short + `"},{"Secret":"` + long + `"}]`,
		"match, no secret":   `[{"Match":"` + long + `"},{"Match":"` + short + `"}]`,
		"one inside another": `[{"Secret":"` + long + `","Match":"deploy"},{"Secret":"` + short + `"}]`,
	} {
		for _, tier := range []Tier{TierRepo, TierOps} {
			out, n, err := scannerSaying(t, report).Redact(context.Background(), text, tier)
			if err != nil {
				t.Fatal(err)
			}
			if want := "deploy with [REDACTED:secret#1] today, then [REDACTED:secret#2] again"; out != want || n["secret"] != 2 {
				t.Errorf("%s, %s: %q (%s)", name, tier, out, n)
			}
		}
	}
}

// A scanner that ran and said something else than a report has not looked.
func TestRedact_AScannerWithoutAReportFailsClosed(t *testing.T) {
	for _, report := range []string{"", "no leaks found", `[{"Secret":`, `{"Secret":"x"}`} {
		if out, _, err := scannerSaying(t, report).Redact(context.Background(), "anything", TierRepo); err == nil || out != "" {
			t.Errorf("a scanner that says %q let %q through (%v)", report, out, err)
		}
	}
}

// Repository text is sent as it is, however long; only a tool that reads a
// file gives repository text by its path.
func TestFilter_OnlyAFileReadIsRepositoryText(t *testing.T) {
	root := gitRepo(t)
	args := map[string]any{"path": filepath.Join(root, "README.md")}
	long := strings.Repeat("a line of the repository\n", 2000)
	local := &echoLocal{}
	f := &Filter{Redactor: scannerSaying(t, `[]`), Local: local}
	if out, o, err := f.ToolResult(context.Background(), "read_file", args, root, long); err != nil || out != long || o.Tier != TierRepo || local.calls != 0 {
		t.Errorf("read_file: %d of %d bytes, %+v, %v", len(out), len(long), o, err)
	}
	if got := (Classifier{}).Classify("run_check", args, root); got != TierOps {
		t.Errorf("run_check with a tracked path = %v, want T1", got)
	}
	if got := (Classifier{}).Classify("read_file", args, ""); got != TierOps {
		t.Errorf("a read with no project root = %v, want T1", got)
	}
}

// A scanner that says "nothing found" and then fails has not said it.
func TestRedact_AFailedScannersReportIsNotBelieved(t *testing.T) {
	p := filepath.Join(t.TempDir(), "scanner")
	if err := os.WriteFile(p, []byte("#!/bin/sh\ncat >/dev/null\necho '[]'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := NewRedactor(RedactorConfig{Scanner: p, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if out, _, err := r.Redact(t.Context(), "anything", TierRepo); err == nil || out != "" {
		t.Errorf("%q, %v", out, err)
	}
	if _, err := NewRedactor(RedactorConfig{Scanner: t.TempDir()}); err == nil {
		t.Error("a directory was accepted as the scanner")
	}
}

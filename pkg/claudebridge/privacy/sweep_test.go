// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package privacy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// `-privacy Strict` behaved as standard: ops data went out, redacted.
func TestFilter_AModeThatIsNoModeWithholds(t *testing.T) {
	f := &Filter{Redactor: newTestRedactor(t), Mode: "Strict"}
	if out, _, err := f.ToolResult(context.Background(), "service_health", nil, "", "wotan ok"); !errors.Is(err, ErrStrictWithheld) || out != "" {
		t.Errorf("out %q, err %v", out, err)
	}
}

// git reads a path as a pattern: an untracked file named "*" matched every
// tracked one and left as repository text.
func TestClassify_AFileNameIsNotAPattern(t *testing.T) {
	root := gitRepo(t)
	for _, name := range []string{"*", ":(top)README.md", "READM[E].md"} {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte("ops"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := (Classifier{}).Classify("read_file", map[string]any{"path": p}, root); got != TierOps {
			t.Errorf("untracked %q = %v, want T1", name, got)
		}
	}
}

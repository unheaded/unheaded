// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhencapture

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A secret in a tool's input has no shape of its own: the key names it.
func TestToolInputSecretsByKey(t *testing.T) {
	w, err := Open(filepath.Join(t.TempDir(), "cap"))
	if err != nil {
		t.Fatal(err)
	}
	rec := &Record{Source: "t", Route: RouteLocal, Time: time.Now(), ToolCalls: []ToolCall{{Name: "x", Input: json.RawMessage(
		`{"password":"hunter2222","auth":{"token":[90210]},"token_count":7,"path":"/a","input":{"note":"kept"}}`)}}}
	if err := w.Write(rec); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(w.Dir(), "*.jsonl"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hunter2222", "90210"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("the capture holds %s: %s", secret, b)
		}
	}
	for _, kept := range []string{`"token_count":7`, `"path":"/a"`, `"note":"kept"`} {
		if !strings.Contains(string(b), kept) {
			t.Errorf("%s is gone: %s", kept, b)
		}
	}
	if rec.Redactions != 2 {
		t.Errorf("%d redactions, want 2", rec.Redactions)
	}
}

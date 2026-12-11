// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package champion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Review 2026-12-02, L3: an approved patch binds the file it patches. The
// target's hash is put into the call when it is queued, so it is signed and
// shown; a file changed since is refused, and so is old_text that occurs
// more than once.
func TestPatchBindsItsTarget(t *testing.T) {
	requireOpenat2(t)
	dir := t.TempDir()
	f := filepath.Join(dir, "p.txt")
	if err := os.WriteFile(f, []byte("secret X\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{ProjectRoot: dir}, &mockStore{nextID: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.PendingCallFor(ToolCall{Name: "patch_file", Args: map[string]any{"path": f, "old_text": "X", "new_text": "Y", "target_sha256": "forged"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("secret X\n"))
	if p.Args["target_sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("target not bound (or the caller's taken): %v", p.Args["target_sha256"])
	}
	// The file changes before the run: refused, untouched.
	if err := os.WriteFile(f, []byte("other X\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ConfirmCall(context.Background(), p, p.SHA256, QueuePrincipal); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("a changed target: %v", err)
	}
	if b, _ := os.ReadFile(f); string(b) != "other X\n" {
		t.Fatalf("patched anyway: %q", b)
	}
	// Unchanged: it runs.
	if err := os.WriteFile(f, []byte("secret X\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ConfirmCall(context.Background(), p, p.SHA256, QueuePrincipal); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); string(b) != "secret Y\n" {
		t.Fatalf("%q", b)
	}
	// A patch that could apply in two places applies in none.
	if err := os.WriteFile(f, []byte("X and X\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.PatchFile(context.Background(), f, "X", "Y"); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("an ambiguous patch: %v", err)
	}
	// A patch of a file that is not there cannot be queued.
	if _, err := c.PendingCallFor(ToolCall{Name: "patch_file", Args: map[string]any{"path": filepath.Join(dir, "none"), "old_text": "a", "new_text": "b"}}, time.Hour); err == nil {
		t.Fatal("queued a patch of nothing")
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"unheaded/cmd/tyrin/internal/verdict"
)

// The service says how much of its log it cut off; a check that reads the
// log says it too, and leaves the file as it is.
func TestACutLogIsTold(t *testing.T) {
	cat, err := verdict.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	whole := `{"id":"Rust_hex","v":"cut","by":"t","at":"2026-12-27T00:00:00Z"}`
	for name, c := range map[string]struct{ body, want string }{
		"whole":      {whole + "\n", ""},
		"torn":       {whole + "\n" + `{"id":"Rust`, `"bytes":11,"message":"the verdict log ended with part of a line`},
		"no newline": {whole, `the verdict log ended with a whole verdict and no newline`},
	} {
		p := filepath.Join(t.TempDir(), "log.jsonl")
		if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module m\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, errs := check(t, "-root", root, "-log", p)
		if code != 0 || strings.Contains(errs, "its last 11 bytes are part of a line and were not read") != (name == "torn") {
			t.Errorf("%s: check: exit %d, %s", name, code, errs)
		}
		if b, _ := os.ReadFile(p); string(b) != c.body {
			t.Errorf("%s: check changed the log", name)
		}
		var out bytes.Buffer
		s, err := openLog(cat, p, zerolog.New(&out))
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		if c.want == "" && out.Len() != 0 || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: the log says %q, want %q", name, out.String(), c.want)
		}
		if b, _ := os.ReadFile(p); string(b) != whole+"\n" {
			t.Errorf("%s: the file is %q", name, b)
		}
	}
}

// serve is what opens the log that way. An export key that is none ends it
// right after.
func TestServeTellsThatItCutTheLog(t *testing.T) {
	noWell(t)
	dir := t.TempDir()
	p, key := filepath.Join(dir, "log.jsonl"), filepath.Join(dir, "none.export")
	for f, body := range map[string]string{p: `{"id":"Rust`, key: "no key"} {
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("TYRIN_STORE", "jsonl")
	t.Setenv("TYRIN_LOG", p)
	t.Setenv("TYRIN_EXPORT_KEY_FILE", key)
	t.Setenv("TYRIN_READ_ONLY", "")
	cat, err := verdict.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stderr
	os.Stderr = out
	err = serve(cat)
	os.Stderr = was
	if err == nil || !strings.Contains(err.Error(), "TYRIN_EXPORT_KEY_FILE") {
		t.Fatalf("serve = %v", err)
	}
	if b, _ := os.ReadFile(out.Name()); !strings.Contains(string(b), `"bytes":11,`) {
		t.Errorf("the service's log says %q", b)
	}
}

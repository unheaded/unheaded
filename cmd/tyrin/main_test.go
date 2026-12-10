// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/advisory"
)

// Only the page shell is served before auth: exactly three paths, GET or
// HEAD, no escapes. Anything else, the API above all, goes through the chain.
func TestIsShell(t *testing.T) {
	for _, c := range []struct {
		method, target string
		want           bool
	}{
		{"GET", "/", true},
		{"HEAD", "/app.js", true},
		{"GET", "/app.css", true},
		{"POST", "/", false},
		{"GET", "/api/v1/state", false},
		{"GET", "/api/v1/export.md", false},
		{"GET", "/metrics", false},
		{"GET", "/app.js/", false},
		{"GET", "/%61pp.js", false},
		{"GET", "/index.html", false},
	} {
		r := httptest.NewRequest(c.method, c.target, nil)
		if got := isShell(r); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.target, got, c.want)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	t.Setenv("TYRIN_LISTEN", "")
	t.Setenv("TYRIN_STORE", "")
	t.Setenv("TYRIN_READ_ONLY", "")
	t.Setenv("TYRIN_LOG_LEVEL", "")
	c, err := loadConfig()
	if err != nil || len(c.listen) != 1 || c.listen[0] != ":20003" || c.store != "well" || c.readOnly || c.level != "info" {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	t.Run("list", func(t *testing.T) {
		t.Setenv("TYRIN_LISTEN", "127.0.0.1:20003, 172.17.0.1:20003")
		c, err := loadConfig()
		if err != nil || len(c.listen) != 2 || c.listen[1] != "172.17.0.1:20003" {
			t.Fatalf("%+v %v", c.listen, err)
		}
	})
	t.Run("empty list", func(t *testing.T) {
		t.Setenv("TYRIN_LISTEN", " , ")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "no address") {
			t.Fatalf("%v", err)
		}
	})
	for k, v := range map[string]string{"TYRIN_LISTEN": "127.0.0.1", "TYRIN_STORE": "sqlite", "TYRIN_READ_ONLY": "yes", "TYRIN_LOG_LEVEL": "trace"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("%s=%s: %v", k, v, err)
			}
		})
	}
}

// serve has no open mode (ADR-113 requirement 4).
func TestServeRefusesWithoutAuth(t *testing.T) {
	t.Setenv("AUTH_ENABLED", "false")
	var out, errb bytes.Buffer
	if code := run([]string{"serve"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "AUTH_ENABLED") {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
}

func TestRunUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(nil, &out, &errb); code != 2 {
		t.Fatalf("no command: %d", code)
	}
	if code := run([]string{"nope"}, &out, &errb); code != 2 {
		t.Fatalf("unknown command: %d", code)
	}
	out.Reset()
	if code := run([]string{"export"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Decided: 32 / 235") {
		t.Fatalf("export: %d %q", code, out.String()[:min(80, out.Len())])
	}
}

func TestAdvisoriesHandler(t *testing.T) {
	path := filepath.Join(t.TempDir(), "advisories.json")
	h := advisoriesHandler(path)
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/advisories", nil))
		return w
	}
	if w := get(); w.Code != 404 || !strings.Contains(w.Body.String(), "tyrin enrich") {
		t.Fatalf("no report: %d %s", w.Code, w.Body.String())
	}
	r := advisory.Report{Commit: "c1", OSV: map[string]time.Time{"Go": time.Unix(1, 0)}, Findings: []advisory.Finding{{Item: "Go_x"}}}
	if err := advisory.Write(path, r); err != nil {
		t.Fatal(err)
	}
	if w := get(); w.Code != 200 || !strings.Contains(w.Body.String(), `"commit":"c1"`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("report: %d %s", w.Code, w.Body.String())
	}
	// A new report is read again (its mtime moves).
	r.Commit = "c2"
	if err := advisory.Write(path, r); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if w := get(); !strings.Contains(w.Body.String(), `"commit":"c2"`) {
		t.Fatalf("new report not read: %s", w.Body.String())
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	evenLater := later.Add(time.Minute)
	_ = os.Chtimes(path, evenLater, evenLater)
	if w := get(); w.Code != 500 {
		t.Fatalf("bad report: %d", w.Code)
	}
}

func TestHeadCommit(t *testing.T) {
	root := t.TempDir()
	if got := headCommit(root); got != "" {
		t.Fatalf("no .git: %q", got)
	}
	_ = os.MkdirAll(filepath.Join(root, ".git"), 0o750)
	_ = os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/develop\n"), 0o600)
	if got := headCommit(root); got != "" {
		t.Fatalf("a branch with no ref anywhere: %q", got)
	}
	cd := strings.Repeat("cd", 20)
	_ = os.WriteFile(filepath.Join(root, ".git", "packed-refs"), []byte("# pack-refs with: peeled\n"+cd+" refs/heads/develop\n"), 0o600)
	if got := headCommit(root); got != cd {
		t.Fatalf("a packed branch: %q", got)
	}
	ef := strings.Repeat("ef", 20)
	_ = os.MkdirAll(filepath.Join(root, ".git", "refs", "heads"), 0o750)
	_ = os.WriteFile(filepath.Join(root, ".git", "refs", "heads", "develop"), []byte(ef+"\n"), 0o600)
	if got := headCommit(root); got != ef {
		t.Fatalf("a branch's ref file: %q", got)
	}
	_ = os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/../../config\n"), 0o600)
	if got := headCommit(root); got != "" {
		t.Fatalf("a ref that climbs out: %q", got)
	}
	h := strings.Repeat("ab", 20)
	_ = os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte(h+"\n"), 0o600)
	if got := headCommit(root); got != h {
		t.Fatalf("detached: %q", got)
	}
}

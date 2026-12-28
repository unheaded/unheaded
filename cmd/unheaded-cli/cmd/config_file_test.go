// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// userConfig writes text as the user's configuration in a home of its own.
func userConfig(t *testing.T, text string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".unheaded", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A configuration that cannot be read is not the default one: nothing is sent
// to localhost in its place, it is not called valid, and it is not replaced.
func TestExecute_ABrokenConfigIsNotReplacedByTheDefaults(t *testing.T) {
	const broken = "current_context: prod\ncontexts:\n  prod:\n    endpoint: https://prod:17000\n   wotan_addr: x\n"
	path := userConfig(t, broken)
	for _, args := range [][]string{
		{"config", "set", "defaults.namespace", "x"},
		{"config", "use-context", "local"},
		{"config", "validate"},
		{"config", "view"},
		{"container", "delete", "web"},
		{"service", "list"},
	} {
		err := NewRootCommand().Execute(args)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%v: %v, want an error that names %s", args, err, path)
		}
		if got, rerr := os.ReadFile(path); rerr != nil || string(got) != broken {
			t.Fatalf("%v rewrote the file: %q, %v", args, got, rerr)
		}
	}
	if err := NewRootCommand().Execute([]string{"config", "init", "--force"}); err != nil {
		t.Errorf("config init --force must still start again: %v", err)
	}
	if err := NewRootCommand().Execute([]string{"config", "validate"}); err != nil {
		t.Errorf("after init: %v", err)
	}
}

func TestConfigSet_AFileWithoutContexts(t *testing.T) {
	path := userConfig(t, "defaults:\n  output_format: json\n")
	if err := NewRootCommand().Execute([]string{"config", "set", "contexts.prod.endpoint", "https://prod:17000"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "https://prod:17000") {
		t.Errorf("%s", b)
	}
}

// The file is replaced whole: a reader, or a crash, sees the old one or the
// new one. A hard link to the old one shows which way it was written.
func TestConfigSet_ReplacesTheFile(t *testing.T) {
	const text = "current_context: local\ncontexts:\n  local:\n    endpoint: http://localhost:17000\n"
	path := userConfig(t, text)
	old := path + ".old"
	if err := os.Link(path, old); err != nil {
		t.Skip("no hard links here:", err)
	}
	if err := NewRootCommand().Execute([]string{"config", "set", "defaults.namespace", "x"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(old); string(b) != text {
		t.Errorf("the old file was written over in place: %q", b)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", fi.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".config.yaml.*")); len(left) != 0 {
		t.Errorf("temporaries left: %v", left)
	}
}

func TestGenerate_UnknownServiceIsAnError(t *testing.T) {
	if _, err := resolveServiceConfigs("wotan, wotam"); err == nil || !strings.Contains(err.Error(), `"wotam"`) {
		t.Errorf("a misspelt service: %v", err)
	}
	if got, err := resolveServiceConfigs("wotan, timeguru"); err != nil || len(got) != 2 {
		t.Errorf("%d, %v", len(got), err)
	}
	if got, err := resolveServiceConfigs(""); err != nil || len(got) != 5 {
		t.Errorf("%d, %v", len(got), err)
	}
}

func TestAPIError_IsShortPlainText(t *testing.T) {
	msg := (&apiError{Status: 502, Msg: "\x1b[2J" + strings.Repeat("é", 1<<20)}).Error()
	if len(msg) > 2*maxErrorText || strings.ContainsFunc(msg, unicode.IsControl) || strings.ContainsRune(msg, unicode.ReplacementChar) {
		t.Errorf("%d bytes: %.80q", len(msg), msg)
	}
}

// A context that is not there, or has no endpoint, is no valid configuration.
func TestConfigValidate_Contexts(t *testing.T) {
	for _, text := range []string{
		"current_context: prod\ncontexts:\n  local:\n    endpoint: http://localhost:17000\n",
		"current_context: local\ncontexts:\n  local:\n    wotan_addr: x\n",
	} {
		userConfig(t, text)
		if err := NewRootCommand().Execute([]string{"config", "validate"}); err == nil {
			t.Errorf("called valid:\n%s", text)
		}
	}
}

// config init leaves a configuration that is there alone.
func TestConfigInit_KeepsWhatIsThere(t *testing.T) {
	const text = "current_context: prod\ncontexts:\n  prod:\n    endpoint: https://prod:17000\n"
	path := userConfig(t, text)
	if err := NewRootCommand().Execute([]string{"config", "init"}); err == nil {
		t.Error("init over a configuration reported success")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != text {
		t.Errorf("the file is now %q, %v", got, err)
	}
}

// A write that fails leaves the old file and nothing beside it.
func TestWriteConfigFile_FailureLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o750); err != nil { // a rename onto it fails
		t.Fatal(err)
	}
	if err := writeConfigFile(path, []byte("x")); err == nil {
		t.Fatal("written over a directory")
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

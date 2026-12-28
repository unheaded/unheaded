// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A broken config file must be named in the error, with yaml's line, so
// the operator knows which file to fix (S-LOW-FRUIT Phase 6).
func TestLoadConfigErrorNamesFileAndLine(t *testing.T) {
	cases := map[string]string{
		"unclosed flow sequence": "once: [\n",
		"tab indentation":        "a:\n\tb: 1\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "huginn.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := loadConfig(path)
			if err == nil {
				t.Fatal("broken YAML loaded without error")
			}
			if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "line") {
				t.Errorf("error %q should name %s and a line", err, path)
			}
		})
	}
}

// A key huginn does not know stops the start and is named, at every depth; so
// does a second document, which nothing would read.
func TestLoadConfigRefusesUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "huginn.yaml")
	for body, key := range map[string]string{
		"textfiles_dir: /x\n":                                   "textfiles_dir",
		"collection:\n  intervall: 5s\n":                        "intervall",
		"sinks:\n  victoria_metrics:\n    push_intervals: 1s\n": "push_intervals",
		"databases:\n  - name: a\n    password: b\n":            "password",
		"listen: a:1\n---\nlisten: b:1\n":                       "more than one",
		"":                                                      "",
		"# only a note\n":                                       "",
		"---\nlisten: 127.0.0.1:1\n":                            "",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadConfig(path)
		if key == "" {
			if err != nil {
				t.Errorf("%q: %v", body, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), path) {
			t.Errorf("%q: %v, want an error that names %s and the file", body, err, key)
		}
	}
}

// The example loads as it is, and with every setting it only shows put in.
func TestLoadConfigTheExampleLoads(t *testing.T) {
	const example = "huginn.yaml.example"
	if _, err := loadConfig(example); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	shown := regexp.MustCompile(`(?m)^# (listen: .*|host_label: .*|databases:|  - name: .*|    dsn: .*|textfile_dir: /.*|textfile_warden_uid: [0-9]+|textfile_planned_stop_uid: [0-9]+)$`)
	path := filepath.Join(t.TempDir(), "huginn.yaml")
	body := strings.ReplaceAll(string(raw), "# databases: optional", "# optional")
	if err := os.WriteFile(path, []byte(shown.ReplaceAllString(body, "$1")), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen == "" || len(cfg.Databases) != 3 || cfg.Databases[2].DSN == "" || cfg.TextfileDir != "/var/lib/unheaded/textfile" || cfg.TextfileWardenUID == 0 {
		t.Errorf("the settings the example shows were not read: %+v", cfg)
	}
}

func TestLoadConfigMissingFileIsOptional(t *testing.T) {
	if _, err := loadConfig(filepath.Join(t.TempDir(), "absent.yaml")); err != nil {
		t.Errorf("a missing config file is optional, got %v", err)
	}
}

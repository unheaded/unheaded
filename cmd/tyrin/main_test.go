// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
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

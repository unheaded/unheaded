// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// No service can forget the observer (ADR-160 layer A): outside this package
// a tls.Config is made inside one of the profile functions, net/http never
// makes a TLS listener itself, and a gRPC server's credentials come from
// ServerTLSConfigToCredentials. A line that has a reason to differ says so
// with `tls-unobserved:`.
func TestEveryTLSConfigIsObserved(t *testing.T) {
	config := regexp.MustCompile(`\b(?:tls|cryptotls|stdtls)\.Config\{`)
	rules := []struct {
		bad  *regexp.Regexp
		ok   func(line string) bool
		want string
	}{
		{config, func(l string) bool { return regexp.MustCompile(`\bApply(?:Strict|Browser|Outbound)\(`).MatchString(l) }, "make it inside ApplyStrict, ApplyBrowser or ApplyOutbound, on one line"},
		{regexp.MustCompile(`\.(?:ListenAndServeTLS|ServeTLS)\(`), func(string) bool { return false }, "serve through pkg/tls (Serve, ListenAndServe, NewListener)"},
		{regexp.MustCompile(`grpc\.Creds\(`), func(l string) bool { return strings.Contains(l, "ServerTLSConfigToCredentials(") }, "take a gRPC server's credentials from pkg/tls's ServerTLSConfigToCredentials"},
	}
	root, seen := filepath.Join("..", ".."), 0
	for _, dir := range []string{"cmd", "pkg", "services"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			if d.IsDir() {
				// The Lich probes other people's TLS; this package is the rule.
				if rel == filepath.Join("pkg", "tls") || rel == filepath.Join("cmd", "lich-security") || d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				code, _, _ := strings.Cut(line, "//")
				if config.MatchString(code) {
					seen++
				}
				for _, r := range rules {
					if r.bad.MatchString(code) && !r.ok(code) && !strings.Contains(line, "tls-unobserved:") {
						t.Errorf("%s:%d: %s\n\t%s", rel, i+1, r.want, strings.TrimSpace(line))
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen < 8 {
		t.Fatalf("only %d tls.Config literals found: the scan is broken", seen)
	}
}

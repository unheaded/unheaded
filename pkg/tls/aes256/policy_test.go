// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package aes256_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Every binary that can speak TLS links this package, so every process
// prefers AES-256 on TLS 1.3 (ADR-159 ruling 3). A binary that uses
// pkg/tls gets it from there; one that reaches crypto/tls another way
// (net/http, a database driver) needs the blank import in its main.go:
//
//	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
func TestEveryTLSBinaryLinksTheReorder(t *testing.T) {
	cmd := exec.Command("go", "list", "-f", `{{if eq .Name "main"}}{{.ImportPath}}|{{join .Deps " "}}{{end}}`, "./cmd/...", "./services/...", "./deploy/...")
	cmd.Dir = "../../.."
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=readonly")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	mains, speakTLS := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		pkg, deps, ok := strings.Cut(line, "|")
		if !ok || pkg == "" {
			continue
		}
		mains++
		deps = " " + deps + " "
		if !strings.Contains(deps, " crypto/tls ") {
			continue
		}
		speakTLS++
		if !strings.Contains(deps, " unheaded/pkg/tls/aes256 ") {
			t.Errorf("%s links crypto/tls without unheaded/pkg/tls/aes256: add the blank import to its main.go", pkg)
		}
	}
	if mains < 40 || speakTLS < 20 {
		t.Fatalf("go list found %d binaries, %d with crypto/tls: the scan is broken", mains, speakTLS)
	}
}

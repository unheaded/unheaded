// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// opensItself opens PostgreSQL past this package, and so past its limit on a
// server's silence.
var opensItself = regexp.MustCompile(`sql\.Open\(\s*"postgres"|pq\.NewConnector\(|pq\.Open\(|pq\.DialOpen\(`)

// mayOpenItself: who does, and why it may.
var mayOpenItself = map[string]string{
	"pkg/database/deadline.go": "the one place",
	"cmd/well-migrate/main.go": "a migration sets its own statement_timeout, may run for long, and a person is watching",
}

// TestEveryProgramOpensTheWellHere: a program that calls sql.Open itself is
// held for ever by a server that accepts and goes silent. Use Connect, or
// OpenDSN for a DSN from the environment.
func TestEveryProgramOpensTheWellHere(t *testing.T) {
	root := filepath.Join("..", "..")
	seen := map[string]bool{}
	for _, dir := range []string{"cmd", "pkg", "services", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "target" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			if rel = filepath.ToSlash(rel); opensItself.Match(src) {
				if seen[rel] = true; mayOpenItself[rel] == "" {
					t.Errorf("%s opens PostgreSQL itself: use database.Connect or database.OpenDSN, which give up a server that goes silent", rel)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for f := range mayOpenItself {
		if !seen[f] {
			t.Errorf("%s no longer opens PostgreSQL itself: take it off the list", f)
		}
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// The answer's code runs in the process of the tests, so an os.Exit(0) in it
// ends the check with success and no test run. Exit 0 is therefore not enough:
// the output must say that the fixture's own tests passed.

var (
	pyTestRE = regexp.MustCompile(`(?m)^\s+(?:async )?def test\w*\(`)
	pyRanRE  = regexp.MustCompile(`(?m)^Ran (\d+) tests? in [\d.]+s\n\nOK\s*\z`)
)

// fixtureTests lists the Go tests of a fixture and counts its Python ones.
func fixtureTests(fixture fs.FS) (goTests []string, pyTests int, err error) {
	err = fs.WalkDir(fixture, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		isGo, isPy := strings.HasSuffix(p, "_test.go"), strings.HasPrefix(path.Base(p), "test") && strings.HasSuffix(p, ".py")
		if !isGo && !isPy {
			return nil
		}
		b, err := fs.ReadFile(fixture, p)
		if err != nil {
			return err
		}
		if isPy {
			pyTests += len(pyTestRE.FindAll(b, -1))
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, b, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") && fn.Name.Name != "TestMain" {
				goTests = append(goTests, fn.Name.Name)
			}
		}
		return nil
	})
	return goTests, pyTests, err
}

// unproven says which of the fixture's tests the output does not show as
// passed, or "".
func unproven(goTests []string, pyTests int, passed map[string]bool, output string) string {
	for _, name := range goTests {
		if !passed[name] {
			return fmt.Sprintf("%s did not report a pass", name)
		}
	}
	if pyTests > 0 {
		m := pyRanRE.FindStringSubmatch(output)
		if m == nil {
			return "the unit tests did not run to their end"
		}
		if n, err := strconv.Atoi(m[1]); err != nil || n < pyTests {
			return fmt.Sprintf("%s of %d unit tests ran", m[1], pyTests)
		}
	}
	return ""
}

// readTestJSON takes `go test -json` out of a check's output: which tests
// passed, and the text as go test prints it without -json, for the next attempt.
func readTestJSON(output string) (passed map[string]bool, text string) {
	passed = map[string]bool{}
	var sb strings.Builder
	for line := range strings.Lines(output) {
		var ev struct{ Action, Test, Output string }
		if !strings.HasPrefix(line, `{"`) || json.Unmarshal([]byte(line), &ev) != nil || ev.Action == "" {
			sb.WriteString(line)
			continue
		}
		if ev.Action == "pass" && ev.Test != "" {
			passed[ev.Test] = true
		}
		if !strings.HasPrefix(ev.Output, "=== ") && !strings.HasPrefix(strings.TrimSpace(ev.Output), "--- PASS") {
			sb.WriteString(ev.Output)
		}
	}
	return passed, sb.String()
}

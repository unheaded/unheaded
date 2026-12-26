// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The pages below list what the tree has. Each list went stale when a unit or
// a port was added and the page was not; these tests hold the two together.

var unitFile = regexp.MustCompile(`\.(service|timer|path|socket|slice|target)$`)

// stem is a unit file's name without its kind.
func stem(unit string) string { return unit[:strings.LastIndex(unit, ".")] }

// TestUnitsPageListsEveryUnit: wiki/Systemd-Units.md names every unit in
// deploy/systemd and deploy/systemd/user, and its table of the repository's
// units names none that is gone.
func TestUnitsPageListsEveryUnit(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../wiki/Systemd-Units.md")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	stems := map[string]bool{}
	for _, dir := range []string{"../../deploy/systemd", "../../deploy/systemd/user"} {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if !f.IsDir() && unitFile.MatchString(f.Name()) {
				stems[stem(f.Name())] = true
			}
		}
	}
	if len(stems) == 0 {
		t.Fatal("no unit file found")
	}
	for s := range stems {
		if !regexp.MustCompile("`" + regexp.QuoteMeta(s) + "[.`]").MatchString(page) {
			t.Errorf("wiki/Systemd-Units.md does not name %s", s)
		}
	}

	_, table, ok := strings.Cut(page, "\n## All units in the repo\n")
	if !ok {
		t.Fatal("wiki/Systemd-Units.md has no section \"All units in the repo\"")
	}
	named := regexp.MustCompile("`([a-z0-9@-]+\\.(?:service|timer|path|socket|slice|target))`")
	for _, line := range strings.Split(table, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 3 {
			continue
		}
		for _, m := range named.FindAllStringSubmatch(cells[1], -1) {
			if !stems[stem(m[1])] {
				t.Errorf("wiki/Systemd-Units.md has a row for %s, which is no unit of deploy/systemd", m[1])
			}
		}
	}
}

// TestPortPageListsEveryPort: wiki/Port-Registry.md has every port constant of
// pkg/ports/ports.go.
func TestPortPageListsEveryPort(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../wiki/Port-Registry.md")
	if err != nil {
		t.Fatal(err)
	}
	onPage := regexp.MustCompile(`\d+`).FindAllString(string(raw), -1)
	file, err := parser.ParseFile(token.NewFileSet(), filepath.FromSlash("../../pkg/ports/ports.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	ast.Inspect(file, func(n ast.Node) bool {
		d, ok := n.(*ast.GenDecl)
		if !ok {
			return true
		}
		if d.Tok != token.CONST {
			return false
		}
		for _, sp := range d.Specs {
			vs := sp.(*ast.ValueSpec)
			for i, v := range vs.Values {
				lit, ok := v.(*ast.BasicLit)
				if !ok || lit.Kind != token.INT {
					continue
				}
				seen++
				if !slices.Contains(onPage, lit.Value) {
					t.Errorf("wiki/Port-Registry.md does not have ports.%s, %s", vs.Names[i].Name, lit.Value)
				}
			}
		}
		return false
	})
	if seen == 0 {
		t.Fatal("no port constant found in pkg/ports/ports.go")
	}
}

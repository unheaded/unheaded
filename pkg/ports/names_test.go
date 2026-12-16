// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ports

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"testing"
)

// portConstants reads ports.go itself, so a constant added there without a
// name is found here.
func portConstants(t *testing.T) map[string]int {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "ports.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			for i, n := range v.Names {
				if !n.IsExported() || i >= len(v.Values) {
					continue
				}
				lit, ok := v.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.INT {
					continue
				}
				p, err := strconv.Atoi(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out[n.Name] = p
			}
		}
	}
	return out
}

func TestEveryPortHasAName(t *testing.T) {
	consts := portConstants(t)
	if len(consts) < 50 {
		t.Fatalf("only %d constants read from ports.go", len(consts))
	}
	valid := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	for c, p := range consts {
		if c == "CustomerStart" || c == "CustomerEnd" {
			continue // the ends of a range, not services
		}
		if !valid.MatchString(Name(p)) {
			t.Errorf("%s (%d) is named %q", c, p, Name(p))
		}
	}
	byName := map[string]int{}
	for p, n := range names {
		if other, twice := byName[n]; twice {
			t.Errorf("%q is the name of both %d and %d", n, p, other)
		}
		byName[n] = p
	}
}

func TestName(t *testing.T) {
	for p, want := range map[int]string{19000: "timeguru", 19020: "unheaded-auth", 22: "ssh", 5432: "postgres", 1: "", 0: "", -1: "", 70000: "", CustomerStart: ""} {
		if got := Name(p); got != want {
			t.Errorf("Name(%d) = %q, want %q", p, got, want)
		}
	}
}

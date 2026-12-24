// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// source is a file of the program.
type sourceFile struct {
	path    string
	parsed  *ast.File
	imports []string
}

// programFiles are the app's own files, tests left out. What the packages it
// imports hold is theirs: pkg/metrics links os/exec into every service.
func programFiles(t *testing.T) []sourceFile {
	t.Helper()
	var files []sourceFile
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		f := sourceFile{path: path, parsed: parsed}
		for _, i := range parsed.Imports {
			name, err := strconv.Unquote(i.Path.Value)
			if err != nil {
				return err
			}
			f.imports = append(f.imports, name)
		}
		files = append(files, f)
		return nil
	})
	if err != nil || len(files) < 20 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	return files
}

// words are the string literals of a file.
func words(f *ast.File) []string {
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
			if s, err := strconv.Unquote(l.Value); err == nil {
				out = append(out, s)
			}
		}
		return true
	})
	return out
}

// TestTheAppListensOnOneSocket (gate G12): net.ListenUnix in internal/listen,
// once, and no other way to listen in any file. The unit denies every bind as
// well.
func TestTheAppListensOnOneSocket(t *testing.T) {
	var found []string
	for _, f := range programFiles(t) {
		ast.Inspect(f.parsed, func(n ast.Node) bool {
			s, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, _ := s.X.(*ast.Ident)
			switch name := s.Sel.Name; {
			case strings.HasPrefix(name, "ListenAndServe"), strings.HasPrefix(name, "Listen") && pkg != nil && slices.Contains([]string{"net", "tls", "syscall", "unix"}, pkg.Name),
				name == "Bind" && pkg != nil && pkg.Name != "listen", name == "ListenConfig", name == "ServeTLS", name == "FileListener":
				found = append(found, f.path+": "+name)
			}
			return true
		})
	}
	if !slices.Equal(found, []string{"internal/listen/listen.go: ListenUnix"}) {
		t.Errorf("listens with %q", found)
	}
}

// TestNothingAsksTheModelForACompletion (gate G5): an answer comes through
// zhen-agentd. llama-server is asked whether it is up and what it has loaded.
func TestNothingAsksTheModelForACompletion(t *testing.T) {
	for _, f := range programFiles(t) {
		if slices.Contains(f.imports, "unheaded/pkg/localllm") {
			t.Errorf("%s imports pkg/localllm", f.path)
		}
		for _, w := range words(f.parsed) {
			if strings.Contains(strings.ToLower(w), "completion") {
				t.Errorf("%s names %q", f.path, w)
			}
		}
	}
}

// TestTheAppHoldsNoModel: the memory match is a statement in the Well. Every
// module the app's files import is on this list, and none of them embeds a
// text or loads a model.
func TestTheAppHoldsNoModel(t *testing.T) {
	modules := []string{"github.com/google/uuid", "github.com/lib/pq", "github.com/rs/zerolog", "gopkg.in/yaml.v3"}
	packages := []string{"cmdline", "database", "httputil", "markdown", "ports", "tls", "vorclient", "vorquery", "zhencapture", "zhenmemory", "zhenrag"}
	used := map[string]bool{}
	for _, f := range programFiles(t) {
		for _, name := range f.imports {
			own, ours := strings.CutPrefix(name, "unheaded/pkg/")
			switch first, _, _ := strings.Cut(name, "/"); {
			case strings.HasPrefix(name, "unheaded/cmd/zhen-app/internal/"), !ours && !strings.Contains(first, ".") && first != "unheaded":
			case ours && slices.Contains(packages, own), slices.Contains(modules, name):
				used[name] = true
			default:
				t.Errorf("%s imports %s", f.path, name)
			}
		}
		for _, w := range words(f.parsed) {
			if strings.Contains(strings.ToLower(w), "embedding") {
				t.Errorf("%s names %q", f.path, w)
			}
		}
	}
	if len(used) != len(modules)+len(packages) {
		t.Errorf("the list names packages the app does not use; it uses %v", used)
	}
}

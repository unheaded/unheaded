// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestFilesListsNoDirectory(t *testing.T) {
	h := Files(http.FS(fstest.MapFS{
		"index.html": {Data: []byte("home")}, "js/app.js": {Data: []byte("script")}, "js/NOTES.md": {Data: []byte("notes")},
		"help/index.html": {Data: []byte("help")}, "js/deep/x.js": {Data: []byte("x")},
	}))
	for path, want := range map[string]struct {
		code int
		body string
	}{
		"/": {200, "home"}, "/js/app.js": {200, "script"}, "/help/": {200, "help"}, "/js/deep/x.js": {200, "x"},
		"/js/": {404, ""}, "/js": {404, ""}, "/js/deep/": {404, ""}, "/none.js": {404, ""}, "/help": {301, ""}, "/../js/": {404, ""},
	} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.URL.Path = path
		h.ServeHTTP(rec, r)
		if rec.Code != want.code || !strings.HasPrefix(rec.Body.String(), want.body) || strings.Contains(rec.Body.String(), "NOTES") {
			t.Errorf("%s: %d %q, want %d %q", path, rec.Code, rec.Body, want.code, want.body)
		}
	}
}

// TestNoBareFileServer holds every program to Files (ADR-165). Tyrin's page
// is routed file by file and needs no such care.
func TestNoBareFileServer(t *testing.T) {
	root, files := filepath.Join("..", ".."), 0
	fset := token.NewFileSet()
	for _, dir := range []string{"cmd", "services", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			files++
			rel, _ := filepath.Rel(root, path)
			if rel == filepath.Join("pkg", "httputil", "files.go") || rel == filepath.Join("cmd", "tyrin", "internal", "verdict", "server.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return nil // the build judges it
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if s, ok := n.(*ast.SelectorExpr); ok && (s.Sel.Name == "FileServer" || s.Sel.Name == "FileServerFS") {
					if x, ok := s.X.(*ast.Ident); ok && x.Name == "http" {
						t.Errorf("%s: http.%s lists directories; use httputil.Files", fset.Position(s.Pos()), s.Sel.Name)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 500 {
		t.Fatalf("walked %d files; the tree was not found", files)
	}
}

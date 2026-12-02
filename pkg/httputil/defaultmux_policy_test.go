// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoServiceUsesTheDefaultMux: this package links net/http/pprof, whose
// init registers /debug/pprof on http.DefaultServeMux, so any server that
// serves the default mux serves heap, goroutine and CPU profiles to whoever
// reaches it (Kingdom audit 2026-12-02, KA-03: huginn did, on east's link
// and the overlay). First-party code registers on a mux of its own and
// never serves the default one: no http.Handle, http.HandleFunc,
// http.ListenAndServe(addr, nil), http.Serve(l, nil), or http.Server with
// Handler: nil.
func TestNoServiceUsesTheDefaultMux(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	files := 0
	for _, dir := range []string{"cmd", "services", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				switch d.Name() {
				case "node_modules", "vendor", "testdata":
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return nil // the build judges it
			}
			files++
			checkDefaultMux(t, fset, f)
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

func checkDefaultMux(t *testing.T, fset *token.FileSet, f *ast.File) {
	t.Helper()
	httpName := ""
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == "net/http" {
			httpName = "http"
			if imp.Name != nil {
				httpName = imp.Name.Name
			}
		}
	}
	if httpName == "" || httpName == "_" {
		return
	}
	isHTTP := func(e ast.Expr, name string) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != name {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && id.Name == httpName
	}
	isNil := func(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Name == "nil" }
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			switch {
			case isHTTP(n.Fun, "Handle"), isHTTP(n.Fun, "HandleFunc"):
				t.Errorf("%s: registers on http.DefaultServeMux; use a mux of its own", fset.Position(n.Pos()))
			case (isHTTP(n.Fun, "ListenAndServe") || isHTTP(n.Fun, "Serve")) && len(n.Args) == 2 && isNil(n.Args[1]),
				(isHTTP(n.Fun, "ListenAndServeTLS") || isHTTP(n.Fun, "ServeTLS")) && len(n.Args) == 4 && isNil(n.Args[3]):
				t.Errorf("%s: serves http.DefaultServeMux, where net/http/pprof is", fset.Position(n.Pos()))
			}
		case *ast.CompositeLit:
			if !isHTTP(n.Type, "Server") {
				return true
			}
			for _, el := range n.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Handler" && isNil(kv.Value) {
						t.Errorf("%s: an http.Server with Handler: nil serves http.DefaultServeMux", fset.Position(n.Pos()))
					}
				}
			}
		}
		return true
	})
}

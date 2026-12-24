// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package runbooks lists the runbooks of a project. A name is looked up in
// the list; it is never made part of a path or of a pattern.
package runbooks

import (
	"cmp"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// Runbook is one file of the tree.
type Runbook struct {
	// Path is where it is under the tree, without ".yaml".
	Path string
	// Category is the first directory of Path, or "".
	Category string
	// Name is the file's, without ".yaml".
	Name string
}

// List is every runbook under dir, in the order of their paths. A link that
// leads out of the tree is not one, and neither is a dot file. dir "" is no
// tree and no runbooks.
func List(dir string) ([]Runbook, error) {
	if dir == "" {
		return nil, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var out []Runbook
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case path != "." && strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.IsDir() || !strings.HasSuffix(path, ".yaml"):
			return nil
		}
		// A root follows no link out of itself.
		if info, err := root.Stat(path); err != nil || !info.Mode().IsRegular() {
			return nil
		}
		r := Runbook{Path: strings.TrimSuffix(path, ".yaml")}
		r.Name = r.Path[strings.LastIndexByte(r.Path, '/')+1:]
		if category, _, ok := strings.Cut(r.Path, "/"); ok {
			r.Category = category
		}
		out = append(out, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Runbook) int { return cmp.Compare(a.Path, b.Path) })
	return out, nil
}

// Find is the first runbook of the list with exactly that name.
func Find(list []Runbook, name string) (Runbook, bool) {
	i := slices.IndexFunc(list, func(r Runbook) bool { return r.Name == name })
	if i < 0 {
		return Runbook{}, false
	}
	return list[i], true
}

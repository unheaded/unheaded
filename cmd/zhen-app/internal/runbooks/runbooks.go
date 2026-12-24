// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package runbooks lists the runbooks of a project. A runbook has one name, its
// path under runbooks/, as zhen-agentd and the schedule name it; what the file
// calls itself is shown and never looked up. A name is looked up in the list;
// it is never made part of a path or of a pattern.
package runbooks

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// maxBytes is the most of one file that is read. The longest runbook of the
// repository is a small part of it.
const maxBytes = 1 << 20

// Runbook is one file of the tree.
type Runbook struct {
	// Path is where it is under the tree, without ".yaml": its name.
	Path string
	// Category is the first directory of Path, or "".
	Category string
}

// file is the last element of the path.
func (r Runbook) file() string { return r.Path[strings.LastIndexByte(r.Path, '/')+1:] }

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

// ErrUnknown: no runbook of the list has the name.
var ErrUnknown = errors.New("no such runbook")

// Find is the runbook of exactly that name. The last element alone will do, for
// that is what the page asks for, as long as one file has it: another error
// than ErrUnknown says which have.
func Find(list []Runbook, name string) (Runbook, error) {
	is := Runbook.file
	if strings.Contains(name, "/") {
		is = func(r Runbook) string { return r.Path }
	}
	var found []Runbook
	var paths []string
	for _, r := range list {
		if is(r) == name {
			found, paths = append(found, r), append(paths, r.Path)
		}
	}
	switch len(found) {
	case 0:
		return Runbook{}, ErrUnknown
	case 1:
		return found[0], nil
	}
	return Runbook{}, fmt.Errorf("more than one runbook is called %s: %s", name, strings.Join(paths, ", "))
}

// Read is the text of one runbook of the list. Like List it follows no link
// out of dir, whatever stands there by now.
func Read(dir string, r Runbook) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(r.Path + ".yaml")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBytes {
		return nil, fmt.Errorf("%s.yaml is over %d bytes", r.Path, maxBytes)
	}
	return b, nil
}

// Metadata is what a runbook says of itself. A field it leaves out is "".
type Metadata struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Risk        string `yaml:"risk"`
	Duration    string `yaml:"estimated_duration"`
}

// OtherName is what r calls itself, or "" when that is its own name.
func (m Metadata) OtherName(r Runbook) string {
	if m.Name == r.Path || m.Name == r.file() {
		return ""
	}
	return m.Name
}

// Describe reads a runbook's metadata.
func Describe(text []byte) (Metadata, error) {
	var doc struct {
		Metadata Metadata `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return Metadata{}, err
	}
	return doc.Metadata, nil
}

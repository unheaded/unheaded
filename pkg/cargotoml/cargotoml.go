// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package cargotoml reads the two Cargo files the Kingdom's tools need, with
// no TOML library: the dependency tables of a Cargo.toml and the packages of
// a Cargo.lock. It reads a subset of TOML and reports what it cannot read.
// It moved here from cmd/tyrin's collector so crypto-inventory and the
// threat-feed inventory share it (2026-12-07: BurntSushi/toml's verdict is
// cut, Tyrin).
package cargotoml

import (
	"fmt"
	"slices"
	"strings"
)

// Dep is one dependency of one table.
type Dep struct {
	Name      string // the key; the crate is Package when set
	Package   string // package = "...", a rename
	Version   string
	Git       string
	Path      string // a path dependency: the tree's own code
	Workspace bool   // name.workspace = true
	Optional  bool
	// DefaultFeatures is false only for default-features = false.
	DefaultFeatures bool
	Features        []string
	// Table is dependencies, dev-dependencies, build-dependencies or
	// workspace.dependencies; Target is the cfg of [target.X.<table>].
	Table  string
	Target string
	Line   int
}

// Crate is the crate's name: Package when the key renames it.
func (d Dep) Crate() string {
	if d.Package != "" {
		return d.Package
	}
	return d.Name
}

// Warning is a line Dependencies could not read.
type Warning struct {
	Line int
	Msg  string
}

// Lines splits a file for Dependencies.
func Lines(data []byte) []string {
	s := strings.ReplaceAll(strings.TrimPrefix(string(data), "\xef\xbb\xbf"), "\r\n", "\n")
	return strings.Split(s, "\n")
}

var tables = map[string]bool{
	"dependencies":       true,
	"dev-dependencies":   true,
	"build-dependencies": true,
}

// Dependencies reads the dependency tables of a Cargo.toml with a minimal
// TOML subset: [dependencies], [dev-dependencies], [build-dependencies],
// [workspace.dependencies], [target.X.<table>], and [<table>.<name>].
// Values may be a string, an inline table, or dotted keys
// (name.workspace = true). lines[i] is line i+1; a caller that drops a line
// (too long, not UTF-8) passes it as "" so the numbering holds. What it
// cannot read is a Warning, never a guess. Path dependencies are returned
// too, with Path set: whether they count is the caller's choice.
func Dependencies(lines []string) ([]Dep, []Warning) {
	var (
		out     []Dep
		warns   []Warning
		inTable bool   // current table holds dependencies
		single  string // [<table>.<name>]: the crate name
		table   string
		target  string
		header  []string // the current table's keys
		deps    map[string]*Dep
		order   []string
		skipArr int    // open '[' depth of a multi-line array being skipped
		skipStr string // closing delimiter of a multi-line string being skipped
		pend    *pendingKV
	)
	warn := func(n int, format string, a ...any) {
		warns = append(warns, Warning{Line: n, Msg: fmt.Sprintf(format, a...)})
	}
	flush := func() {
		for _, k := range order {
			out = append(out, *deps[k])
		}
		deps, order = map[string]*Dep{}, nil
	}
	get := func(name string, n int) *Dep {
		d := deps[name]
		if d == nil {
			d = &Dep{Name: name, Table: table, Target: target, DefaultFeatures: true, Line: n}
			deps[name] = d
			order = append(order, name)
		}
		return d
	}
	deps = map[string]*Dep{}
	for i, text := range lines {
		n := i + 1
		if pend != nil {
			t := strings.TrimSpace(stripTOMLComment(text))
			pend.val += " " + t
			pend.depth += nestDelta(t)
			if len(pend.val) > maxPendingBytes {
				warn(pend.line, "multi-line value too long")
				pend = nil
				continue
			}
			if pend.depth > 0 {
				continue
			}
			text, n = pend.key+" = "+pend.val, pend.line
			pend = nil
		} else if skipStr != "" {
			if strings.Contains(text, skipStr) {
				skipStr = ""
			}
			continue
		}
		if skipArr > 0 {
			skipArr += bracketDelta(text)
			continue
		}
		text = strings.TrimSpace(stripTOMLComment(text))
		if text == "" {
			continue
		}
		if strings.HasPrefix(text, "[") {
			flush()
			inTable, single, table, target, header = false, "", "", "", nil
			if strings.HasPrefix(text, "[[") {
				continue
			}
			keys, ok := parseTOMLKey(strings.TrimSuffix(strings.TrimPrefix(text, "["), "]"))
			if !ok || !strings.HasSuffix(text, "]") {
				warn(n, "unparsed table header")
				continue
			}
			header = keys
			inTable, single, table, target = cargoTable(keys)
			if single != "" {
				get(single, n)
			}
			continue
		}
		if !inTable {
			// Skip multi-line values outside dependency tables too.
			if k, v, ok := strings.Cut(text, "="); ok && k != "" {
				skipArr, skipStr = multiline(strings.TrimSpace(v))
				// dependencies = { ... } and dependencies.x = "1" are legal
				// TOML that this reader does not follow.
				if keys, ok := parseTOMLKey(k); ok {
					if in, _, _, _ := cargoTable(slices.Concat(header, keys)); in {
						warn(n, "dependencies written as a key, not as a table: not read")
					}
				}
			}
			continue
		}
		k, v, ok := cutTOMLKV(text)
		if !ok {
			warn(n, "unparsed line in dependency table")
			continue
		}
		keys, ok := parseTOMLKey(k)
		if !ok || len(keys) == 0 {
			warn(n, "unparsed key")
			continue
		}
		if _, str := multiline(v); str != "" {
			skipStr = str
			continue
		}
		if d := nestDelta(v); d > 0 {
			pend = &pendingKV{key: k, val: v, depth: d, line: n}
			continue
		}
		var d *Dep
		if single != "" {
			d = deps[single]
		} else {
			d = get(keys[0], n)
			keys = keys[1:]
		}
		if len(keys) == 0 {
			// name = "1" or name = { ... }
			if strings.HasPrefix(v, "{") {
				kv, ok := parseInlineTable(v)
				if !ok {
					warn(n, "unparsed inline table for %q", d.Name)
					continue
				}
				for ik, iv := range kv {
					d.set(ik, iv)
				}
			} else if sv, ok := parseTOMLString(v); ok {
				d.Version = sv
			} else {
				warn(n, "unparsed value for %q", d.Name)
			}
			continue
		}
		if len(keys) == 1 {
			if sv, ok := parseTOMLString(v); ok {
				d.set(keys[0], sv)
			} else {
				d.set(keys[0], v)
			}
		}
	}
	if pend != nil {
		warn(pend.line, "value not closed before the end of the file")
	}
	flush()
	return out, warns
}

// pendingKV is a dependency value that spans lines, such as an inline
// table holding a multi-line array.
type pendingKV struct {
	key, val string
	depth    int
	line     int
}

const maxPendingBytes = 64 << 10

func (d *Dep) set(k, v string) {
	switch k {
	case "version":
		d.Version = v
	case "package":
		d.Package = v
	case "git":
		d.Git = v
	case "path":
		d.Path = v
	case "workspace":
		d.Workspace = v == "true"
	case "optional":
		d.Optional = v == "true"
	case "default-features", "default_features":
		d.DefaultFeatures = v != "false"
	case "features":
		d.Features = parseStringArray(v)
	}
}

// parseStringArray reads ["a", 'b'] on one line; anything else is nil.
func parseStringArray(v string) []string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		return nil
	}
	var out []string
	for _, part := range splitTopLevel(v[1 : len(v)-1]) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		s, ok := parseTOMLString(part)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}

// cargoTable classifies a header. single is set for [<table>.<name>].
func cargoTable(keys []string) (inTable bool, single, table, target string) {
	if len(keys) >= 3 && keys[0] == "target" {
		target, keys = keys[1], keys[2:]
	}
	if len(keys) >= 2 && keys[0] == "workspace" && keys[1] == "dependencies" {
		switch len(keys) {
		case 2:
			return true, "", "workspace.dependencies", target
		case 3:
			return true, keys[2], "workspace.dependencies", target
		}
		return false, "", "", ""
	}
	if len(keys) == 0 || !tables[keys[0]] {
		return false, "", "", ""
	}
	switch len(keys) {
	case 1:
		return true, "", keys[0], target
	case 2:
		return true, keys[1], keys[0], target
	}
	return false, "", "", ""
}

// stripTOMLComment removes a trailing # comment outside strings.
func stripTOMLComment(t string) string {
	var q byte
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case q == '"' && c == '\\':
			i++
		case q != 0 && c == q:
			q = 0
		case q == 0 && (c == '"' || c == '\''):
			q = c
		case q == 0 && c == '#':
			return t[:i]
		}
	}
	return t
}

// parseTOMLKey splits a dotted key; parts may be bare or quoted.
func parseTOMLKey(k string) ([]string, bool) {
	var out []string
	k = strings.TrimSpace(k)
	for k != "" {
		var part string
		switch k[0] {
		case '"', '\'':
			end := strings.IndexByte(k[1:], k[0])
			if end < 0 {
				return nil, false
			}
			part, k = k[1:1+end], k[2+end:]
		default:
			end := strings.IndexAny(k, ". \t")
			if end < 0 {
				end = len(k)
			}
			part, k = k[:end], k[end:]
			for i := 0; i < len(part); i++ {
				c := part[i]
				if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
					return nil, false
				}
			}
		}
		if part == "" {
			return nil, false
		}
		out = append(out, part)
		k = strings.TrimSpace(k)
		if k == "" {
			break
		}
		if k[0] != '.' {
			return nil, false
		}
		k = strings.TrimSpace(k[1:])
		if k == "" {
			return nil, false
		}
	}
	return out, len(out) > 0
}

// cutTOMLKV splits "key = value" at the first '=' outside quotes.
func cutTOMLKV(t string) (string, string, bool) {
	var q byte
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case q != 0 && c == q:
			q = 0
		case q == 0 && (c == '"' || c == '\''):
			q = c
		case q == 0 && c == '=':
			return strings.TrimSpace(t[:i]), strings.TrimSpace(t[i+1:]), true
		}
	}
	return "", "", false
}

// parseTOMLString decodes a single-line basic or literal string.
func parseTOMLString(v string) (string, bool) {
	if len(v) < 2 {
		return "", false
	}
	switch v[0] {
	case '\'':
		if v[len(v)-1] == '\'' && !strings.Contains(v[1:len(v)-1], "'") {
			return v[1 : len(v)-1], true
		}
	case '"':
		var b strings.Builder
		for i := 1; i < len(v); i++ {
			c := v[i]
			if c == '\\' && i+1 < len(v) {
				i++
				switch v[i] {
				case '"', '\\':
					b.WriteByte(v[i])
				case 'n', 't', 'r':
					b.WriteByte(' ')
				default:
					return "", false
				}
				continue
			}
			if c == '"' {
				return b.String(), i == len(v)-1
			}
			b.WriteByte(c)
		}
	}
	return "", false
}

// parseInlineTable reads { k = "v", k2 = true, k3 = [...] }. Strings come
// back decoded, arrays and bare scalars as written; nested tables are
// skipped.
func parseInlineTable(v string) (map[string]string, bool) {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "{") || !strings.HasSuffix(v, "}") {
		return nil, false
	}
	body := v[1 : len(v)-1]
	out := map[string]string{}
	for _, part := range splitTopLevel(body) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, val, ok := cutTOMLKV(part)
		if !ok {
			return nil, false
		}
		keys, ok := parseTOMLKey(k)
		if !ok {
			return nil, false
		}
		key := strings.Join(keys, ".")
		switch {
		case strings.HasPrefix(val, "{"):
		case strings.HasPrefix(val, "\"") || strings.HasPrefix(val, "'"):
			sv, ok := parseTOMLString(val)
			if !ok {
				return nil, false
			}
			out[key] = sv
		default:
			out[key] = val
		}
	}
	return out, true
}

// splitTopLevel splits on commas outside quotes, brackets and braces.
func splitTopLevel(s string) []string {
	var out []string
	var q byte
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q == '"' && c == '\\':
			i++
		case q != 0:
			if c == q {
				q = 0
			}
		case c == '"' || c == '\'':
			q = c
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth--
		case c == ',' && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// bracketDelta counts '[' minus ']' outside quotes and comments.
func bracketDelta(t string) int { return delta(t, "[", "]") }

// nestDelta counts openers minus closers of both [] and {}.
func nestDelta(t string) int { return delta(t, "[{", "]}") }

func delta(t, open, close string) int {
	t = stripTOMLComment(t)
	var q byte
	d := 0
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case q == '"' && c == '\\':
			i++
		case q != 0:
			if c == q {
				q = 0
			}
		case c == '"' || c == '\'':
			q = c
		case strings.IndexByte(open, c) >= 0:
			d++
		case strings.IndexByte(close, c) >= 0:
			d--
		}
	}
	return d
}

// multiline reports whether value v opens an array or string that
// continues on later lines.
func multiline(v string) (arrDepth int, strEnd string) {
	for _, delim := range []string{`"""`, `'''`} {
		if strings.HasPrefix(v, delim) && !strings.Contains(v[3:], delim) {
			return 0, delim
		}
	}
	if strings.HasPrefix(v, "[") {
		if d := bracketDelta(v); d > 0 {
			return d, ""
		}
	}
	return 0, ""
}

// Package is one [[package]] of a Cargo.lock.
type Package struct {
	Name, Version string
	// Source is "registry+...", "git+..." or empty for the tree's own crates.
	Source string
}

// Lock reads the packages of a Cargo.lock. The file is written by cargo, one
// key to a line, so only [[package]] headers and their name, version and
// source lines are read.
func Lock(lines []string) []Package {
	var out []Package
	var p Package
	in := false
	flush := func() {
		if in && p.Name != "" && p.Version != "" {
			out = append(out, p)
		}
		p, in = Package{}, false
	}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			flush()
			in = l == "[[package]]"
			continue
		}
		if !in {
			continue
		}
		k, v, ok := cutTOMLKV(l)
		if !ok {
			continue
		}
		s, ok := parseTOMLString(v)
		if !ok {
			continue
		}
		switch k {
		case "name":
			p.Name = s
		case "version":
			p.Version = s
		case "source":
			p.Source = s
		}
	}
	flush()
	return out
}

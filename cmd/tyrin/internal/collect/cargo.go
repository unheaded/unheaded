// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"strings"
)

// cargoDep accumulates the keys of one dependency within one table.
type cargoDep struct {
	name, version, pkg, git, path string
	workspace                     bool
	line                          int
}

// cargoScopes maps a dependency table name to the Finding scope.
var cargoScopes = map[string]string{
	"dependencies":       "",
	"dev-dependencies":   "dev",
	"build-dependencies": "build",
}

// parseCargo reads dependency tables from a Cargo.toml using a minimal
// TOML subset: [dependencies], [dev-dependencies], [build-dependencies],
// [workspace.dependencies], [target.X.<table>], and [<table>.<name>].
// Values may be a string, an inline table, or dotted keys
// (name.workspace = true). Path dependencies are our own code and skipped.
func (s *scanner) parseCargo(p string, lines []line) {
	var (
		inTable bool   // current table holds dependencies
		single  string // [<table>.<name>]: the crate name
		scope   string
		deps    map[string]*cargoDep
		order   []string
		skipArr int    // open '[' depth of a multi-line array being skipped
		skipStr string // closing delimiter of a multi-line string being skipped
		pend    *pendingKV
	)
	flush := func() {
		for _, k := range order {
			s.emitCargo(p, scope, deps[k])
		}
		deps, order = map[string]*cargoDep{}, nil
	}
	get := func(name string, n int) *cargoDep {
		d := deps[name]
		if d == nil {
			d = &cargoDep{name: name, line: n}
			deps[name] = d
			order = append(order, name)
		}
		return d
	}
	deps = map[string]*cargoDep{}
	for _, l := range lines {
		text := l.text
		if pend != nil {
			t := strings.TrimSpace(stripTOMLComment(text))
			pend.val += " " + t
			pend.depth += nestDelta(t)
			if len(pend.val) > maxPendingBytes {
				s.warn(p, pend.line, "multi-line value too long")
				pend = nil
				continue
			}
			if pend.depth > 0 {
				continue
			}
			text, l.n = pend.key+" = "+pend.val, pend.line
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
			inTable, single, scope = false, "", ""
			if strings.HasPrefix(text, "[[") {
				continue
			}
			keys, ok := parseTOMLKey(strings.TrimSuffix(strings.TrimPrefix(text, "["), "]"))
			if !ok || !strings.HasSuffix(text, "]") {
				s.warn(p, l.n, "unparsed table header")
				continue
			}
			inTable, single, scope = cargoTable(keys)
			if single != "" {
				get(single, l.n)
			}
			continue
		}
		if !inTable {
			// Skip multi-line values outside dependency tables too.
			if k, v, ok := strings.Cut(text, "="); ok && k != "" {
				skipArr, skipStr = multiline(strings.TrimSpace(v))
			}
			continue
		}
		k, v, ok := cutTOMLKV(text)
		if !ok {
			s.warn(p, l.n, "unparsed line in dependency table")
			continue
		}
		keys, ok := parseTOMLKey(k)
		if !ok || len(keys) == 0 {
			s.warn(p, l.n, "unparsed key")
			continue
		}
		if _, str := multiline(v); str != "" {
			skipStr = str
			continue
		}
		if d := nestDelta(v); d > 0 {
			pend = &pendingKV{key: k, val: v, depth: d, line: l.n}
			continue
		}
		var d *cargoDep
		if single != "" {
			d = deps[single]
		} else {
			d = get(keys[0], l.n)
			keys = keys[1:]
		}
		if len(keys) == 0 {
			// name = "1" or name = { ... }
			if strings.HasPrefix(v, "{") {
				kv, ok := parseInlineTable(v)
				if !ok {
					s.warn(p, l.n, "unparsed inline table for %q", d.name)
					continue
				}
				for ik, iv := range kv {
					d.set(ik, iv)
				}
			} else if sv, ok := parseTOMLString(v); ok {
				d.version = sv
			} else {
				s.warn(p, l.n, "unparsed value for %q", d.name)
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
	flush()
}

// pendingKV is a dependency value that spans lines, such as an inline
// table holding a multi-line array.
type pendingKV struct {
	key, val string
	depth    int
	line     int
}

const maxPendingBytes = 64 << 10

func (d *cargoDep) set(k, v string) {
	switch k {
	case "version":
		d.version = v
	case "package":
		d.pkg = v
	case "git":
		d.git = v
	case "path":
		d.path = v
	case "workspace":
		d.workspace = v == "true"
	}
}

func (s *scanner) emitCargo(p, scope string, d *cargoDep) {
	if d == nil || d.path != "" {
		return
	}
	name := d.name
	if d.pkg != "" {
		name = d.pkg
	}
	ver := d.version
	switch {
	case d.workspace:
		ver = "workspace"
	case ver == "" && d.git != "":
		ver = "git+" + d.git
	}
	s.add(Finding{Ecosystem: EcoRust, Name: name, Version: ver, Path: p, Line: d.line, Scope: scope})
}

// cargoTable classifies a header. single is set for [<table>.<name>].
func cargoTable(keys []string) (inTable bool, single, scope string) {
	if len(keys) >= 3 && keys[0] == "target" {
		keys = keys[2:]
	}
	if len(keys) >= 2 && keys[0] == "workspace" && keys[1] == "dependencies" {
		switch len(keys) {
		case 2:
			return true, "", "workspace"
		case 3:
			return true, keys[2], "workspace"
		}
		return false, "", ""
	}
	if len(keys) == 0 {
		return false, "", ""
	}
	sc, ok := cargoScopes[keys[0]]
	if !ok {
		return false, "", ""
	}
	switch len(keys) {
	case 1:
		return true, "", sc
	case 2:
		return true, keys[1], sc
	}
	return false, "", ""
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

// parseInlineTable reads { k = "v", k2 = true, k3 = [...] }. Only string
// and bare scalar values are returned; arrays and nested tables are skipped.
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
		case strings.HasPrefix(val, "[") || strings.HasPrefix(val, "{"):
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

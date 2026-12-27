// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"path"
	"strings"
)

// parseGoMod reads require and replace directives. The module a replace
// brings in is a dependency like a required one. Requires marked
// "// indirect" are skipped. Requires of modules declared inside the tree,
// or replaced by a local path inside the root, are dropped in result().
func (s *scanner) parseGoMod(p string, lines []line) {
	dir := path.Dir(p)
	block := "" // directive name while inside "verb ( ... )"
	for _, l := range lines {
		text := strings.TrimSpace(l.text)
		comment := ""
		if i := strings.Index(text, "//"); i >= 0 {
			comment = strings.TrimSpace(text[i+2:])
			text = strings.TrimSpace(text[:i])
		}
		if text == "" {
			continue
		}
		if block != "" {
			if text == ")" {
				block = ""
				continue
			}
			s.goDirective(p, dir, l.n, block, text, comment)
			continue
		}
		// "require(" and a tab are as good to the go command as "require (".
		verb, rest := text, ""
		if i := strings.IndexAny(text, " \t("); i >= 0 {
			verb, rest = text[:i], strings.TrimSpace(text[i:])
		}
		if rest == "(" {
			block = verb
			continue
		}
		s.goDirective(p, dir, l.n, verb, rest, comment)
	}
}

func (s *scanner) goDirective(p, dir string, n int, verb, args, comment string) {
	f := strings.Fields(args)
	for i := range f {
		f[i] = unquoteGo(f[i])
	}
	switch verb {
	case "module":
		if len(f) == 1 {
			s.modules[f[0]] = true
		}
	case "require":
		if len(f) != 2 {
			s.warn(p, n, "malformed require")
			return
		}
		if isIndirect(comment) {
			return
		}
		s.add(Finding{Ecosystem: EcoGo, Name: f[0], Version: f[1], Path: p, Line: n})
	case "replace":
		arrow := -1
		for i, t := range f {
			if t == "=>" {
				arrow = i
			}
		}
		if arrow < 1 || arrow > 2 || len(f)-arrow-1 < 1 || len(f)-arrow-1 > 2 {
			s.warn(p, n, "malformed replace")
			return
		}
		rp := Replace{Path: p, Line: n, Old: f[0], New: f[arrow+1]}
		if arrow == 2 {
			rp.OldVersion = f[1]
		}
		if len(f)-arrow-1 == 2 {
			rp.NewVersion = f[arrow+2]
		}
		if rp.NewVersion == "" && isLocalPath(rp.New) {
			rp.Local = true
			rp.OutsideRoot = escapesRoot(dir, rp.New)
			if !rp.OutsideRoot {
				if s.goLocal[p] == nil {
					s.goLocal[p] = map[string]bool{}
				}
				s.goLocal[p][rp.Old] = true
			}
		}
		if !safeName(rp.Old) || !safeName(rp.New) {
			s.warn(p, n, "unsafe replace skipped")
			return
		}
		s.replaces = append(s.replaces, rp)
		if !rp.Local && rp.New != rp.Old { // the module the build really takes needs a verdict too
			s.add(Finding{Ecosystem: EcoGo, Name: rp.New, Version: rp.NewVersion, Path: p, Line: n, Scope: "replace"})
		}
	}
}

// goSkip reports whether a Go finding is our own code.
func (s *scanner) goSkip(f Finding) bool {
	return s.modules[f.Name] || s.goLocal[f.Path][f.Name]
}

func isIndirect(comment string) bool {
	for _, t := range strings.FieldsFunc(comment, func(r rune) bool { return r == ' ' || r == '\t' || r == ';' }) {
		if t == "indirect" {
			return true
		}
	}
	return false
}

func unquoteGo(t string) string {
	if len(t) >= 2 && (t[0] == '"' || t[0] == '`') && t[len(t)-1] == t[0] {
		return t[1 : len(t)-1]
	}
	return t
}

func isLocalPath(s string) bool {
	return s == "." || s == ".." || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") ||
		strings.HasPrefix(s, "/") || strings.HasPrefix(s, `.\`) || strings.HasPrefix(s, `..\`)
}

// escapesRoot reports whether rel, taken relative to dir (slash form,
// repo-relative), leaves the root. Absolute paths always do.
func escapesRoot(dir, rel string) bool {
	rel = strings.ReplaceAll(rel, `\`, "/")
	if strings.HasPrefix(rel, "/") {
		return true
	}
	j := path.Clean(path.Join(dir, rel))
	return j == ".." || strings.HasPrefix(j, "../")
}

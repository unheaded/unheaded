// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"slices"
	"strings"
)

// parseDockerfile reads the images a Dockerfile names: FROM, COPY --from and
// RUN --mount=...,from=, each also behind ONBUILD, and the one that reads the
// file (# syntax=). Stage aliases and scratch are skipped. A ${VAR} in the
// image name is resolved from ARG defaults; a ${VAR} in the tag is kept as
// literal text.
func (s *scanner) parseDockerfile(p string, lines []line) {
	args := map[string]string{}
	lookup := func(k string) (string, bool) {
		x, ok := args[k]
		return x, ok && x != ""
	}
	stages := map[string]bool{}
	from := func(n int, v, scope string) {
		if v = unquoteShell(v); v == "" {
			s.warn(p, n, "from= without image")
		} else if !isDigits(v) { // a number is one of the stages above
			s.imageRef(p, n, v, scope, stages, lookup)
		}
	}
	s.dockerDirectives(p, lines)
	for _, l := range dockerInstructions(lines) {
		f := strings.Fields(l.text)
		if len(f) > 1 && strings.EqualFold(f[0], "ONBUILD") {
			f = f[1:]
		}
		switch strings.ToUpper(f[0]) {
		case "ARG":
			for _, a := range f[1:] {
				k, v, ok := strings.Cut(a, "=")
				if _, seen := args[k]; !seen || ok {
					args[k] = unquoteShell(v)
				}
			}
		case "FROM":
			rest := f[1:]
			for len(rest) > 0 && strings.HasPrefix(rest[0], "--") {
				rest = rest[1:]
			}
			if len(rest) == 0 {
				s.warn(p, l.n, "FROM without image")
				continue
			}
			s.imageRef(p, l.n, rest[0], "from", stages, lookup)
			if len(rest) >= 3 && strings.EqualFold(rest[1], "AS") {
				stages[strings.ToLower(rest[2])] = true
			}
		case "COPY", "ADD", "RUN":
			for _, a := range f[1:] {
				if !strings.HasPrefix(a, "--") {
					break
				}
				flag, v, ok := strings.Cut(a, "=")
				switch flag {
				case "--from":
					from(l.n, v, "copy-from")
				case "--mount":
					if !ok {
						s.warn(p, l.n, "--mount without a value: not read")
					}
					for _, opt := range strings.Split(unquoteShell(v), ",") {
						if k, v, _ := strings.Cut(unquoteShell(opt), "="); strings.EqualFold(strings.TrimSpace(k), "from") {
							from(l.n, v, "mount-from")
						}
					}
				}
			}
		}
	}
}

// dockerDirectives reads the parser directives, comments "# name=value"
// above everything else: syntax names the image that reads the file.
func (s *scanner) dockerDirectives(p string, lines []line) {
	for _, l := range lines {
		c, ok := strings.CutPrefix(strings.TrimSpace(l.text), "#")
		if !ok {
			return
		}
		k, v, ok := strings.Cut(c, "=")
		if !ok {
			return
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "syntax":
			s.imageRef(p, l.n, strings.TrimSpace(v), "syntax", nil, noVars)
		case "escape":
			if strings.TrimSpace(v) != `\` {
				s.warn(p, l.n, "another escape character than \\: continued lines are not read")
			}
		}
	}
}

// dockerInstructions joins the lines of each instruction. As docker does, it
// drops comments and empty lines, those between continued lines too.
func dockerInstructions(in []line) []line {
	kept := make([]line, 0, len(in))
	for _, l := range in {
		if t := strings.TrimSpace(l.text); t != "" && !strings.HasPrefix(t, "#") {
			kept = append(kept, l)
		}
	}
	out := joinContinued(kept)
	return slices.DeleteFunc(out, func(l line) bool { return strings.TrimSpace(l.text) == "" })
}

// imageRef parses name[:tag][@digest] and records it.
func (s *scanner) imageRef(p string, n int, ref, scope string, stages map[string]bool, lookup func(string) (string, bool)) {
	ref = unquoteShell(ref)
	if stages[strings.ToLower(ref)] || strings.EqualFold(ref, "scratch") {
		return
	}
	name, tag, digest := splitImage(ref)
	if strings.Contains(name, "$") {
		resolved, ok := expandVars(ref, lookup)
		if !ok {
			s.warn(p, n, "image name with unresolved variable skipped")
			return
		}
		if stages[strings.ToLower(resolved)] || strings.EqualFold(resolved, "scratch") {
			return
		}
		name, tag, digest = splitImage(resolved)
		if strings.Contains(name, "$") {
			s.warn(p, n, "image name with unresolved variable skipped")
			return
		}
	}
	name = normalizeImage(name)
	s.add(Finding{Ecosystem: EcoContainer, Name: name, Version: tag, Path: p, Line: n,
		Scope: scope, Digest: digest, Pinned: digest != ""})
}

// splitImage splits an image reference. The tag is the text after the
// last ':' that follows the last '/', so registry ports are kept.
func splitImage(ref string) (name, tag, digest string) {
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		ref, digest = ref[:i], ref[i+1:]
	}
	slash, colon, depth := -1, -1, 0
	for i := 0; i < len(ref); i++ {
		switch {
		case ref[i] == '$' && i+1 < len(ref) && ref[i+1] == '{':
			depth++
			i++
		case ref[i] == '}' && depth > 0:
			depth--
		case depth > 0:
		case ref[i] == '/':
			slash, colon = i, -1
		case ref[i] == ':':
			colon = i
		}
	}
	if colon > slash {
		return ref[:colon], ref[colon+1:], digest
	}
	return ref, "", digest
}

// normalizeImage drops the implicit default registry and library/ prefix.
func normalizeImage(name string) string {
	for _, pre := range []string{"docker.io/library/", "index.docker.io/library/", "registry-1.docker.io/library/",
		"docker.io/", "index.docker.io/", "registry-1.docker.io/", "library/"} {
		if strings.HasPrefix(name, pre) && len(name) > len(pre) {
			return name[len(pre):]
		}
	}
	return name
}

// expandVars replaces $VAR, ${VAR}, ${VAR:-def} and ${VAR-def}. ok is
// false when a variable has no value and no default.
func expandVars(s string, lookup func(string) (string, bool)) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			b.WriteByte(s[i])
			continue
		}
		var name, def string
		hasDef := false
		if i+1 < len(s) && s[i+1] == '{' {
			end := strings.IndexByte(s[i:], '}')
			if end < 0 {
				return "", false
			}
			body := s[i+2 : i+end]
			i += end
			name = body
			for _, sep := range []string{":-", "-"} {
				if k, d, ok := strings.Cut(body, sep); ok {
					name, def, hasDef = k, d, true
					break
				}
			}
		} else {
			j := i + 1
			for j < len(s) && (s[j] == '_' || s[j] >= 'A' && s[j] <= 'Z' || s[j] >= 'a' && s[j] <= 'z' || s[j] >= '0' && s[j] <= '9') {
				j++
			}
			name = s[i+1 : j]
			i = j - 1
		}
		if v, ok := lookup(name); ok {
			b.WriteString(v)
		} else if hasDef {
			b.WriteString(def)
		} else {
			return "", false
		}
	}
	return b.String(), true
}

func unquoteShell(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

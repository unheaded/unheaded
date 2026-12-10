// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"strings"
)

// parseDockerfile reads FROM and COPY --from image references. Stage
// aliases and scratch are skipped. A ${VAR} in the image name is resolved
// from ARG defaults; a ${VAR} in the tag is kept as literal text.
func (s *scanner) parseDockerfile(p string, lines []line) {
	args := map[string]string{}
	stages := map[string]bool{}
	for _, l := range joinContinued(lines) {
		t := strings.TrimSpace(l.text)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		f := strings.Fields(t)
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
			ref := rest[0]
			s.imageRef(p, l.n, ref, "from", stages, func(v string) (string, bool) {
				x, ok := args[v]
				return x, ok && x != ""
			})
			if len(rest) >= 3 && strings.EqualFold(rest[1], "AS") {
				stages[strings.ToLower(rest[2])] = true
			}
		case "COPY", "ADD":
			for _, a := range f[1:] {
				if !strings.HasPrefix(a, "--") {
					break
				}
				if v, ok := strings.CutPrefix(a, "--from="); ok {
					if isDigits(v) {
						continue
					}
					s.imageRef(p, l.n, v, "copy-from", stages, func(k string) (string, bool) {
						x, ok := args[k]
						return x, ok && x != ""
					})
				}
			}
		}
	}
}

// parseCompose reads "image:" lines from a compose file.
func (s *scanner) parseCompose(p string, lines []line) {
	for _, l := range lines {
		t := strings.TrimSpace(l.text)
		t = strings.TrimSpace(strings.TrimPrefix(t, "- "))
		v, ok := strings.CutPrefix(t, "image:")
		if !ok {
			continue
		}
		v = strings.TrimSpace(stripYAMLComment(v))
		v = unquoteShell(v)
		if v == "" {
			continue
		}
		s.imageRef(p, l.n, v, "compose", nil, func(string) (string, bool) { return "", false })
	}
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

// stripYAMLComment drops a " #" comment from a scalar.
func stripYAMLComment(v string) string {
	if strings.HasPrefix(strings.TrimSpace(v), "#") {
		return ""
	}
	if i := strings.Index(v, " #"); i >= 0 {
		return v[:i]
	}
	if i := strings.Index(v, "\t#"); i >= 0 {
		return v[:i]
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

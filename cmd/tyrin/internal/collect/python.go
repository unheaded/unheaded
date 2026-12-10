// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"strings"
)

// parsePython reads a pip requirements file. Option lines (-r, -c, -e,
// --index-url, --hash) are ignored, as are inline --hash options and
// environment markers. The version is the specifier text, e.g. "==1.2".
func (s *scanner) parsePython(p string, lines []line) {
	for _, l := range joinContinued(lines) {
		t := stripPipComment(l.text)
		t = strings.TrimSpace(t)
		if t == "" || strings.HasPrefix(t, "-") {
			continue
		}
		if i := strings.Index(t, " -"); i >= 0 { // inline options such as --hash=
			t = strings.TrimSpace(t[:i])
		}
		if i := strings.IndexByte(t, ';'); i >= 0 {
			t = strings.TrimSpace(t[:i])
		}
		if strings.Contains(t, "://") && !strings.Contains(t, "@") {
			s.warn(p, l.n, "bare URL requirement skipped")
			continue
		}
		name, rest := pipName(t)
		if name == "" {
			s.warn(p, l.n, "unparsed requirement")
			continue
		}
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(rest, "[") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				s.warn(p, l.n, "unterminated extras")
				continue
			}
			rest = strings.TrimSpace(rest[end+1:])
		}
		if rest != "" && !strings.ContainsRune("=<>!~@(", rune(rest[0])) {
			s.warn(p, l.n, "unparsed requirement")
			continue
		}
		var ver string
		if strings.HasPrefix(rest, "@") {
			ver = strings.TrimSpace(rest) // direct reference: "@ url"
		} else {
			ver = strings.Join(strings.Fields(rest), "")
			ver = strings.TrimSuffix(strings.TrimPrefix(ver, "("), ")")
		}
		s.add(Finding{Ecosystem: EcoPython, Name: name, Version: ver, Path: p, Line: l.n})
	}
}

// stripPipComment drops text from a '#' at line start or after whitespace.
func stripPipComment(t string) string {
	for i := 0; i < len(t); i++ {
		if t[i] == '#' && (i == 0 || t[i-1] == ' ' || t[i-1] == '\t') {
			return t[:i]
		}
	}
	return t
}

// pipName returns the leading project name (letters, digits, . _ -).
func pipName(t string) (string, string) {
	i := 0
	for i < len(t) {
		c := t[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			i > 0 && (c == '.' || c == '_' || c == '-') {
			i++
			continue
		}
		break
	}
	name := strings.TrimRight(t[:i], ".-_")
	return name, t[len(name):]
}

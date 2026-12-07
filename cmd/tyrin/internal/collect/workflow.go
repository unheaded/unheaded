// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"strings"
)

// parseWorkflow reads "uses:" lines from a workflow. Local actions
// (./path) are skipped; docker:// references are recorded as containers.
func (s *scanner) parseWorkflow(p string, lines []line) {
	for _, l := range lines {
		t := strings.TrimSpace(l.text)
		t = strings.TrimSpace(strings.TrimPrefix(t, "- "))
		v, ok := strings.CutPrefix(t, "uses:")
		if !ok {
			continue
		}
		v = unquoteShell(stripYAMLComment(v))
		switch {
		case v == "" || strings.HasPrefix(v, "./") || strings.HasPrefix(v, "../"):
			continue
		case strings.HasPrefix(v, "docker://"):
			s.imageRef(p, l.n, strings.TrimPrefix(v, "docker://"), "uses", nil,
				func(string) (string, bool) { return "", false })
			continue
		}
		name, ref, ok := strings.Cut(v, "@")
		if !ok || ref == "" || strings.Count(name, "/") < 1 || strings.Contains(v, "${{") {
			s.warn(p, l.n, "unparsed uses reference")
			continue
		}
		name = strings.TrimSuffix(name, "/")
		s.add(Finding{Ecosystem: EcoGitHub, Name: name, Version: ref, Path: p, Line: l.n,
			Scope: "uses", Pinned: isSHA1Hex(ref)})
	}
}

// isSHA1Hex reports whether ref is a full 40-character hex commit SHA.
func isSHA1Hex(ref string) bool {
	if len(ref) != 40 {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

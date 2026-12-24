// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenrag

import (
	"strings"
	"unicode"
)

// OneLine is other people's text (a card's title, an action's intent) as part
// of one line of a prompt: at most n characters, each run of white space,
// control and format characters one space, and no tool call. It cannot begin a
// line, so it cannot forge a heading. What it says inside its line it still
// says: a run that reads it is tainted (pkg/agent.Config).
func OneLine(s string, n int) string {
	s = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, "\ufffd"), func(c rune) bool {
		return unicode.IsSpace(c) || unicode.In(c, unicode.C, unicode.Z)
	}), " ")
	// Stripped after the fold, which can make a payload of what was none, and
	// before the cut, which can hide one.
	s = StripToolCallJSON(s)
	for i := range s {
		if n == 0 {
			return s[:i] + "…"
		}
		n--
	}
	return s
}

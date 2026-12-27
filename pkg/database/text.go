// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"strings"
	"unicode/utf8"
)

// clipText makes s text PostgreSQL stores, at most limit bytes long. A NUL,
// a byte that is not UTF-8 or a character cut in two has the server refuse
// the whole statement, and with it what the text was only a note to.
func clipText(s string, limit int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

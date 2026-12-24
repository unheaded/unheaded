// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenrag

import (
	"fmt"
	"regexp"
	"strings"
)

// strippedMark stands where a tool call was.
const strippedMark = "[tool_call payload stripped]"

// ws is JSON's white space and every other: a model does not tell them apart.
const ws = `[\s\v\x{1c}-\x{1f}\x{85}\p{Z}]*`

var (
	// encoding/json, which reads the model's answer, takes a key in any case
	// and with any of its characters escaped.
	toolCallKey = regexp.MustCompile(`(?i)"` + escapable("tool_call") + `"` + ws + `:`)
	// objectOpens is a brace of JSON, and not one of code or prose.
	objectOpens = regexp.MustCompile(`^\{` + ws + `"`)
	valueOpens  = regexp.MustCompile(`^` + ws + `[{\[]`)
)

// escapable matches an ASCII word each character of which may be its JSON
// escape, of either case: "t", "\u0074" and "\u0054".
func escapable(word string) string {
	var b strings.Builder
	for _, c := range word {
		fmt.Fprintf(&b, `(?:%s|\\u00%02x|\\u00%02x)`, regexp.QuoteMeta(string(c)), strings.ToLower(string(c)), strings.ToUpper(string(c)))
	}
	return b.String()
}

// StripToolCallJSON replaces every JSON object of s that has a "tool_call"
// key, wherever the key stands in it and however deep the object is, by a
// short mark. The text around it is kept. An object that never closes runs to
// the end of s: a payload cut short is still a payload.
//
// It is for an earlier answer that goes back to the model, which would
// otherwise find a finished tool call to copy (threat T7). The output holds
// no "tool_call" followed by a colon, in any case or spelling. Its time is linear in len(s).
func StripToolCallJSON(s string) string {
	var out strings.Builder
	for {
		key := toolCallKey.FindStringIndex(s)
		if key == nil {
			out.WriteString(s)
			return out.String()
		}
		from, to := key[0], 0
		if open := enclosing(s[:key[0]]); open >= 0 && objectOpens.MatchString(s[open:]) {
			from, to = open, closes(s, open)
		}
		if to < key[1] { // no object is round it: the key goes, and its value
			from, to = key[0], key[1]
			if value := valueOpens.FindString(s[to:]); value != "" {
				to = closes(s, to+len(value)-1)
			}
		}
		out.WriteString(s[:from])
		out.WriteString(strippedMark)
		s = s[to:]
	}
}

// enclosing is where the object opens that s ends inside of, or -1. It reads
// backwards from a key, so a quote somewhere in the prose before does not
// matter.
func enclosing(s string) int {
	depth := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case '"':
			for i--; i >= 0 && (s[i] != '"' || escaped(s, i)); i-- {
			}
		case '}':
			depth++
		case '{':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

// escaped reports whether an odd number of backslashes stands before s[i].
func escaped(s string, i int) bool {
	n := 0
	for i--; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// closes is the index past the object or list that opens at s[open], with
// what is inside strings skipped, or len(s).
func closes(s string, open int) int {
	depth, inString := 0, false
	for i := open; i < len(s); i++ {
		switch c := s[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

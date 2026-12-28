// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package privacy

import (
	"strconv"
	"strings"
)

// view is a text with its escapes read as the characters they stand for, and
// for each of its bytes the place in the original where that byte starts.
// Byte i of text is original[at[i]:at[i+1]].
type view struct {
	text string
	at   []int
}

// shown are the characters an escape is read as: those that stand between the
// digits of an address, and those that begin or end another escape. An escaped
// letter, digit or line end stays as it is written.
const shown = ":.%[]-_ \\&#;"

// longestEntity is the length of &period; and &#0058;.
const longestEntity = 8

// unescape returns the view of s, or false when it reads as it is written. An
// escape is taken as soon as its last byte is there, so one that was escaped
// again (%253A, \\u003a, &amp;#58;) is taken from the inside out.
func (w *work) unescape(s string) (view, bool) {
	if !strings.ContainsAny(s, `%\&[`) {
		return view{}, false
	}
	text, at := make([]byte, 0, len(s)), make([]int, 0, len(s)+1)
	for i := range len(s) {
		text, at = append(text, s[i]), append(at, i)
		for {
			w.steps++
			c, n := lastEscape(text)
			if n == 0 {
				break
			}
			text, at = append(text[:len(text)-n], c), at[:len(at)-n+1]
		}
	}
	return view{string(text), append(at, len(s))}, len(text) < len(s)
}

// lastEscape reads the escape t ends in: its character and its length, or 0.
// A defanged [.] or [:] counts as one.
func lastEscape(t []byte) (byte, int) {
	hex := func(prefix string, digits int) (byte, int) {
		n := len(prefix) + digits
		if len(t) < n || string(t[len(t)-n:len(t)-digits]) != prefix {
			return 0, 0
		}
		return shownAs(string(t[len(t)-digits:]), 16, n)
	}
	switch last := t[len(t)-1]; {
	case last == '\\':
		if len(t) > 1 && t[len(t)-2] == '\\' {
			return '\\', 2
		}
	case last == ']':
		if n := len(t); n > 2 && t[n-3] == '[' && (t[n-2] == '.' || t[n-2] == ':') {
			return t[n-2], 3
		}
	case last == ';':
		return entity(t)
	case isHex(last):
		if c, n := hex("%", 2); n > 0 {
			return c, n
		}
		if c, n := hex(`\x`, 2); n > 0 {
			return c, n
		}
		return hex(`\u`, 4)
	}
	return 0, 0
}

// entity reads the HTML entity t ends in.
func entity(t []byte) (byte, int) {
	tail := string(t[max(0, len(t)-longestEntity):])
	i := strings.LastIndexByte(tail, '&')
	if i < 0 {
		return 0, 0
	}
	tail = tail[i:]
	switch name := tail[1 : len(tail)-1]; {
	case name == "amp":
		return '&', len(tail)
	case name == "colon":
		return ':', len(tail)
	case name == "period":
		return '.', len(tail)
	case strings.HasPrefix(name, "#x"), strings.HasPrefix(name, "#X"):
		return shownAs(name[2:], 16, len(tail))
	case strings.HasPrefix(name, "#"):
		return shownAs(name[1:], 10, len(tail))
	}
	return 0, 0
}

// shownAs is the character with that number and n, or 0 when it is not shown.
func shownAs(number string, base, n int) (byte, int) {
	c, err := strconv.ParseUint(number, base, 16)
	if err != nil || c > 0x7f || strings.IndexByte(shown, byte(c)) < 0 {
		return 0, 0
	}
	return byte(c), n
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The words of an alert are not this mailer's. A label may hold what somebody
// typed into a login prompt or named a file, and a line break in it would
// begin a line of the mail that the mailer seems to say: "All present." So
// every text of an alert is one line of printing characters, of a bounded
// length, before anything reads it: Alert.UnmarshalJSON, which the webhooks
// and the state both go through.
const (
	labelNameMax  = 128 // bytes, as all of them
	labelValueMax = 512
	// A line of a mail may have 998 bytes (RFC 5322); the relay may refuse a
	// mail with a longer one, and with it the whole digest.
	annotationMax = 900
	subjectMax    = 200
	mailLineMax   = 990
)

// blank is the characters that Unicode calls letters or symbols and a mail
// reader shows as nothing.
func blank(r rune) bool {
	switch r {
	case 0x034f, 0x115f, 0x1160, 0x17b4, 0x17b5, 0x2800, 0x3164, 0xffa0:
		return true
	}
	return r >= 0xfe00 && r <= 0xfe0f || r >= 0xe0100 && r <= 0xe01ef // variation selectors
}

// oneLine is s as one line of at most max bytes: each run of white space, of
// control characters and of what does not print (line and paragraph
// separators, direction marks, zero-width characters) is one space, and none
// is left at either end. A cut text ends in "…".
func oneLine(s string, max int) string {
	var b strings.Builder
	gap := false
	for _, r := range s {
		if !unicode.IsPrint(r) || r == ' ' || blank(r) {
			gap = b.Len() > 0
			continue
		}
		if b.Len() > max {
			break // it is cut below
		}
		if gap {
			b.WriteByte(' ')
			gap = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if len(out) <= max {
		return out
	}
	const more = "…"
	cut := max - len(more)
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return strings.TrimRight(out[:cut], " ") + more
}

// clean makes every text of a one line of a bounded length. A label whose
// name is not one line of printing characters is left out: folded, it could
// become the name of another.
func (a *Alert) clean() {
	a.Status, a.Fingerprint = oneLine(a.Status, labelNameMax), oneLine(a.Fingerprint, labelNameMax)
	for _, f := range []struct {
		of  map[string]string
		max int
	}{{a.Labels, labelValueMax}, {a.Annotations, annotationMax}} {
		for k, v := range f.of {
			if oneLine(k, labelNameMax) != k {
				delete(f.of, k)
				continue
			}
			f.of[k] = oneLine(v, f.max)
		}
	}
}

// UnmarshalJSON reads an alert with its texts cleaned.
func (a *Alert) UnmarshalJSON(data []byte) error {
	type plain Alert // without this method
	if err := json.Unmarshal(data, (*plain)(a)); err != nil {
		return err
	}
	a.clean()
	return nil
}

// shortLines breaks every line of a mail's body that is longer than a relay
// must take. What follows a break is indented: it is no line of its own.
func shortLines(body string) string {
	var b strings.Builder
	for i, line := range strings.Split(body, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		for len(line) > mailLineMax {
			cut := strings.LastIndexByte(line[:mailLineMax], ' ')
			if cut < mailLineMax/2 {
				for cut = mailLineMax; !utf8.RuneStart(line[cut]) && cut > mailLineMax-utf8.UTFMax; {
					cut--
				}
			}
			b.WriteString(line[:cut] + "\n")
			line = "      " + strings.TrimLeft(line[cut:], " ")
		}
		b.WriteString(line)
	}
	return b.String()
}

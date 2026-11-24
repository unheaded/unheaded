// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// escape keeps printable ASCII of the first max bytes of b and writes
// everything else, backslash included, as \xHH. Whatever a stranger sends
// reaches a log only through here.
func escape(b []byte, max int) string {
	const hex = "0123456789abcdef"
	b = b[:min(len(b), max)]
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c >= 0x20 && c <= 0x7e && c != '\\' {
			out = append(out, c)
			continue
		}
		out = append(out, '\\', 'x', hex[c>>4], hex[c&15])
	}
	return string(out)
}

// maxField bounds a user name or a client version in a log line.
const maxField = 64

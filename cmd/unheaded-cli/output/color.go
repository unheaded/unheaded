// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package output provides color support for THE GAUNTLETS CLI.

package output

import (
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ANSI color codes.
const (
	ColorReset  = "\033[0m"
	ColorBold   = "\033[1m"
	ColorDim    = "\033[2m"
	ColorRed    = "\033[31m"
	ColorGreen  = "\033[32m"
	ColorYellow = "\033[33m"
	ColorBlue   = "\033[34m"
	ColorCyan   = "\033[36m"
)

// IsTerminal checks if stdout is a terminal.
func IsTerminal() bool {
	// Check for explicit NO_COLOR environment variable
	if _, ok := os.LookupEnv("NO_COLOR"); ok {
		return false
	}

	// Check for explicit FORCE_COLOR environment variable
	if _, ok := os.LookupEnv("FORCE_COLOR"); ok {
		return true
	}

	// Check TERM environment variable
	term := os.Getenv("TERM")
	if term == "dumb" {
		return false
	}

	// Check if stdout is a file (pipe or redirect)
	fileInfo, err := os.Stdout.Stat()
	if err != nil {
		return false
	}

	// Check if it's a character device (terminal)
	return fileInfo.Mode()&os.ModeCharDevice != 0
}

// colour is a colour sequence, the only kind this package writes.
var colour = regexp.MustCompile("^\033\\[[0-9;]{0,16}m")

// Printable is s with every control character but colour turned into a space,
// for text that came from a service: a container's label or a service's name
// can hold an escape sequence, which a terminal obeys. A newline in one would
// draw a row of its own.
func Printable(s string) string { return printable(s, false) }

// printableLines is Printable for a message, which may have lines and tabs.
func printableLines(s string) string { return printable(s, true) }

func printable(s string, lines bool) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			if m := colour.FindString(s[i:]); m != "" {
				b.WriteString(m)
				i += len(m)
				continue
			}
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		if unicode.IsControl(r) && !(lines && (r == '\n' || r == '\t')) {
			r = ' '
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Bold wraps text in bold formatting.
func Bold(s string) string {
	return ColorBold + s + ColorReset
}

// Banner returns a styled banner for the CLI.
func Banner(text string, color bool) string {
	lines := strings.Split(text, "\n")
	maxLen := 0
	for _, line := range lines {
		if len(line) > maxLen {
			maxLen = len(line)
		}
	}

	border := strings.Repeat("=", maxLen+4)

	var sb strings.Builder
	if color {
		sb.WriteString(ColorCyan + ColorBold)
	}
	sb.WriteString(border + "\n")
	for _, line := range lines {
		padding := maxLen - len(line)
		sb.WriteString("| " + line + strings.Repeat(" ", padding) + " |\n")
	}
	sb.WriteString(border)
	if color {
		sb.WriteString(ColorReset)
	}
	sb.WriteString("\n")

	return sb.String()
}

// GradientText applies a horizontal gradient effect to text (using color palette).
func GradientText(text string, enabled bool) string {
	if !enabled {
		return text
	}

	colors := []string{ColorBlue, ColorCyan, ColorGreen, ColorYellow}
	runes := []rune(text)
	result := strings.Builder{}

	for i, r := range runes {
		colorIdx := (i * len(colors)) / len(runes)
		if colorIdx >= len(colors) {
			colorIdx = len(colors) - 1
		}
		result.WriteString(colors[colorIdx])
		result.WriteRune(r)
	}
	result.WriteString(ColorReset)

	return result.String()
}

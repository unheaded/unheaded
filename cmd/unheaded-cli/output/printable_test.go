// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package output

import (
	"bytes"
	"strings"
	"testing"
	"unicode"
)

// What a service said is shown on a terminal: its names, labels and errors
// may hold any bytes, and only our own colours may act on the screen.
func TestServiceTextCannotDriveTheTerminal(t *testing.T) {
	const evil = "a\x1b]52;c;ZXZpbA==\x07b\x1b[2J\u009b2Jc\rd\ne\x1b"
	var buf bytes.Buffer
	w := NewWriter().SetOutput(&buf).SetErrorOutput(&buf).SetColor(true)

	tbl := NewTable(&buf)
	tbl.SetHeaders("name", "status").AddRow(evil, StatusOutput{Status: "running"}.Colorize(true))
	tbl.Render()
	kv := NewKeyValueTable(&buf)
	kv.Add("Label "+evil, evil)
	kv.AddWithStatus("Status", evil)
	kv.Render()
	NewListTable(&buf).Add(evil).Render()
	if got := strings.Count(buf.String(), "\n"); got != 5 {
		t.Errorf("%d lines, want 5: %q", got, buf.String())
	}
	if !strings.Contains(buf.String(), ColorGreen+"running"+ColorReset) {
		t.Errorf("our own colour is gone: %q", buf.String())
	}
	w.WriteError("%s", evil)
	w.WriteWarning("%s", evil)
	w.WriteSuccess("%s", evil)
	w.WriteInfo("%s", evil)

	rest := buf.String()
	for _, c := range []string{ColorReset, ColorBold, ColorGreen, ColorRed, ColorYellow, ColorCyan, "\n"} {
		rest = strings.ReplaceAll(rest, c, "")
	}
	if i := strings.IndexFunc(rest, unicode.IsControl); i >= 0 {
		t.Errorf("a control character reached the terminal: %q", rest[i:])
	}
}

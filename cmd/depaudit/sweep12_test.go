// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"strings"
	"testing"
)

// `go list` that failed leaves an empty stdin: that is no clean report.
func TestReadModulesEmpty(t *testing.T) {
	if mods, err := readModules(strings.NewReader("\n")); err == nil {
		t.Fatalf("no module read, no error: %v", mods)
	}
}

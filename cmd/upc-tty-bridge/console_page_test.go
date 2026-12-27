// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os/exec"
	"testing"
)

// TestConsolePage runs the page's own script in node against stub sockets.
func TestConsolePage(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found")
	}
	out, err := exec.Command(node, "testdata/console.cjs", "../../dashboard/upc-console.html").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

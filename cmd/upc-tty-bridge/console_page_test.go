// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"os/exec"
	"testing"
)

// needNode is the path of node. Without it a check of the page is skipped,
// but not in CI, where a skip would pass for a check that ran.
func needNode(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil && os.Getenv("CI") != "" {
		t.Fatal("node is not installed, and CI is set: the page's checks have to run here")
	}
	if err != nil {
		t.Skip("node not installed")
	}
	return node
}

// TestConsolePage runs the page's own script in node against stub sockets.
func TestConsolePage(t *testing.T) {
	node := needNode(t)
	out, err := exec.Command(node, "testdata/console.cjs", "../../dashboard/upc-console.html").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package webtest runs the checks of Tyrin's page under node, where node is
// installed, as cmd/dashboard-backend/jstest does for the dashboard's pages.
package webtest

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

func TestThePage(t *testing.T) {
	node := needNode(t)
	for _, scenario := range []string{"item.cjs", "typing.cjs"} {
		// go test does not see what node reads: a changed page would pass on
		// the result it has cached.
		for _, f := range []string{scenario, "../web/app.js"} {
			if _, err := os.ReadFile(f); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := exec.Command(node, scenario, "../web/app.js").CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", scenario, err, out)
		}
	}
}

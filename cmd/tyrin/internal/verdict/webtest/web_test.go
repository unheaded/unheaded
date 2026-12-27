// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package webtest runs the checks of Tyrin's page under node, where node is
// installed, as cmd/dashboard-backend/jstest does for the dashboard's pages.
package webtest

import (
	"os/exec"
	"testing"
)

func TestThePage(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	for _, scenario := range []string{"item.cjs", "typing.cjs"} {
		if out, err := exec.Command(node, scenario, "../web/app.js").CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", scenario, err, out)
		}
	}
}

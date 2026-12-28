// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os/exec"
	"testing"
)

// The infrastructure panel states nothing that the backend did not say.
func TestInfrastructurePanel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node here")
	}
	if out, err := exec.CommandContext(t.Context(), node, "jstest/infra_panel.cjs", "../../dashboard/panels/infrastructure.html").CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

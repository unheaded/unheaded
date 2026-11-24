// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"os/exec"
	"testing"
)

// TestAuthJSBase runs testdata/authjs_base.cjs under node: auth.js calls the
// login routes under the path it was itself loaded from.
func TestAuthJSBase(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "testdata/authjs_base.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

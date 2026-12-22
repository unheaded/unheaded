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

// TestAuthJSKeys runs testdata/authjs_keys.cjs under node: the base64url
// codec of the security key step round-trips, and the script holds no eval,
// no innerHTML and no inline event handler (S-KEY-GATE Step 115).
func TestAuthJSKeys(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "testdata/authjs_keys.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestAuthJSReturn runs testdata/authjs_return.cjs under node: in code mode
// the return path carries the page's fragment when it is a plain item link,
// and nothing else from a fragment.
func TestAuthJSReturn(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "testdata/authjs_return.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

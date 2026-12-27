// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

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

// TestAuthJSBase runs testdata/authjs_base.cjs under node: auth.js calls the
// login routes under the path it was itself loaded from.
func TestAuthJSBase(t *testing.T) {
	node := needNode(t)
	if out, err := exec.Command(node, "testdata/authjs_base.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestAuthJSKeys runs testdata/authjs_keys.cjs under node: the base64url
// codec of the security key step round-trips, and the script holds no eval,
// no innerHTML and no inline event handler (S-KEY-GATE Step 115).
func TestAuthJSKeys(t *testing.T) {
	node := needNode(t)
	if out, err := exec.Command(node, "testdata/authjs_keys.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestAuthJSReturn runs testdata/authjs_return.cjs under node: in code mode
// the return path carries the page's fragment when it is a plain item link,
// and nothing else from a fragment.
func TestAuthJSReturn(t *testing.T) {
	node := needNode(t)
	if out, err := exec.Command(node, "testdata/authjs_return.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestAuthJSEnrol runs testdata/authjs_enrol.cjs under node: the "Add a
// security key" window says the steps, where the one-time code comes from
// and that a second key needs a touch of the first, and names the enrolled
// keys only from what the server sends after the password, as text.
func TestAuthJSEnrol(t *testing.T) {
	node := needNode(t)
	if out, err := exec.Command(node, "testdata/authjs_enrol.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestAuthJSEnded runs testdata/authjs_ended.cjs under node: when the session
// ends while the page is open, the page asks how this front logs in, and in
// code mode offers the issuer's page, never the password panel.
func TestAuthJSEnded(t *testing.T) {
	node := needNode(t)
	if out, err := exec.Command(node, "testdata/authjs_ended.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestAuthJSUnavailable runs testdata/authjs_unavailable.cjs under node: a
// key step the issuer could not answer is not shown as a key it refused.
func TestAuthJSUnavailable(t *testing.T) {
	node := needNode(t)
	if out, err := exec.Command(node, "testdata/authjs_unavailable.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

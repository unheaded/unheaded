// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"os"
	"path/filepath"
	"testing"
)

// A cut module brought in by a replace is caught like a required one.
func TestReplaceTargetNeedsAVerdict(t *testing.T) {
	dir := t.TempDir()
	mod := "module m\nrequire example.test/a v1.0.0\nreplace example.test/a => example.test/cut v1.5.0\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Scan(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	vs := Check(res, map[string]string{"Go_example.test-a": "keep", "Go_example.test-cut": "cut"}, CheckPolicy{})
	if len(vs) != 1 || vs[0].Where() != "go.mod:3" || !Failed(vs) {
		t.Fatalf("violations %+v, want the replace on line 3", vs)
	}
}

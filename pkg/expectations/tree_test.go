// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import "testing"

// TestCoverage is the gate (scripts/check-expectations.sh): the repository's
// own registry against the repository.
func TestCoverage(t *testing.T) {
	tree := TreeFromEnv(repo)
	f, err := Load(tree.Registry, Options{Root: repo})
	if err != nil {
		t.Fatalf("the registry does not hold:\n%v", err)
	}
	for _, err := range Coverage(tree, f) {
		t.Error(err)
	}
}

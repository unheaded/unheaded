// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gate_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestLanProofOpenListIsOurs: scripts/zhen-lan-proof.sh lets the routes of its
// is_open answer a stranger, and these are the table's open ones. Its list of
// routes is the golden file, which TestRouteListIsCurrent holds.
func TestLanProofOpenListIsOurs(t *testing.T) {
	b, err := os.ReadFile("../../../../scripts/zhen-lan-proof.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(b), "\nis_open() {\n")
	body, _, end := strings.Cut(body, "\n}\n")
	if !ok || !end || strings.Count(body, "return 0") != 1 {
		t.Fatalf("is_open is not what this test reads:\n%s", body)
	}
	var open []string
	for _, m := range regexp.MustCompile(`"([A-Z]+ /[^"]*)"`).FindAllStringSubmatch(body, -1) {
		open = append(open, m[1])
	}
	slices.Sort(open)
	if !slices.Equal(open, openRoutes) {
		t.Errorf("the script opens %q, the table %q", open, openRoutes)
	}
	if !strings.Contains(string(b), "cmd/zhen-app/internal/gate/testdata/routes.golden}") {
		t.Error("the script does not walk this package's list")
	}
}

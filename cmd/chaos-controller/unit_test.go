// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"regexp"
	"testing"
	"time"

	"unheaded/services/yaldabaoth"
)

// systemd kills the controller at TimeoutStopSec, and with it a revert that
// is still under way; the same limit holds for the revert-all after it.
func TestAStopFitsTheUnit(t *testing.T) {
	unit, err := os.ReadFile("../../deploy/systemd/unheaded-chaos-controller.service")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^TimeoutStopSec=(\S+)$`).FindSubmatch(unit)
	if m == nil {
		t.Fatal("the unit has no TimeoutStopSec")
	}
	limit, err := time.ParseDuration(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	// As registerInjectors builds them.
	longest := max(
		yaldabaoth.NewContainerInjector(nil, "kill", 0, nil).RevertBudget(),
		yaldabaoth.NewSystemdKill(nil, nil, nil).RevertBudget(),
		yaldabaoth.NewSystemdStop(nil, nil, nil).RevertBudget(),
	)
	if longest < 90*time.Second {
		t.Fatalf("the longest revert is %s: a killed container alone has 90s", longest)
	}
	for what, before := range map[string]time.Duration{"a stop": httpStopTimeout, "revert-all": journalOpenTimeout} {
		if need := before + longest; need >= limit {
			t.Errorf("TimeoutStopSec=%s, and %s may take %s", limit, what, need)
		}
	}
}

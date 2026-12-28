// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/logger"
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
		yaldabaoth.NewSystemdKill(nil, "", nil, nil).RevertBudget(),
		yaldabaoth.NewSystemdStop(nil, "", nil, nil).RevertBudget(),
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

// The systemd injectors run on the host the allowlist names, and the pauses
// between tries of a failed revert are the environment's.
func TestBuild_TakesTheHostAndTheRetryPauses(t *testing.T) {
	c := lab(t)
	raw, err := os.ReadFile(c.allowlist)
	if err != nil {
		t.Fatal(err)
	}
	c.allowlist = filepath.Join(t.TempDir(), "allowlist.yaml")
	if err := os.WriteFile(c.allowlist, []byte(strings.Replace(string(raw), "host: east", "host: lab-3", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	old := registerInjectors
	t.Cleanup(func() { registerInjectors = old })
	var host string
	registerInjectors = func(_ *yaldabaoth.Service, c config, _ *logger.Logger) { host = c.systemdHost }
	if _, err := build(c, logger.New(io.Discard)); err != nil {
		t.Fatal(err)
	}
	if host != "lab-3" {
		t.Errorf("the injectors got host %q", host)
	}

	for _, p := range []struct {
		first, longest string
		ok             bool
	}{{"", "", true}, {"5s", "1m", true}, {"1h", "", false}, {"0", "", false}, {"soon", "", false}, {"", "never", false}, {"", "48h", false}} {
		env := map[string]string{"CHAOS_REVERT_RETRY": p.first, "CHAOS_REVERT_RETRY_MAX": p.longest}
		got := loadConfig(func(k string) string { return env[k] })
		c.retry, c.retryMax = got.retry, got.retryMax
		if _, err := build(c, logger.New(io.Discard)); (err == nil) != p.ok {
			t.Errorf("CHAOS_REVERT_RETRY=%q CHAOS_REVERT_RETRY_MAX=%q: %v", p.first, p.longest, err)
		}
	}
	c.retry, c.retryMax = "5s", "1m"
	if first, longest, _ := c.retryPauses(); first != 5*time.Second || longest != time.Minute {
		t.Errorf("pauses %s and %s", first, longest)
	}
}

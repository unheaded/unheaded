// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package crosswalk

import (
	"regexp"
	"strings"
	"testing"
)

// idleEnds finds a claim that idle sessions end: "times out idle sessions",
// "idle termination", "idle timeout".
var idleEnds = regexp.MustCompile(`(?i)(times? out|terminat\w+|ends?|clos\w+) idle|idle (session )?(termination|time-?out)`)

// ClientAliveInterval asks a silent client for a sign of life. A client that
// is only idle answers, so the setting ends no idle session, and a control
// whose evidence it is may not say so.
func TestNoControlTakesClientAliveForAnIdleLimit(t *testing.T) {
	seen := 0
	for _, c := range repoCatalog(t).Controls {
		alive, idle := false, false
		for _, e := range c.Evidence {
			alive = alive || strings.Contains(e.Ref, "clientalive")
			idle = idle || strings.Contains(e.Ref, "tmout") || strings.Contains(e.Ref, "channeltimeout")
		}
		if !alive || idle {
			continue
		}
		seen++
		if m := idleEnds.FindString(c.Statement + " " + c.Rationale); m != "" {
			t.Errorf("%s says %q; its evidence is ClientAliveInterval", c.ID, m)
		}
	}
	if seen == 0 {
		t.Fatal("no control has ClientAliveInterval as evidence: nothing was looked at")
	}
}

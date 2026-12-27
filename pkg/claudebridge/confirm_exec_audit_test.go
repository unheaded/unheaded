// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package claudebridge

import (
	"testing"
	"time"

	"unheaded/pkg/audit"
)

// The executor's own steps reach the audit trail (review 2026-12-02, M1):
// a refusal is critical, a run a success, a failure a warning, a claim
// pending; each carries why, who approved, when it was signed and which
// security key, never the call itself.
func TestConfirmEventExecutor(t *testing.T) {
	at := time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)
	base := ConfirmRecord{QueueID: "q1", CallSHA256: "ab", Tool: "write_file", DecidedBy: "stevie", Source: "zhen-agentd",
		SignedAt: at, DeviceKey: "SHA256:abc", DeviceMode: "required"}
	for action, want := range map[string]struct {
		outcome  audit.Outcome
		severity audit.Severity
		person   bool // the person decided it, not the daemon
	}{
		"exec_refused":  {audit.OutcomeFailure, audit.SeverityCritical, false},
		"exec_claimed":  {audit.OutcomePending, audit.SeverityInfo, false},
		"exec_executed": {audit.OutcomeSuccess, audit.SeverityInfo, false},
		"exec_failed":   {audit.OutcomeFailure, audit.SeverityWarning, false},
		"exec_lapsed":   {audit.OutcomeFailure, audit.SeverityWarning, false},

		"api_revert_refused":  {audit.OutcomeFailure, audit.SeverityWarning, true},
		"api_revert_executed": {audit.OutcomeSuccess, audit.SeverityInfo, true},
		"api_revert_failed":   {audit.OutcomeFailure, audit.SeverityWarning, true},
	} {
		r := base
		r.Action = action
		r.Reason = "the device's signature: not the approver's key\x00\n" + string(make([]byte, 400))
		ev := confirmEvent("x", "local", r)
		if ev.Action != action || ev.Outcome != want.outcome || ev.Severity != want.severity {
			t.Errorf("%s: %s %s %s", action, ev.Action, ev.Outcome, ev.Severity)
		}
		actor, kind := "zhen-agentd", "system"
		if want.person {
			actor, kind = "stevie", "human"
		}
		if ev.Actor.ID != actor || ev.Actor.Type != kind {
			t.Errorf("%s: actor %+v", action, ev.Actor)
		}
		d := ev.Details
		if d["approved_by"] != "stevie" || d["signed_at"] != at.Format(time.RFC3339) || d["device_key"] != "SHA256:abc" || d["device_mode"] != "required" {
			t.Errorf("%s: details %v", action, d)
		}
		if reason, _ := d["reason"].(string); len(reason) > 200 || reason == "" {
			t.Errorf("%s: reason %q", action, reason)
		}
	}
	// The human steps are as before.
	r := base
	r.Action = "confirm_approve"
	if ev := confirmEvent("x", "local", r); ev.Actor.Type != "human" || ev.Outcome != audit.OutcomeSuccess {
		t.Fatalf("approve: %+v", ev)
	}
}

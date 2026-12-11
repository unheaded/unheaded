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
	}{
		"exec_refused":  {audit.OutcomeFailure, audit.SeverityCritical},
		"exec_claimed":  {audit.OutcomePending, audit.SeverityInfo},
		"exec_executed": {audit.OutcomeSuccess, audit.SeverityInfo},
		"exec_failed":   {audit.OutcomeFailure, audit.SeverityWarning},
	} {
		r := base
		r.Action = action
		r.Reason = "the device's signature: not the approver's key\x00\n" + string(make([]byte, 400))
		ev := confirmEvent("x", "local", r)
		if ev.Action != action || ev.Outcome != want.outcome || ev.Severity != want.severity {
			t.Errorf("%s: %s %s %s", action, ev.Action, ev.Outcome, ev.Severity)
		}
		if ev.Actor.ID != "zhen-agentd" || ev.Actor.Type != "system" {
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

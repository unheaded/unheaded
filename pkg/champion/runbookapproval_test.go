// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package champion

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// approvalNow is the clock of the table: noon UTC on 2026-12-24.
var approvalNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// rbMeta is a runbook whose metadata block is the given lines (each already
// indented by two spaces) and whose one step is harmless.
func rbMeta(meta string) string {
	return "apiVersion: runbook/v1\nkind: Runbook\nmetadata:\n  name: x\n" + meta + "steps:\n  - name: look\n    action: shell\n    command: echo hello\n"
}

// approvalState is one row of testdata/runbook-approval-states.json: a
// runbook's bytes and the piece of the state the refusal must name (""
// means the runbook is approved). The file is the one table of the rule;
// cmd/zhen-agentd's scheduler tests meet a part of it through the fake
// Champion, and tests/runbooks/test_draft_status.py holds run-runbook.py
// --require-approved to the same rows: a row added here binds both. clock
// marks a row whose verdict
// depends on the day it is judged (the table's day is approvalNow); only
// the tests with a fixed clock read those.
type approvalState struct {
	Name  string `json:"name"`
	Body  string `json:"body"`
	Want  string `json:"want"`
	Clock bool   `json:"clock"`
}

func loadApprovalStates(t *testing.T) []approvalState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "runbook-approval-states.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []approvalState
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) < 60 {
		t.Fatalf("%d rows in the table: truncated?", len(rows))
	}
	return rows
}

func TestRunbookApproval_EveryState(t *testing.T) {
	t.Parallel()
	for _, tc := range loadApprovalStates(t) {
		err := RunbookApproval("infra/x.yaml", []byte(tc.Body), approvalNow)
		if tc.Want == "" {
			if err != nil {
				t.Errorf("%s: refused: %v", tc.Name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: approved, want a refusal naming %q", tc.Name, tc.Want)
			continue
		}
		if !errors.Is(err, ErrRunbookStatusNotApproved) {
			t.Errorf("%s: err = %v, want ErrRunbookStatusNotApproved", tc.Name, err)
		}
		msg := err.Error()
		if !strings.Contains(msg, tc.Want) {
			t.Errorf("%s: %q does not name the state %q", tc.Name, msg, tc.Want)
		}
		// One sentence that names the file.
		if !strings.HasPrefix(msg, "runbooks/infra/x.yaml is not approved") || strings.Contains(msg, "\n") {
			t.Errorf("%s: %q is not one sentence naming the file", tc.Name, msg)
		}
	}
}

// The date is a calendar day in the zone of the clock handed in: the day
// itself passes from its first second, the day after does not pass at the
// last second before it.
func TestRunbookApproval_FutureIsByCalendarDay(t *testing.T) {
	t.Parallel()
	body := []byte(rbMeta("  status: approved\n  approved_by: stevie\n  approved_at: \"2026-12-24\"\n"))
	east := time.FixedZone("east", 13*3600)
	for _, tc := range []struct {
		now  time.Time
		pass bool
	}{
		{time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), true},
		{time.Date(2026, 12, 23, 23, 59, 59, 0, time.UTC), false},
		{time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC), true},
		// 2026-12-23 12:00Z is already the 24th at UTC+13.
		{time.Date(2026, 12, 24, 1, 0, 0, 0, east), true},
		{time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC), false},
	} {
		err := RunbookApproval("infra/x.yaml", body, tc.now)
		if (err == nil) != tc.pass {
			t.Errorf("now %s: err = %v, want pass=%v", tc.now.Format(time.RFC3339), err, tc.pass)
		}
	}
}

// committedApproved is every runbook under runbooks/ the gate lets run
// live or be scheduled. An approval is an edit to this list: add the file
// here in the commit that approves it.
var committedApproved = []string{
	"security/ioc-audit.yaml",
}

func TestRunbookApproval_CommittedTree(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "runbooks")
	var got []string
	total := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(p, ".yaml") {
			return nil
		}
		total++
		body, err := os.ReadFile(p) // #nosec G304 -- the repository's own runbooks
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		aerr := RunbookApproval(rel, body, time.Now())
		if aerr == nil {
			got = append(got, rel)
		} else if !errors.Is(aerr, ErrRunbookStatusNotApproved) || !strings.Contains(aerr.Error(), "runbooks/"+rel) {
			t.Errorf("%s: refusal %q is not the gate's sentence", rel, aerr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if total < 50 {
		t.Fatalf("walked %d runbooks under %s: wrong directory?", total, dir)
	}
	sort.Strings(got)
	if strings.Join(got, "\n") != strings.Join(committedApproved, "\n") {
		t.Errorf("approved runbooks under runbooks/:\n  got  %v\n  want %v\nAn approval (or its withdrawal) is a deliberate change to committedApproved.", got, committedApproved)
	}
}

// A live run through the Champion, every state: only the approved rows
// reach the runner; every other one is refused with the gate's sentence,
// and the audit row is denied with that sentence as its error. The
// manifest lists and seals each body, so the manifest is not what refuses.
func TestRunbookExecute_LiveNeedsApproval(t *testing.T) {
	needPython(t)
	for _, tc := range loadApprovalStates(t) {
		if tc.Clock {
			continue // judged by today's date here
		}
		c, store, _ := rbRoot(t, "infra/x", tc.Body, entry("infra/x"))
		res, err := c.RunbookExecute(context.Background(), "infra/x", false)
		last := store.actions[len(store.actions)-1]
		if tc.Want == "" {
			if err != nil || res == nil || !strings.Contains(res.Output, "RAN ") {
				t.Errorf("%s: approved runbook did not run: %v", tc.Name, err)
			}
			if last.ActionType != "runbook.execute" || last.Status != "completed" {
				t.Errorf("%s: action %+v, want runbook.execute completed", tc.Name, last)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: ran live: %q", tc.Name, res.Output)
			continue
		}
		if !errors.Is(err, ErrRunbookStatusNotApproved) || errors.Is(err, ErrRunbookUnapproved) {
			t.Errorf("%s: err = %v, want ErrRunbookStatusNotApproved", tc.Name, err)
		}
		if !strings.HasPrefix(err.Error(), "runbooks/infra/x.yaml is not approved: ") || !strings.Contains(err.Error(), tc.Want) {
			t.Errorf("%s: %q does not name the file and the state %q", tc.Name, err, tc.Want)
		}
		if last.ActionType != "runbook.execute" || last.Status != "denied" || last.Error != err.Error() {
			t.Errorf("%s: action %+v, want runbook.execute denied with the refusal", tc.Name, last)
		}
	}
}

// The same refusal on both routes to a live run: a confirmed call
// (Dispatch) and the scheduler's standing instruction (DispatchStanding).
func TestDispatch_LiveNeedsApproval(t *testing.T) {
	c, _, _ := rbRoot(t, "infra/x", rbMeta(""), entry("infra/x"))
	ctx := context.Background()
	refs := []Reference{{Topic: "schedule/x", SourceTrust: "direct-user"}}
	_, err := c.DispatchStanding(ctx, ToolCall{Name: "runbook_execute", Args: map[string]any{"name": "infra/x"}, Justification: refs, EmittedBy: "scheduler"})
	if !errors.Is(err, ErrRunbookStatusNotApproved) {
		t.Errorf("standing run of a runbook with no status: err = %v", err)
	}
	tc := ToolCall{Name: "runbook_execute", Args: map[string]any{"name": "infra/x"},
		Justification: []Reference{{Topic: "t", SourceTrust: "direct-user"}}, Principal: "tty:stevie"}
	tok, err := c.IssuePendingConfirmation(tc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ConfirmPendingToolCall(ctx, tok, "tty:stevie"); !errors.Is(err, ErrRunbookStatusNotApproved) {
		t.Errorf("confirmed run of a runbook with no status: err = %v", err)
	}
}

// A dry run executes nothing, so the Champion hands every state to the
// runner as before; what the runner then refuses is its own business.
func TestRunbookExecute_DryRunNeedsNoApproval(t *testing.T) {
	needPython(t)
	for _, tc := range loadApprovalStates(t) {
		c, _, p := rbRoot(t, "infra/x", tc.Body, nil)
		res, err := c.RunbookExecute(context.Background(), "infra/x", true)
		if err != nil || res == nil || !strings.Contains(res.Output, "RAN "+p) {
			t.Errorf("%s: dry run did not reach the runner: %v", tc.Name, err)
		}
	}
}

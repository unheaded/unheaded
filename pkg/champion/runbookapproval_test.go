// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package champion

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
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
	Name    string `json:"name"`
	Body    string `json:"body"`
	BodyB64 string `json:"body_b64"` // for bytes that are not text (another encoding, a stray byte)
	Want    string `json:"want"`
	Clock   bool   `json:"clock"`
	// Malformed: approved by the rule, refused live because a section does
	// not have runbook/v1's shape (ErrRunbookMalformed).
	Malformed bool `json:"malformed"`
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
	if len(rows) < 130 {
		t.Fatalf("%d rows in the table: truncated?", len(rows))
	}
	for i := range rows {
		if rows[i].BodyB64 == "" {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(rows[i].BodyB64)
		if err != nil {
			t.Fatalf("%s: %v", rows[i].Name, err)
		}
		rows[i].Body = string(b)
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

// approved_at is a UTC day, whatever zone the clock handed in is set to:
// the day itself passes from its first UTC second, and not a second before,
// on a host east of Greenwich where it is already that day as on one west
// of it.
func TestRunbookApproval_FutureIsByUTCDay(t *testing.T) {
	t.Parallel()
	body := []byte(rbMeta("  status: approved\n  approved_by: stevie\n  approved_at: \"2026-12-24\"\n"))
	east := time.FixedZone("east", 13*3600)
	west := time.FixedZone("west", -11*3600)
	for _, tc := range []struct {
		now  time.Time
		pass bool
	}{
		{time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), true},
		{time.Date(2026, 12, 23, 23, 59, 59, 0, time.UTC), false},
		{time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC), true},
		// 01:00 on the 24th at UTC+13 is still the 23rd, 12:00 UTC.
		{time.Date(2026, 12, 24, 1, 0, 0, 0, east), false},
		{time.Date(2026, 12, 24, 13, 0, 0, 0, east), true},
		// 14:00 on the 23rd at UTC-11 is already the 24th, 01:00 UTC.
		{time.Date(2026, 12, 23, 14, 0, 0, 0, west), true},
		{time.Date(2026, 12, 23, 12, 0, 0, 0, west), false},
	} {
		err := RunbookApproval("infra/x.yaml", body, tc.now)
		if (err == nil) != tc.pass {
			t.Errorf("now %s: err = %v, want pass=%v", tc.now.Format(time.RFC3339), err, tc.pass)
		}
		if err != nil && !strings.Contains(err.Error(), "is in the future (today is 2026-12-23, UTC)") {
			t.Errorf("now %s: %q does not say what today is", tc.now.Format(time.RFC3339), err)
		}
	}
}

// committedApproved is every runbook under runbooks/ the gate lets run
// live or be scheduled, today or on any later day. An approval is an edit
// to this list: add the file here in the commit that approves it.
var committedApproved = []string{
	"security/ioc-audit.yaml",
}

// approvedIn judges every *.yaml of tree at now and returns the approved
// ones, sorted, and how many it read. A refusal must be the gate's sentence.
func approvedIn(t *testing.T, tree fs.FS, now time.Time) ([]string, int) {
	t.Helper()
	var got []string
	total := 0
	err := fs.WalkDir(tree, ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(rel, ".yaml") {
			return nil
		}
		total++
		body, err := fs.ReadFile(tree, rel)
		if err != nil {
			return err
		}
		aerr := RunbookApproval(rel, body, now)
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
	sort.Strings(got)
	return got, total
}

// farAhead is a clock no approved_at is after: a post-dated approval is
// approved by it. The tree is held to that reading, so an approval dated
// next week is in the list (or fails this test) today, not when its day
// comes.
func farAhead() time.Time { return time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC) }

func TestRunbookApproval_CommittedTree(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "runbooks")
	tree := os.DirFS(dir)
	ever, total := approvedIn(t, tree, farAhead())
	if total < 50 {
		t.Fatalf("walked %d runbooks under %s: wrong directory?", total, dir)
	}
	if strings.Join(ever, "\n") != strings.Join(committedApproved, "\n") {
		t.Errorf("approved runbooks under runbooks/:\n  got  %v\n  want %v\nAn approval (or its withdrawal) is a deliberate change to committedApproved.", ever, committedApproved)
	}
	today, _ := approvedIn(t, tree, time.Now())
	if strings.Join(today, "\n") != strings.Join(ever, "\n") {
		t.Errorf("a runbook under runbooks/ carries an approval dated after today (UTC):\n  approved today %v\n  approved later %v", today, ever)
	}
}

// The tree test sees an approval that is not in force yet.
func TestRunbookApproval_APostDatedApprovalIsSeenToday(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	tree := fstest.MapFS{
		"security/now.yaml":   {Data: []byte(rbMeta("  status: approved\n  approved_by: stevie\n  approved_at: \"2026-12-24\"\n"))},
		"security/later.yaml": {Data: []byte(rbMeta("  status: approved\n  approved_by: stevie\n  approved_at: \"2026-12-25\"\n"))},
		"security/far.yaml":   {Data: []byte(rbMeta("  status: approved\n  approved_by: stevie\n  approved_at: \"9999-12-31\"\n"))},
		"security/never.yaml": {Data: []byte(rbMeta("  status: draft\n"))},
		"security/notes.md":   {Data: []byte("status: approved\n")},
	}
	today, total := approvedIn(t, tree, now)
	ever, _ := approvedIn(t, tree, farAhead())
	if total != 4 || strings.Join(today, " ") != "security/now.yaml" || strings.Join(ever, " ") != "security/far.yaml security/later.yaml security/now.yaml" {
		t.Errorf("read %d; today %v, ever %v", total, today, ever)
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
		if tc.Malformed {
			if !errors.Is(err, ErrRunbookMalformed) || !strings.Contains(err.Error(), "infra/x.yaml") || last.Status != "denied" {
				t.Errorf("%s: err = %v, action %q; want ErrRunbookMalformed, denied", tc.Name, err, last.Status)
			}
			continue
		}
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

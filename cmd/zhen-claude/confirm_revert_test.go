// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/zhenapproval"
	"unheaded/pkg/zhenapproval/approvaltest"
)

// revertMem is memStore with the two things a revert needs: a row added,
// and an action's snapshot rows. Like the Well's store, it hands out only
// rows the executor's login wrote.
type revertMem struct {
	*memStore
	snaps []champion.SnapshotRecord
}

func (m revertMem) Enqueue(_ context.Context, c claudebridge.QueuedCall) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := c
	m.rows[c.ID] = &cp
	return nil
}

func (m revertMem) SnapshotsOfAction(_ context.Context, id int64) ([]champion.SnapshotRecord, error) {
	var out []champion.SnapshotRecord
	for _, r := range m.snaps {
		if r.ActionID == id && r.WrittenBy == execWriter {
			out = append(out, r)
		}
	}
	return out, nil
}

func withRevertStore(t *testing.T, snaps ...champion.SnapshotRecord) revertMem {
	t.Helper()
	m := withStore(t)
	rm := revertMem{memStore: m, snaps: snaps}
	prev := openConfirmStore
	openConfirmStore = func(context.Context) (confirmStore, func(), error) { return rm, func() {}, nil }
	t.Cleanup(func() { openConfirmStore = prev })
	prevID := newQueueID
	newQueueID = func() (string, error) { return testID, nil }
	t.Cleanup(func() { newQueueID = prevID })
	return rm
}

func hexSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// execRow is a snapshot row the executor wrote.
func execRow(id, action int64, path, before, after string, existed bool) champion.SnapshotRecord {
	return champion.SnapshotRecord{ID: id, ActionID: action, WrittenBy: execWriter, ResourceType: "file", ResourceID: path,
		Before: before, After: after, Existed: existed, HasExisted: true}
}

func TestConfirmCmd_Revert(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	st := withRevertStore(t,
		execRow(3, 7, path, "old", "new", true),
		// What any app_zhen login can add for the same action: not offered.
		champion.SnapshotRecord{ID: 4, ActionID: 7, WrittenBy: "app_zhen", ResourceType: "file", ResourceID: path, Before: "planted", After: "new", Existed: true, HasExisted: true},
	)
	key, pub := approverKey(t)
	t.Setenv(envApproverKey, key)
	dev := withDevice(t, approvaltest.Touch|approvaltest.PIN)
	tty := &signTTY{answer: true}
	withTTY(t, tty)
	code, out, errs := confirmRun("-daemon-root", root, "revert", "7")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	r := st.rows[testID]
	if r == nil || r.Tool != champion.RevertTool || r.SourceService != "zhen-agentd" || r.ProjectRoot != root || r.Status != "approved" {
		t.Fatalf("row %+v", r)
	}
	var args map[string]any
	if err := json.Unmarshal(r.Call, &args); err != nil {
		t.Fatal(err)
	}
	spec, err := champion.RevertArgs(args)
	want := champion.RevertSpec{ActionID: 7, SnapshotID: 3, Path: path, BeforeSHA: hexSum("old"), Existed: true, ExpectSHA: hexSum("new")}
	if err != nil || spec != want {
		t.Fatalf("signed spec %+v %v; want %+v", spec, err, want)
	}
	if _, sum, _ := champion.CanonicalCall(champion.RevertTool, args, root); sum != r.CallSHA256 {
		t.Fatal("the row's hash is not its call's")
	}
	// Shown on the signing terminal, from the signed arguments (review 3, F2).
	shown := tty.shown.String()
	for _, want := range []string{"revert:   action 7, snapshot 3", path, "now:      sha256 " + hexSum("new"), "becomes:  sha256 " + hexSum("old")} {
		if !strings.Contains(shown, want) {
			t.Errorf("not on the terminal: %s\n%s", want, shown)
		}
	}
	if strings.Contains(shown, hexSum("planted")) {
		t.Error("the planted row was shown")
	}
	a := zhenapproval.Approval{ID: testID, SourceService: "zhen-agentd", EmittedBy: r.EmittedBy, ProjectRoot: root, Tool: champion.RevertTool,
		CallSHA256: r.CallSHA256, ApprovedBy: "stevie@test", SignedAt: st.at, Deployment: "kingdom-test-01"}
	ap := &zhenapproval.Approver{Key: pub, Devices: zhenapproval.DeviceKeys{dev.Public}}
	if err := ap.Verify(a, st.sigs[testID], st.dsigs[testID], time.Now(), time.Minute); err != nil {
		t.Fatalf("both signatures over the revert row: %v", err)
	}
}

func TestConfirmCmd_RevertRefuses(t *testing.T) {
	root := t.TempDir()
	for name, c := range map[string]struct {
		args []string
		code int
	}{
		"unknown action":          {[]string{"revert", "99"}, 1},
		"outside the root":        {[]string{"revert", "8"}, 1},
		"not a file":              {[]string{"revert", "9"}, 1},
		"ambiguous old row":       {[]string{"revert", "10"}, 1},
		"only app_zhen's row":     {[]string{"revert", "11"}, 1},
		"two executor rows":       {[]string{"revert", "12"}, 1},
		"not a number":            {[]string{"revert", "7x"}, 2},
		"zero":                    {[]string{"revert", "0"}, 2},
		"leading zero":            {[]string{"revert", "07"}, 2},
		"two ids":                 {[]string{"revert", "7", "8"}, 2},
		"no approver key set":     {[]string{"revert", "7"}, 1},
		"signing refused at once": {[]string{"-daemon-root", "/", "revert", "7"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			st := withRevertStore(t,
				execRow(1, 7, filepath.Join(root, "a"), "old", "new", true),
				execRow(2, 8, "/etc/x", "old", "new", true),
				champion.SnapshotRecord{ID: 3, ActionID: 9, WrittenBy: execWriter, ResourceType: "kanban_task", ResourceID: "1", Before: "{}", After: "{}"},
				champion.SnapshotRecord{ID: 4, ActionID: 10, WrittenBy: execWriter, ResourceType: "file", ResourceID: filepath.Join(root, "b"), After: "new"},
				champion.SnapshotRecord{ID: 5, ActionID: 11, WrittenBy: "app_zhen", ResourceType: "file", ResourceID: filepath.Join(root, "c"), Before: "x", After: "y", Existed: true, HasExisted: true},
				execRow(6, 12, filepath.Join(root, "d"), "old", "new", true),
				execRow(7, 12, filepath.Join(root, "d"), "new", "newer", true),
			)
			if name != "no approver key set" {
				key, _ := approverKey(t)
				t.Setenv(envApproverKey, key)
			} else {
				t.Setenv(envApproverKey, "")
			}
			withTTY(t, &signTTY{answer: true})
			args := c.args
			if args[0] != "-daemon-root" {
				args = append([]string{"-daemon-root", root}, args...)
			}
			code, _, errs := confirmRun(args...)
			if code != c.code {
				t.Fatalf("exit %d, want %d: %s", code, c.code, errs)
			}
			if len(st.rows) != 0 {
				t.Fatalf("queued %d rows", len(st.rows))
			}
		})
	}
}

// The unsigned approve never runs a revert row, whatever root it is given;
// and -for-daemon approve does not sign a revert row found in the queue,
// which any app_zhen login could have written (review 3, F2).
func TestConfirmCmd_ApproveRefusesRevert(t *testing.T) {
	root := t.TempDir()
	spec := champion.RevertSpec{ActionID: 7, SnapshotID: 3, Path: filepath.Join(root, "a"), BeforeSHA: hexSum("old"), Existed: true, ExpectSHA: hexSum("new")}
	args := spec.Args()
	_, sum, _ := champion.CanonicalCall(champion.RevertTool, args, root)
	raw, _ := json.Marshal(args)
	row := func() *claudebridge.QueuedCall {
		return &claudebridge.QueuedCall{ID: testID, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), SourceService: "zhen-agentd",
			EmittedBy: "person/x", ProjectRoot: root, Tool: champion.RevertTool, Call: raw, CallSHA256: sum, Status: "pending"}
	}
	withStore(t, row())
	code, _, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code == 0 || !strings.Contains(errs, "signed and run by zhen-agentd") {
		t.Fatalf("%d %s", code, errs)
	}
	st := withStore(t, row())
	key, _ := approverKey(t)
	t.Setenv(envApproverKey, key)
	withDevice(t, approvaltest.Touch|approvaltest.PIN)
	withTTY(t, &signTTY{answer: true})
	code, _, errs = confirmRun("-for-daemon", "approve", testID)
	if code == 0 || !strings.Contains(errs, "only as `zhen-claude confirm revert") || st.rows[testID].Status != "pending" {
		t.Fatalf("%d %s %s", code, errs, st.rows[testID].Status)
	}
}

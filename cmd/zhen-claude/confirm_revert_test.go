// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
// and snapshots to read.
type revertMem struct {
	*memStore
	snaps map[int64]champion.SnapshotRecord
}

func (m revertMem) Enqueue(_ context.Context, c claudebridge.QueuedCall) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := c
	m.rows[c.ID] = &cp
	return nil
}

func (m revertMem) GetSnapshotRecord(_ context.Context, id int64) (champion.SnapshotRecord, error) {
	r, ok := m.snaps[id]
	if !ok {
		return champion.SnapshotRecord{}, errors.New("no rows in result set")
	}
	return r, nil
}

func withRevertStore(t *testing.T, snaps map[int64]champion.SnapshotRecord) revertMem {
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

func TestConfirmCmd_Revert(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	st := withRevertStore(t, map[int64]champion.SnapshotRecord{
		7: {ResourceType: "file", ResourceID: path, Before: "old", After: "new", Existed: true, HasExisted: true},
	})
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
	if id, expect, err := champion.RevertArgs(args); err != nil || id != 7 || expect != hexSum("new") {
		t.Fatalf("call %v: %d %q %v", args, id, expect, err)
	}
	if _, sum, _ := champion.CanonicalCall(champion.RevertTool, args, root); sum != r.CallSHA256 {
		t.Fatal("the row's hash is not its call's")
	}
	// Shown before signing: the path and both hashes.
	for _, want := range []string{path, hexSum("new"), hexSum("old")} {
		if !strings.Contains(out, want) {
			t.Errorf("not shown: %s\n%s", want, out)
		}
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
		"unknown action":      {[]string{"revert", "99"}, 1},
		"outside the root":    {[]string{"revert", "8"}, 1},
		"not a file":          {[]string{"revert", "9"}, 1},
		"ambiguous old row":   {[]string{"revert", "10"}, 1},
		"not a number":        {[]string{"revert", "7x"}, 2},
		"zero":                {[]string{"revert", "0"}, 2},
		"leading zero":        {[]string{"revert", "07"}, 2},
		"two ids":             {[]string{"revert", "7", "8"}, 2},
		"no approver key set": {[]string{"revert", "7"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			st := withRevertStore(t, map[int64]champion.SnapshotRecord{
				7:  {ResourceType: "file", ResourceID: filepath.Join(root, "a"), Before: "old", After: "new", Existed: true, HasExisted: true},
				8:  {ResourceType: "file", ResourceID: "/etc/x", Before: "old", After: "new", Existed: true, HasExisted: true},
				9:  {ResourceType: "kanban_task", ResourceID: "1", Before: "{}", After: "{}"},
				10: {ResourceType: "file", ResourceID: filepath.Join(root, "b"), After: "new"},
			})
			if name != "no approver key set" {
				key, _ := approverKey(t)
				t.Setenv(envApproverKey, key)
			} else {
				t.Setenv(envApproverKey, "")
			}
			withTTY(t, &signTTY{answer: true})
			code, _, errs := confirmRun(append([]string{"-daemon-root", root}, c.args...)...)
			if code != c.code {
				t.Fatalf("exit %d, want %d: %s", code, c.code, errs)
			}
			if len(st.rows) != 0 {
				t.Fatalf("queued %d rows", len(st.rows))
			}
		})
	}
}

// The unsigned approve never runs a revert row, whatever root it is given.
func TestConfirmCmd_ApproveRefusesRevert(t *testing.T) {
	root := t.TempDir()
	args := map[string]any{"action_id": float64(7)}
	_, sum, _ := champion.CanonicalCall(champion.RevertTool, args, root)
	raw, _ := json.Marshal(args)
	withStore(t, &claudebridge.QueuedCall{ID: testID, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), SourceService: "zhen-agentd",
		EmittedBy: "person/x", ProjectRoot: root, Tool: champion.RevertTool, Call: raw, CallSHA256: sum, Status: "pending"})
	code, _, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code == 0 || !strings.Contains(errs, "signed and run by zhen-agentd") {
		t.Fatalf("%d %s", code, errs)
	}
}

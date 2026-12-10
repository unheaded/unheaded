// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package champion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// memSnaps keeps whole snapshot records, metadata included, as the Well
// does (pgstore), so a revert can be tested end to end.
type memSnaps struct {
	mu   sync.Mutex
	recs map[int64]SnapshotRecord
	fail error
}

func newMemSnaps() *memSnaps { return &memSnaps{recs: map[int64]SnapshotRecord{}} }

func (m *memSnaps) SaveSnapshot(_ context.Context, actionID int64, resourceType, resourceID, before, after string, metadata map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.recs[actionID] = NewSnapshotRecord(resourceType, resourceID, before, after, metadata)
	return nil
}

func (m *memSnaps) GetSnapshotRecord(_ context.Context, actionID int64) (SnapshotRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[actionID]
	if !ok {
		return SnapshotRecord{}, errors.New("no snapshot")
	}
	return r, nil
}

func (m *memSnaps) put(actionID int64, r SnapshotRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recs[actionID] = r
}

func revertRig(t *testing.T) (*Champion, string, *memSnaps, *mockStore) {
	t.Helper()
	requireOpenat2(t)
	dir := t.TempDir()
	store := &mockStore{}
	c, err := New(Config{ProjectRoot: dir}, store)
	if err != nil {
		t.Fatal(err)
	}
	snaps := newMemSnaps()
	c.WithSnapshotStore(snaps)
	return c, dir, snaps, store
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func readOrAbsent(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return "<absent>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// lastAction is the newest audit row.
func lastAction(s *mockStore) Action {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.actions[len(s.actions)-1]
}

func TestSnapshotRecordsExisted(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	ctx := context.Background()
	newFile := filepath.Join(dir, "sub", "new.txt")
	if err := c.WriteFile(ctx, newFile, "fresh"); err != nil {
		t.Fatal(err)
	}
	over := filepath.Join(dir, "over.txt")
	if err := os.WriteFile(over, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, over, "new"); err != nil {
		t.Fatal(err)
	}
	if err := c.PatchFile(ctx, over, "new", "patched"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{1: false, 2: true, 3: true} {
		r, err := snaps.GetSnapshotRecord(ctx, id)
		if err != nil {
			t.Fatalf("action %d: %v", id, err)
		}
		if !r.HasExisted || r.Existed != want {
			t.Errorf("action %d: existed=%v has=%v; want existed=%v", id, r.Existed, r.HasExisted, want)
		}
	}
}

func TestRevertRestores(t *testing.T) {
	c, dir, _, store := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, f, "new"); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 1, ""); err != nil {
		t.Fatalf("RevertAction = %v", err)
	}
	if got := readOrAbsent(t, f); got != "old" {
		t.Fatalf("file %q after revert; want old", got)
	}
	fi, err := os.Stat(f)
	if err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v %v; want 0640", fi.Mode().Perm(), err)
	}
	if a := lastAction(store); a.ActionType != "file.revert" || a.Status != "completed" {
		t.Fatalf("audit row %s %s", a.ActionType, a.Status)
	}
}

func TestRevertDeletesNewFile(t *testing.T) {
	c, dir, _, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "d", "made.txt")
	if err := c.WriteFile(ctx, f, "made"); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 1, sha("made")); err != nil {
		t.Fatalf("RevertAction = %v", err)
	}
	if got := readOrAbsent(t, f); got != "<absent>" {
		t.Fatalf("file %q after revert of its creation", got)
	}
	if fi, err := os.Stat(filepath.Dir(f)); err != nil || !fi.IsDir() {
		t.Fatalf("directory gone: %v", err)
	}
}

func TestRevertRefusesChangedFile(t *testing.T) {
	c, dir, _, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, f, "new"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte("by hand"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 1, ""); !errors.Is(err, ErrRevertStale) {
		t.Fatalf("RevertAction = %v; want ErrRevertStale", err)
	}
	if got := readOrAbsent(t, f); got != "by hand" {
		t.Fatalf("file %q; a refused revert touched it", got)
	}
}

func TestRevertRefusesWrongExpect(t *testing.T) {
	c, dir, _, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, f, "new"); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 1, sha("something else")); !errors.Is(err, ErrRevertStale) {
		t.Fatalf("RevertAction = %v; want ErrRevertStale", err)
	}
	if got := readOrAbsent(t, f); got != "new" {
		t.Fatalf("file %q; a refused revert touched it", got)
	}
}

func TestRevertRefusesAmbiguous(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("after"), 0o640); err != nil {
		t.Fatal(err)
	}
	// A row from before the existed flag: an empty before cannot say
	// whether the file was absent or empty.
	snaps.put(9, SnapshotRecord{ResourceType: "file", ResourceID: f, Before: "", After: "after"})
	if err := c.RevertAction(ctx, 9, ""); !errors.Is(err, ErrRevertAmbiguous) {
		t.Fatalf("RevertAction = %v; want ErrRevertAmbiguous", err)
	}
	if got := readOrAbsent(t, f); got != "after" {
		t.Fatalf("file %q; a refused revert touched it", got)
	}
	// The same old row with a non-empty before is not ambiguous: the file
	// was there.
	snaps.put(10, SnapshotRecord{ResourceType: "file", ResourceID: f, Before: "was", After: "after"})
	if err := c.RevertAction(ctx, 10, ""); err != nil {
		t.Fatalf("old row with a before: %v", err)
	}
	if got := readOrAbsent(t, f); got != "was" {
		t.Fatalf("file %q; want was", got)
	}
}

func TestRevertSnapshotFirst(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, f, "new"); err != nil {
		t.Fatal(err)
	}
	snaps.mu.Lock()
	snaps.fail = errors.New("store down")
	snaps.mu.Unlock()
	if err := c.RevertAction(ctx, 1, ""); err == nil {
		t.Fatal("revert ran with no snapshot of itself")
	}
	if got := readOrAbsent(t, f); got != "new" {
		t.Fatalf("file %q; a revert that could not snapshot touched it", got)
	}
}

func TestRevertStaysInRoot(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	ctx := context.Background()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("after"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	cases := map[int64]string{
		1: victim,
		2: dir + "/../" + filepath.Base(outside) + "/victim.txt",
		3: filepath.Join(dir, "link", "victim.txt"),
		4: "relative.txt",
	}
	for id, p := range cases {
		snaps.put(id, SnapshotRecord{ResourceType: "file", ResourceID: p, Before: "evil", After: "after", Existed: true, HasExisted: true})
		if err := c.RevertAction(ctx, id, ""); err == nil {
			t.Errorf("revert of %q was allowed", p)
		}
	}
	if got := readOrAbsent(t, victim); got != "after" {
		t.Fatalf("file outside the root is %q", got)
	}
	// The removal path too.
	snaps.put(5, SnapshotRecord{ResourceType: "file", ResourceID: filepath.Join(dir, "link", "victim.txt"), After: "after", HasExisted: true})
	if err := c.RevertAction(ctx, 5, ""); err == nil {
		t.Error("a revert removed through a symlink")
	}
	if got := readOrAbsent(t, victim); got != "after" {
		t.Fatalf("file outside the root is %q", got)
	}
	// A path inside the root on a denied pattern: only the validator
	// knows it, so a snapshot row naming it must not be written through.
	envFile := filepath.Join(dir, ".env")
	if err := os.WriteFile(envFile, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	snaps.put(7, SnapshotRecord{ResourceType: "file", ResourceID: envFile, Before: "planted", After: "after", Existed: true, HasExisted: true})
	if err := c.RevertAction(ctx, 7, ""); err == nil {
		t.Error("a revert wrote a denied path")
	}
	if got := readOrAbsent(t, envFile); got != "after" {
		t.Fatalf("denied file is %q", got)
	}
	// A record that is not a file is refused.
	snaps.put(6, SnapshotRecord{ResourceType: "kanban_task", ResourceID: "1", Before: "x", After: "y", Existed: true, HasExisted: true})
	if err := c.RevertAction(ctx, 6, ""); err == nil {
		t.Error("a kanban snapshot was reverted as a file")
	}
}

func TestRevertTwice(t *testing.T) {
	c, dir, _, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, f, "new"); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 1, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 1, ""); !errors.Is(err, ErrRevertStale) {
		t.Fatalf("second revert = %v; want ErrRevertStale", err)
	}
	if got := readOrAbsent(t, f); got != "old" {
		t.Fatalf("file %q", got)
	}
}

func TestRevertOfRevert(t *testing.T) {
	c, dir, _, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, f, "new"); err != nil { // action 1
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 1, ""); err != nil { // action 2
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 2, ""); err != nil { // action 3
		t.Fatalf("revert of the revert = %v", err)
	}
	if got := readOrAbsent(t, f); got != "new" {
		t.Fatalf("file %q; want the write's bytes back", got)
	}
	// And of a revert that deleted a created file: the file comes back.
	g := filepath.Join(dir, "made.txt")
	if err := c.WriteFile(ctx, g, "made"); err != nil { // action 4
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 4, ""); err != nil { // action 5, deletes
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 5, ""); err != nil { // action 6, recreates
		t.Fatalf("revert of a deleting revert = %v", err)
	}
	if got := readOrAbsent(t, g); got != "made" {
		t.Fatalf("file %q; want made", got)
	}
	// The deleted file reappearing by hand makes the deleting revert stale.
	if err := c.RevertAction(ctx, 4, ""); err != nil { // action 7, deletes again
		t.Fatal(err)
	}
	if err := os.WriteFile(g, []byte("by hand"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 7, ""); !errors.Is(err, ErrRevertStale) {
		t.Fatalf("revert over a file made by hand = %v; want ErrRevertStale", err)
	}
	if got := readOrAbsent(t, g); got != "by hand" {
		t.Fatalf("file %q", got)
	}
}

func TestRevertAudited(t *testing.T) {
	c, dir, snaps, store := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, f, "new"); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, 1, ""); err != nil {
		t.Fatal(err)
	}
	if a := lastAction(store); a.ActionType != "file.revert" || a.Status != "completed" || !strings.Contains(a.Intent, "action 1") {
		t.Fatalf("success row %+v", a)
	}
	snaps.put(20, SnapshotRecord{ResourceType: "file", ResourceID: f, After: "after"})
	refusals := []func() error{
		func() error { return c.RevertAction(ctx, 1, "") },   // stale
		func() error { return c.RevertAction(ctx, 99, "") },  // no snapshot
		func() error { return c.RevertAction(ctx, 20, "") },  // ambiguous
		func() error { return c.RevertAction(ctx, -1, "") },  // bad id
		func() error { return c.RevertAction(ctx, 1, "zz") }, // malformed expect
	}
	for i, r := range refusals {
		n := len(store.actions)
		if err := r(); err == nil {
			t.Fatalf("refusal %d returned nil", i)
		}
		if len(store.actions) != n+1 {
			t.Fatalf("refusal %d wrote %d audit rows; want 1", i, len(store.actions)-n)
		}
		if a := lastAction(store); a.ActionType != "file.revert" || a.Status != "failed" || a.Error == "" {
			t.Fatalf("refusal %d row %+v", i, a)
		}
	}
}

func TestRevertArgsStrict(t *testing.T) {
	good := sha("x")
	for name, args := range map[string]map[string]any{
		"no id":         {"expect_sha256": good},
		"zero":          {"action_id": float64(0)},
		"negative":      {"action_id": float64(-3)},
		"fraction":      {"action_id": 1.5},
		"too big":       {"action_id": float64(1<<53) * 2},
		"string id":     {"action_id": "7"},
		"short hash":    {"action_id": float64(7), "expect_sha256": "abc"},
		"upper hash":    {"action_id": float64(7), "expect_sha256": strings.ToUpper(good)},
		"unknown field": {"action_id": float64(7), "path": "/etc/passwd"},
	} {
		if _, _, err := RevertArgs(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	id, expect, err := RevertArgs(map[string]any{"action_id": float64(7), "expect_sha256": good})
	if err != nil || id != 7 || expect != good {
		t.Fatalf("%d %q %v", id, expect, err)
	}
	if id, expect, err := RevertArgs(map[string]any{"action_id": float64(9)}); err != nil || id != 9 || expect != "" {
		t.Fatalf("%d %q %v", id, expect, err)
	}
}

// A revert reaches the files only from a signed queue row: no model is
// offered it, Dispatch does not know it, no pending token is made for it,
// and only the queue principal confirms it.
func TestRevertQueueOnly(t *testing.T) {
	c, dir, _, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(ctx, f, "new"); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"action_id": float64(1), "expect_sha256": sha("new")}
	if _, err := c.Dispatch(ctx, ToolCall{Name: RevertTool, Args: args, EmittedBy: "llama/m"}); err == nil {
		t.Fatal("Dispatch ran a revert")
	}
	if _, err := c.PendingCallFor(ToolCall{Name: RevertTool, Args: args, Principal: "ui:stevie"}, time.Minute); !errors.Is(err, ErrRevertQueueOnly) {
		t.Fatalf("PendingCallFor = %v", err)
	}
	p := PendingCall{Tool: RevertTool, Args: args, ProjectRoot: dir, ExpiresAt: time.Now().Add(time.Minute)}
	_, sum, err := CanonicalCall(RevertTool, args, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, by := range []string{"ui:stevie", "tty:stevie", "agent:x"} {
		if _, err := c.ConfirmCall(ctx, p, sum, by); err == nil {
			t.Fatalf("%s confirmed a revert", by)
		}
	}
	if got := readOrAbsent(t, f); got != "new" {
		t.Fatalf("file %q", got)
	}
	if _, err := c.ConfirmCall(ctx, p, sum, QueuePrincipal); err != nil {
		t.Fatalf("queue confirm = %v", err)
	}
	if got := readOrAbsent(t, f); got != "old" {
		t.Fatalf("file %q after the queue confirmed the revert", got)
	}
	prov, err := NewToolProvider(c, "x")
	if err != nil {
		t.Fatal(err)
	}
	tools, err := prov.Tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == RevertTool {
			t.Error("revert_action offered to models")
		}
	}
	if dispatchable[RevertTool] || MutatingTools[RevertTool] && !ConfirmableTools[RevertTool] {
		t.Error("revert_action registered where a model reaches it")
	}
}

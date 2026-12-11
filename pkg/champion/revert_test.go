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

// memSnaps keeps whole snapshot rows, metadata included, numbered as the
// Well numbers them, so a revert can be tested end to end. trusted, when
// set, is the writer GetSnapshotRecord accepts, as pgstore.RequireWriter.
type memSnaps struct {
	mu      sync.Mutex
	recs    map[int64]SnapshotRecord
	next    int64
	writer  string // the writer stamped on rows SaveSnapshot adds
	trusted string
	fail    error
}

func newMemSnaps() *memSnaps {
	return &memSnaps{recs: map[int64]SnapshotRecord{}, writer: "app_zhen_exec"}
}

func (m *memSnaps) SaveSnapshot(_ context.Context, actionID int64, resourceType, resourceID, before, after string, metadata map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.next++
	r := NewSnapshotRecord(resourceType, resourceID, before, after, metadata)
	r.ID, r.ActionID, r.WrittenBy = m.next, actionID, m.writer
	m.recs[m.next] = r
	return nil
}

func (m *memSnaps) GetSnapshotRecord(_ context.Context, id int64) (SnapshotRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[id]
	if !ok {
		return SnapshotRecord{}, errors.New("no snapshot")
	}
	if m.trusted != "" && r.WrittenBy != m.trusted {
		return SnapshotRecord{}, errors.New("not trusted")
	}
	return r, nil
}

// put adds a hand-written row (what any app_zhen login can insert) and
// returns its id.
func (m *memSnaps) put(r SnapshotRecord) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	r.ID = m.next
	if r.WrittenBy == "" {
		r.WrittenBy = "app_zhen"
	}
	m.recs[m.next] = r
	return m.next
}

// ofAction is the first row of an action, as `zhen-claude confirm revert`
// picks it.
func (m *memSnaps) ofAction(t *testing.T, actionID int64) SnapshotRecord {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := int64(1); id <= m.next; id++ {
		if r, ok := m.recs[id]; ok && r.ActionID == actionID {
			return r
		}
	}
	t.Fatalf("no snapshot of action %d", actionID)
	return SnapshotRecord{}
}

// spec is what the person would sign for action actionID now.
func (m *memSnaps) spec(t *testing.T, actionID int64) RevertSpec {
	t.Helper()
	s, err := SpecFor(m.ofAction(t, actionID))
	if err != nil {
		t.Fatal(err)
	}
	return s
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

// writeOver makes f hold "old", then writes "new" over it; returns the
// write's action id.
func writeOver(t *testing.T, c *Champion, f string) int64 {
	t.Helper()
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(context.Background(), f, "new"); err != nil {
		t.Fatal(err)
	}
	return lastAction(c.store.(*mockStore)).ID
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
		r := snaps.ofAction(t, id)
		if !r.HasExisted || r.Existed != want || r.ActionID != id {
			t.Errorf("action %d: %+v; want existed=%v", id, r, want)
		}
	}
}

func TestRevertRestores(t *testing.T) {
	c, dir, snaps, store := revertRig(t)
	f := filepath.Join(dir, "a.txt")
	id := writeOver(t, c, f)
	if err := c.RevertAction(context.Background(), snaps.spec(t, id)); err != nil {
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
	c, dir, snaps, store := revertRig(t)
	f := filepath.Join(dir, "d", "made.txt")
	if err := c.WriteFile(context.Background(), f, "made"); err != nil {
		t.Fatal(err)
	}
	s := snaps.spec(t, lastAction(store).ID)
	if s.Existed || s.BeforeSHA != sha("") || s.ExpectSHA != sha("made") {
		t.Fatalf("spec %+v", s)
	}
	if err := c.RevertAction(context.Background(), s); err != nil {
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
	c, dir, snaps, _ := revertRig(t)
	f := filepath.Join(dir, "a.txt")
	id := writeOver(t, c, f)
	if err := os.WriteFile(f, []byte("by hand"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(context.Background(), snaps.spec(t, id)); !errors.Is(err, ErrRevertStale) {
		t.Fatalf("RevertAction = %v; want ErrRevertStale", err)
	}
	if got := readOrAbsent(t, f); got != "by hand" {
		t.Fatalf("file %q; a refused revert touched it", got)
	}
}

// Every part of the signed spec is checked against the row: change any one
// and nothing is written.
func TestRevertRefusesASpecTheRowDoesNotMatch(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	f := filepath.Join(dir, "a.txt")
	id := writeOver(t, c, f)
	other := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(other, []byte("new"), 0o640); err != nil {
		t.Fatal(err)
	}
	good := snaps.spec(t, id)
	for name, edit := range map[string]func(*RevertSpec){
		"another action":   func(s *RevertSpec) { s.ActionID++ },
		"another path":     func(s *RevertSpec) { s.Path = other },
		"another before":   func(s *RevertSpec) { s.BeforeSHA = sha("evil") },
		"existed flipped":  func(s *RevertSpec) { s.Existed = false; s.BeforeSHA = sha("") },
		"absent claimed":   func(s *RevertSpec) { s.Absent, s.ExpectSHA = true, "" },
		"another now":      func(s *RevertSpec) { s.ExpectSHA = sha("something else") },
		"no snapshot":      func(s *RevertSpec) { s.SnapshotID = 999 },
		"relative path":    func(s *RevertSpec) { s.Path = "a.txt" },
		"dot dot path":     func(s *RevertSpec) { s.Path = dir + "/x/../a.txt" },
		"both now forms":   func(s *RevertSpec) { s.Absent = true },
		"neither now form": func(s *RevertSpec) { s.ExpectSHA = "" },
	} {
		s := good
		edit(&s)
		if err := c.RevertAction(context.Background(), s); err == nil {
			t.Errorf("%s: revert ran", name)
		}
		if got := readOrAbsent(t, f); got != "new" {
			t.Fatalf("%s: file %q", name, got)
		}
		if got := readOrAbsent(t, other); got != "new" {
			t.Fatalf("%s: other file %q", name, got)
		}
	}
}

// Review 3, F1: rows written for the same action after the person signed
// (or before it, by another login) change nothing; a store that trusts one
// writer refuses a row another login wrote.
func TestRevertIgnoresOtherRowsOfTheAction(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	f := filepath.Join(dir, "a.txt")
	id := writeOver(t, c, f)
	signed := snaps.spec(t, id)
	// The attacker's row: same action, chosen before, the file's current
	// bytes as after.
	evil := snaps.put(SnapshotRecord{ActionID: id, ResourceType: "file", ResourceID: f, Before: "planted", After: "new", Existed: true, HasExisted: true})
	if err := c.RevertAction(context.Background(), signed); err != nil {
		t.Fatalf("signed revert = %v", err)
	}
	if got := readOrAbsent(t, f); got != "old" {
		t.Fatalf("file %q; want the write's own before", got)
	}
	// A spec naming the attacker's row is refused by a store that trusts
	// only the executor's login.
	if err := os.WriteFile(f, []byte("new"), 0o640); err != nil {
		t.Fatal(err)
	}
	snaps.trusted = "app_zhen_exec"
	s := signed
	s.SnapshotID, s.BeforeSHA = evil, sha("planted")
	if err := c.RevertAction(context.Background(), s); err == nil {
		t.Fatal("a row app_zhen wrote was reverted")
	}
	if got := readOrAbsent(t, f); got != "new" {
		t.Fatalf("file %q", got)
	}
}

func TestRevertRefusesAmbiguous(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("after"), 0o640); err != nil {
		t.Fatal(err)
	}
	// A row from before the existed flag: an empty before cannot say
	// whether the file was absent or empty.
	old := snaps.put(SnapshotRecord{ActionID: 9, ResourceType: "file", ResourceID: f, Before: "", After: "after"})
	if _, err := SpecFor(snaps.recs[old]); !errors.Is(err, ErrRevertAmbiguous) {
		t.Fatalf("SpecFor = %v", err)
	}
	s := RevertSpec{ActionID: 9, SnapshotID: old, Path: f, BeforeSHA: sha(""), Existed: true, ExpectSHA: sha("after")}
	if err := c.RevertAction(context.Background(), s); !errors.Is(err, ErrRevertAmbiguous) {
		t.Fatalf("RevertAction = %v; want ErrRevertAmbiguous", err)
	}
	if got := readOrAbsent(t, f); got != "after" {
		t.Fatalf("file %q; a refused revert touched it", got)
	}
	// The same old row with a non-empty before is not ambiguous: the file
	// was there.
	was := snaps.put(SnapshotRecord{ActionID: 10, ResourceType: "file", ResourceID: f, Before: "was", After: "after"})
	s, err := SpecFor(snaps.recs[was])
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(context.Background(), s); err != nil {
		t.Fatalf("old row with a before: %v", err)
	}
	if got := readOrAbsent(t, f); got != "was" {
		t.Fatalf("file %q; want was", got)
	}
}

func TestRevertSnapshotFirst(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	f := filepath.Join(dir, "a.txt")
	id := writeOver(t, c, f)
	s := snaps.spec(t, id)
	snaps.mu.Lock()
	snaps.fail = errors.New("store down")
	snaps.mu.Unlock()
	if err := c.RevertAction(context.Background(), s); err == nil {
		t.Fatal("revert ran with no snapshot of itself")
	}
	if got := readOrAbsent(t, f); got != "new" {
		t.Fatalf("file %q; a revert that could not snapshot touched it", got)
	}
}

// The size cap holds for what a revert puts back (review 3, F4).
func TestRevertSizeCap(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	f := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(f, []byte("small"), 0o640); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", MaxWriteBytes+1)
	id := snaps.put(SnapshotRecord{ActionID: 5, ResourceType: "file", ResourceID: f, Before: big, After: "small", Existed: true, HasExisted: true})
	s, err := SpecFor(snaps.recs[id])
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(context.Background(), s); !errors.Is(err, ErrWriteTooLarge) {
		t.Fatalf("RevertAction = %v; want ErrWriteTooLarge", err)
	}
	if got := readOrAbsent(t, f); got != "small" {
		t.Fatal("an oversized revert wrote")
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
	for _, p := range []string{victim, filepath.Join(dir, "link", "victim.txt")} {
		id := snaps.put(SnapshotRecord{ActionID: 1, ResourceType: "file", ResourceID: p, Before: "evil", After: "after", Existed: true, HasExisted: true})
		s, err := SpecFor(snaps.recs[id])
		if err != nil {
			t.Fatal(err)
		}
		if err := c.RevertAction(ctx, s); err == nil {
			t.Errorf("revert of %q was allowed", p)
		}
	}
	if got := readOrAbsent(t, victim); got != "after" {
		t.Fatalf("file outside the root is %q", got)
	}
	// The removal path too.
	id := snaps.put(SnapshotRecord{ActionID: 2, ResourceType: "file", ResourceID: filepath.Join(dir, "link", "victim.txt"), After: "after", HasExisted: true})
	s, err := SpecFor(snaps.recs[id])
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, s); err == nil {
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
	id = snaps.put(SnapshotRecord{ActionID: 3, ResourceType: "file", ResourceID: envFile, Before: "planted", After: "after", Existed: true, HasExisted: true})
	s, err = SpecFor(snaps.recs[id])
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, s); err == nil {
		t.Error("a revert wrote a denied path")
	}
	if got := readOrAbsent(t, envFile); got != "after" {
		t.Fatalf("denied file is %q", got)
	}
	// A record that is not a file is refused.
	id = snaps.put(SnapshotRecord{ActionID: 4, ResourceType: "kanban_task", ResourceID: "1", Before: "x", After: "y", Existed: true, HasExisted: true})
	if _, err := SpecFor(snaps.recs[id]); err == nil {
		t.Error("SpecFor took a kanban snapshot")
	}
	s = RevertSpec{ActionID: 4, SnapshotID: id, Path: filepath.Join(dir, "1"), BeforeSHA: sha("x"), Existed: true, ExpectSHA: sha("y")}
	if err := c.RevertAction(ctx, s); err == nil {
		t.Error("a kanban snapshot was reverted as a file")
	}
}

func TestRevertTwice(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	f := filepath.Join(dir, "a.txt")
	id := writeOver(t, c, f)
	s := snaps.spec(t, id)
	if err := c.RevertAction(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(context.Background(), s); !errors.Is(err, ErrRevertStale) {
		t.Fatalf("second revert = %v; want ErrRevertStale", err)
	}
	if got := readOrAbsent(t, f); got != "old" {
		t.Fatalf("file %q", got)
	}
}

func TestRevertOfRevert(t *testing.T) {
	c, dir, snaps, store := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	id := writeOver(t, c, f)
	if err := c.RevertAction(ctx, snaps.spec(t, id)); err != nil {
		t.Fatal(err)
	}
	rev := lastAction(store).ID
	if err := c.RevertAction(ctx, snaps.spec(t, rev)); err != nil {
		t.Fatalf("revert of the revert = %v", err)
	}
	if got := readOrAbsent(t, f); got != "new" {
		t.Fatalf("file %q; want the write's bytes back", got)
	}
	// And of a revert that deleted a created file: the file comes back.
	g := filepath.Join(dir, "made.txt")
	if err := c.WriteFile(ctx, g, "made"); err != nil {
		t.Fatal(err)
	}
	made := lastAction(store).ID
	if err := c.RevertAction(ctx, snaps.spec(t, made)); err != nil { // deletes
		t.Fatal(err)
	}
	del := lastAction(store).ID
	ds := snaps.spec(t, del)
	if !ds.Absent || ds.ExpectSHA != "" || !ds.Existed {
		t.Fatalf("deleting revert's spec %+v", ds)
	}
	if err := c.RevertAction(ctx, ds); err != nil { // recreates
		t.Fatalf("revert of a deleting revert = %v", err)
	}
	if got := readOrAbsent(t, g); got != "made" {
		t.Fatalf("file %q; want made", got)
	}
	// The write's own revert again (the file holds "made" again), and then
	// the deleted file reappearing by hand makes that deleting revert stale.
	if err := c.RevertAction(ctx, snaps.spec(t, made)); err != nil {
		t.Fatalf("the write's revert, second time = %v", err)
	}
	again := lastAction(store).ID
	if err := os.WriteFile(g, []byte("by hand"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.RevertAction(ctx, snaps.spec(t, again)); !errors.Is(err, ErrRevertStale) {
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
	id := writeOver(t, c, f)
	s := snaps.spec(t, id)
	if err := c.RevertAction(ctx, s); err != nil {
		t.Fatal(err)
	}
	if a := lastAction(store); a.ActionType != "file.revert" || a.Status != "completed" || !strings.Contains(a.Intent, "action 1 (snapshot 1)") {
		t.Fatalf("success row %+v", a)
	}
	bad := s
	bad.SnapshotID = 99
	refusals := []func() error{
		func() error { return c.RevertAction(ctx, s) },            // stale
		func() error { return c.RevertAction(ctx, bad) },          // no snapshot
		func() error { return c.RevertAction(ctx, RevertSpec{}) }, // bad spec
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
	good := RevertSpec{ActionID: 7, SnapshotID: 3, Path: "/r/a.txt", BeforeSHA: sha("old"), Existed: true, ExpectSHA: sha("new")}
	args := good.Args()
	got, err := RevertArgs(args)
	if err != nil || got != good {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	gone := RevertSpec{ActionID: 7, SnapshotID: 3, Path: "/r/a.txt", BeforeSHA: sha("old"), Existed: true, Absent: true}
	if got, err := RevertArgs(gone.Args()); err != nil || got != gone {
		t.Fatalf("absent round trip: %+v %v", got, err)
	}
	with := func(k string, v any) map[string]any {
		a := good.Args()
		if v == nil {
			delete(a, k)
		} else {
			a[k] = v
		}
		return a
	}
	for name, a := range map[string]map[string]any{
		"no action id":     with("action_id", nil),
		"no snapshot id":   with("snapshot_id", nil),
		"no path":          with("path", nil),
		"no before":        with("before_sha256", nil),
		"no existed":       with("existed", nil),
		"no now":           with("expect_sha256", nil),
		"zero id":          with("action_id", float64(0)),
		"fraction id":      with("snapshot_id", 1.5),
		"too big id":       with("action_id", float64(1<<53)*2),
		"string id":        with("action_id", "7"),
		"short hash":       with("expect_sha256", "abc"),
		"upper hash":       with("before_sha256", strings.ToUpper(sha("old"))),
		"existed a string": with("existed", "true"),
		"absent false":     with("absent", false),
		"absent and now":   with("absent", true),
		"relative path":    with("path", "a.txt"),
		"unknown field":    with("content", "x"),
		"created, before":  with("existed", false),
	} {
		if _, err := RevertArgs(a); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A revert reaches the files only from a signed queue row: no model is
// offered it, Dispatch does not know it, no pending token is made for it,
// and only the queue principal confirms it.
func TestRevertQueueOnly(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	id := writeOver(t, c, f)
	args := snaps.spec(t, id).Args()
	if _, err := c.Dispatch(ctx, ToolCall{Name: RevertTool, Args: args, EmittedBy: "llama/m"}); err == nil {
		t.Fatal("Dispatch ran a revert")
	}
	if _, err := c.PendingCallFor(ToolCall{Name: RevertTool, Args: args, Principal: "ui:stevie"}, time.Minute); !errors.Is(err, ErrRevertQueueOnly) {
		t.Fatalf("PendingCallFor = %v", err)
	}
	// Review 3, F3: no token either.
	if _, err := c.IssuePendingConfirmation(ToolCall{Name: RevertTool, Args: args, Principal: "ui:stevie"}); !errors.Is(err, ErrRevertQueueOnly) {
		t.Fatalf("IssuePendingConfirmation = %v", err)
	}
	tok, err := c.confirms().IssuePending(ToolCall{Name: RevertTool, Args: args, Principal: "ui:stevie"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ConfirmPendingToolCall(ctx, tok, "ui:stevie"); !errors.Is(err, ErrRevertQueueOnly) {
		t.Fatalf("ConfirmPendingToolCall = %v", err)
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
	if dispatchable[RevertTool] {
		t.Error("revert_action is dispatchable")
	}
}

// A file whose name is NAME_MAX long can still be written (third review of
// the executor, F5): the temporary file beside it has a name of its own
// length.
func TestWriteLongName(t *testing.T) {
	c, dir, _, _ := revertRig(t)
	f := filepath.Join(dir, strings.Repeat("n", 255))
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteFile(context.Background(), f, "new"); err != nil {
		t.Fatalf("WriteFile = %v", err)
	}
	if got := readOrAbsent(t, f); got != "new" {
		t.Fatalf("file %q", got)
	}
}

// A setuid or setgid bit on the file a write replaces is not carried over
// (review 2026-12-07, F6; third review, F4: nothing tested it).
func TestWriteDropsSetuid(t *testing.T) {
	c, dir, _, _ := revertRig(t)
	f := filepath.Join(dir, "tool")
	if err := os.WriteFile(f, []byte("old"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f, 0o750|os.ModeSetuid|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(f); err != nil || fi.Mode()&os.ModeSetuid == 0 {
		t.Skipf("cannot set setuid here: %v", err)
	}
	if err := c.WriteFile(context.Background(), f, "new"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || fi.Mode().Perm() != 0o750 {
		t.Fatalf("mode after the write: %v", fi.Mode())
	}
}

// Each signed fact is compared on its own (fourth review, R4-1): a spec
// that differs from its row in that fact alone, everything else made to
// pass, is refused with ErrRevertMismatch and writes nothing.
func TestRevertEachSignedFactAlone(t *testing.T) {
	c, dir, snaps, _ := revertRig(t)
	ctx := context.Background()
	f := filepath.Join(dir, "a.txt")
	// existed: an empty file that existed, so the before hash is that of ""
	// either way and only the existed flag tells the cases apart.
	if err := os.WriteFile(f, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	id := snaps.put(SnapshotRecord{ActionID: 1, ResourceType: "file", ResourceID: f, Before: "", After: "x", Existed: true, HasExisted: true})
	s, err := SpecFor(snaps.recs[id])
	if err != nil {
		t.Fatal(err)
	}
	s.Existed = false
	if err := c.RevertAction(ctx, s); !errors.Is(err, ErrRevertMismatch) {
		t.Errorf("existed alone: %v", err)
	}
	// after: the file holds what the spec says, the row says otherwise.
	if err := os.WriteFile(f, []byte("y"), 0o640); err != nil {
		t.Fatal(err)
	}
	id = snaps.put(SnapshotRecord{ActionID: 2, ResourceType: "file", ResourceID: f, Before: "old", After: "x", Existed: true, HasExisted: true})
	s, err = SpecFor(snaps.recs[id])
	if err != nil {
		t.Fatal(err)
	}
	s.ExpectSHA = sha("y")
	if err := c.RevertAction(ctx, s); !errors.Is(err, ErrRevertMismatch) {
		t.Errorf("after alone: %v", err)
	}
	// absent: the file is gone as the spec says, the row left one.
	g := filepath.Join(dir, "gone.txt")
	id = snaps.put(SnapshotRecord{ActionID: 3, ResourceType: "file", ResourceID: g, Before: "old", After: "x", Existed: true, HasExisted: true})
	s, err = SpecFor(snaps.recs[id])
	if err != nil {
		t.Fatal(err)
	}
	s.Absent, s.ExpectSHA = true, ""
	if err := c.RevertAction(ctx, s); !errors.Is(err, ErrRevertMismatch) {
		t.Errorf("absent alone: %v", err)
	}
	if got := readOrAbsent(t, f); got != "y" {
		t.Fatalf("file %q", got)
	}
	if got := readOrAbsent(t, g); got != "<absent>" {
		t.Fatalf("gone file %q", got)
	}
}

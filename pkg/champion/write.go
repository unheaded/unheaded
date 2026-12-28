// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package champion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SnapshotStore persists before/after state for revertable operations.
type SnapshotStore interface {
	SaveSnapshot(ctx context.Context, actionID int64, resourceType, resourceID, before, after string, metadata map[string]string) error
	// GetSnapshotRecord returns one snapshot row, by its own id, whole. A
	// store may refuse a row it does not trust (pgstore: one written by
	// another login than the one it requires).
	GetSnapshotRecord(ctx context.Context, snapshotID int64) (SnapshotRecord, error)
}

// Snapshot metadata keys for a file change.
const (
	// snapExisted is "true" when the file was there before the change,
	// "false" when the change created it. Rows written before 2026-12-10
	// carry no such key.
	snapExisted = "existed"
	// snapAbsentAfter is "true" when the change left no file (a revert
	// that deleted the file a write had created).
	snapAbsentAfter = "absent_after"
)

// SnapshotRecord is one change's snapshot: what the resource held before
// and after it, and for a file whether it existed on each side.
type SnapshotRecord struct {
	ID           int64  // the row's own id
	ActionID     int64  // the change it belongs to
	WrittenBy    string // the login that wrote the row (pgstore, migration 067); "" when unknown
	ResourceType string
	ResourceID   string // for a file, its absolute path
	Before       string
	After        string
	Existed      bool // the file was there before the change
	HasExisted   bool // the row records Existed (older rows do not)
	AbsentAfter  bool // the change left no file
}

// NewSnapshotRecord builds a record from a stored row and its metadata.
func NewSnapshotRecord(resourceType, resourceID, before, after string, metadata map[string]string) SnapshotRecord {
	r := SnapshotRecord{ResourceType: resourceType, ResourceID: resourceID, Before: before, After: after}
	switch metadata[snapExisted] {
	case "true":
		r.Existed, r.HasExisted = true, true
	case "false":
		r.HasExisted = true
	}
	r.AbsentAfter = metadata[snapAbsentAfter] == "true"
	return r
}

// MaxWriteBytes caps what one WriteFile or PatchFile (the patched
// result) may put on disk (RT-05). The HTTP bodies are capped at 64 KiB;
// this stops runaway generation from in-process callers (agent loop,
// MCP, CLI) and keeps vendored fixtures writable. 1 MiB, the same bound
// as MaxPendingCallBytes. S-CHAMPION-HARDENING Step 50 [DECIDE]; no
// runbook calls write_file.
const MaxWriteBytes = 1 << 20

// ErrWriteTooLarge means the content is over MaxWriteBytes; nothing was written.
var ErrWriteTooLarge = errors.New("write exceeds the size cap")

// WriteFile writes content to a file within the sandbox.
// Captures a snapshot of the file's previous state for revert.
func (c *Champion) WriteFile(ctx context.Context, path, content string) error {
	start := time.Now()

	actionID, auditErr := c.logMutation(ctx, "file.write", fmt.Sprintf("Write file: %s (%d bytes)", path, len(content)), "user")
	if auditErr != nil {
		return auditErr
	}

	if len(content) > MaxWriteBytes {
		err := fmt.Errorf("%w: %d bytes, cap %d", ErrWriteTooLarge, len(content), MaxWriteBytes)
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return err
	}

	// Validate path
	if err := c.validatePath(path); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("path denied: %w", err)
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("resolve path: %w", err)
	}

	// Snapshot: capture current state (if file exists). Read through
	// the same in-kernel resolution as the write. A file no snapshot can
	// hold is refused: the write could not be reverted.
	// Only a file that is not there may be written without one (a create);
	// any other read error refuses the write, so a file the daemon cannot
	// read is never replaced with an empty snapshot (review 2026-12-07, F2).
	var before string
	existed := true
	data, err := c.readBeneath(absPath)
	switch {
	case err == nil:
		before = data
	case errors.Is(err, fs.ErrNotExist):
		existed = false
	default:
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("write file: cannot read what it would replace: %w", err)
	}

	// The snapshot first: a write that cannot be reverted is not made
	// (review 2026-12-02, M3).
	if err := c.saveSnapshot(ctx, actionID, absPath, before, content, existed, false); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return err
	}

	// Write the file: parents created and the file replaced under the
	// sandbox root fd with openat2 (safeopen_linux.go), so a symlink
	// swapped in after validatePath cannot redirect it (T-05), and a failed
	// write leaves the old file whole.
	if err := c.writeBeneath(absPath, content, true); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("write file: %w", err)
	}

	summary := fmt.Sprintf("Wrote %d bytes to %s", len(content), absPath)
	c.completeAction(ctx, actionID, "completed", summary, "", time.Since(start))
	return nil
}

// saveSnapshot keeps a change's before and after, ahead of the change, with
// whether the file existed before it and whether it leaves none. With a
// snapshot store set, a snapshot that cannot be saved stops the change.
func (c *Champion) saveSnapshot(ctx context.Context, actionID int64, absPath, before, after string, existed, absentAfter bool) error {
	if c.snapshotStore == nil || actionID <= 0 {
		return nil
	}
	meta := map[string]string{snapExisted: strconv.FormatBool(existed)}
	if absentAfter {
		meta[snapAbsentAfter] = "true"
	}
	if err := c.snapshotStore.SaveSnapshot(ctx, actionID, "file", absPath, before, after, meta); err != nil {
		return fmt.Errorf("snapshot before the write (nothing written): %w", err)
	}
	return nil
}

// PatchFile applies a find-and-replace edit to a file within the sandbox.
// Captures snapshot for revert.
func (c *Champion) PatchFile(ctx context.Context, path, oldText, newText string) error {
	return c.patchFile(ctx, path, oldText, newText, "")
}

// patchFile is PatchFile; a non-empty targetSHA is the hash the file must
// still have (an approved patch binds its target: review 2026-12-02, L3).
func (c *Champion) patchFile(ctx context.Context, path, oldText, newText, targetSHA string) error {
	start := time.Now()

	actionID, auditErr := c.logMutation(ctx, "file.patch", fmt.Sprintf("Patch file: %s", path), "user")
	if auditErr != nil {
		return auditErr
	}

	if err := c.validatePath(path); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("path denied: %w", err)
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return err
	}

	// Read current content (resolved in-kernel beneath the sandbox root)
	before, err := c.readBeneath(absPath)
	if err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("read file: %w", err)
	}

	if targetSHA != "" {
		sum := sha256.Sum256([]byte(before))
		if hex.EncodeToString(sum[:]) != targetSHA {
			err := fmt.Errorf("%s changed since the patch was approved", absPath)
			c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
			return err
		}
	}
	// One place only: with old_text twice, the first match is a guess.
	if oldText != "" && strings.Count(before, oldText) > 1 {
		err := fmt.Errorf("old_text occurs more than once in %s; give more of it", absPath)
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return err
	}
	after := replaceFirst(before, oldText, newText)

	if before == after {
		c.completeAction(ctx, actionID, "failed", "", "old_text not found in file", time.Since(start))
		return fmt.Errorf("old_text not found in %s", absPath)
	}
	if len(after) > MaxWriteBytes {
		err := fmt.Errorf("%w: patched file would be %d bytes, cap %d", ErrWriteTooLarge, len(after), MaxWriteBytes)
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return err
	}

	if err := c.saveSnapshot(ctx, actionID, absPath, before, after, true, false); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return err
	}

	// Same in-kernel resolution as WriteFile; the file must still exist.
	if err := c.writeBeneath(absPath, after, false); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("write patched file: %w", err)
	}

	summary := fmt.Sprintf("Patched %s: replaced %d chars with %d chars", absPath, len(oldText), len(newText))
	c.completeAction(ctx, actionID, "completed", summary, "", time.Since(start))
	return nil
}

// sandboxRel splits a validated absolute path into the allowed root that
// contains it (the longest match) and the path relative to that root.
func (c *Champion) sandboxRel(absPath string) (root, rel string, err error) {
	for _, allowed := range c.config.AllowedPaths {
		a, aerr := filepath.Abs(allowed)
		if aerr != nil {
			continue
		}
		prefix := strings.TrimSuffix(a, string(filepath.Separator)) + string(filepath.Separator)
		if strings.HasPrefix(absPath, prefix) && len(a) > len(root) {
			root, rel = a, absPath[len(prefix):]
		}
	}
	if root == "" || rel == "" {
		return "", "", fmt.Errorf("%s is not a file under a sandbox root", absPath)
	}
	return root, rel, nil
}

// readBeneath reads a validated path through openat2 under its sandbox
// root (no symlink, no escape at the moment of the open), to readRegular's
// limits.
func (c *Champion) readBeneath(absPath string) (string, error) {
	root, rel, err := c.sandboxRel(absPath)
	if err != nil {
		return "", err
	}
	rootFD, err := openRoot(root)
	if err != nil {
		return "", err
	}
	defer closeFD(rootFD)
	f, err := openBeneath(rootFD, rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	data, err := readRegular(f, absPath)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// writeBeneath writes content to a validated path through openat2 under
// its sandbox root, creating missing parent directories one component at
// a time (create) or requiring the file to exist (!create).
func (c *Champion) writeBeneath(absPath, content string, create bool) error {
	root, rel, err := c.sandboxRel(absPath)
	if err != nil {
		return err
	}
	rootFD, err := openRoot(root)
	if err != nil {
		return err
	}
	defer closeFD(rootFD)
	if create {
		if err := mkdirAllBeneath(rootFD, filepath.Dir(rel), 0o750); err != nil {
			return fmt.Errorf("create directory: %w", err)
		}
	}
	if c.beforeOpen != nil {
		c.beforeOpen()
	}
	return replaceBeneath(rootFD, rel, content, create, c.writeFault)
}

// writeNewBeneath creates name, one path component, in dir: nothing that
// exists is opened, symlink or not, and a failed write leaves no file. The
// mode is set with fchmod after the write, so the umask cannot change it;
// the group is the directory's when that is setgid.
func (c *Champion) writeNewBeneath(dir, name, content string) error {
	rootFD, err := openRoot(dir)
	if err != nil {
		return err
	}
	defer closeFD(rootFD)
	if c.beforeOpen != nil {
		c.beforeOpen()
	}
	f, err := openBeneath(rootFD, name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	if c.afterCreate != nil {
		c.afterCreate(f)
	}
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Chmod(0o640)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if uerr := unlinkBeneath(rootFD, name); uerr != nil {
			return errors.Join(err, uerr)
		}
		return err
	}
	return nil
}

// ErrRevertStale means the file is not what the change being reverted left
// (it was edited, deleted or recreated since, or it is not the hash the
// caller expected); nothing was written.
var ErrRevertStale = errors.New("the file changed since the change being reverted")

// ErrRevertAmbiguous means the snapshot is a row from before the existed
// flag with an empty before: an absent file and an empty one cannot be told
// apart, so neither a write nor a delete is safe; nothing was written.
var ErrRevertAmbiguous = errors.New("the snapshot cannot say whether the file existed before the change; restore it by hand from zhen_action_snapshots")

// ErrRevertMismatch means the snapshot row does not say what the person
// signed; nothing was written.
var ErrRevertMismatch = errors.New("the snapshot is not the one the revert was signed for")

// RevertSpec is what a person signs for a revert (review 3 of the
// executor, F1): the one snapshot row it puts back, and every fact about it
// they were shown, so nothing a row could later say differently decides.
type RevertSpec struct {
	ActionID   int64  // the change being reverted
	SnapshotID int64  // its snapshot row
	Path       string // the file, absolute and clean
	BeforeSHA  string // SHA-256 of the bytes it puts back (of "" when it removes the file)
	Existed    bool   // false: the change created the file, and the revert removes it
	ExpectSHA  string // the file's SHA-256 now; empty only when Absent
	Absent     bool   // the file must be absent now (the change removed it)
}

func (s RevertSpec) check() error {
	switch {
	case s.ActionID <= 0 || s.SnapshotID <= 0:
		return errors.New("revert: action and snapshot ids must be positive")
	case !filepath.IsAbs(s.Path) || filepath.Clean(s.Path) != s.Path:
		return fmt.Errorf("revert: path %q is not a clean absolute path", s.Path)
	case !isSHA256Hex(s.BeforeSHA):
		return errors.New("revert: before_sha256 is not 64 lowercase hex")
	case s.Absent == (s.ExpectSHA != ""):
		return errors.New("revert: give exactly one of expect_sha256 and absent")
	case s.ExpectSHA != "" && !isSHA256Hex(s.ExpectSHA):
		return errors.New("revert: expect_sha256 is not 64 lowercase hex")
	case !s.Existed && s.BeforeSHA != sha256Hex(""):
		return errors.New("revert: a file the change created goes back to nothing")
	}
	return nil
}

// RevertAction undoes a file change by putting back one snapshot row's
// before (review 2026-12-07, F1; ADR-157 section 3). The spec is what the
// person signed; the row is read by its id and must agree with every part
// of it (action, path, the hash of what goes back, whether the file
// existed, what the file is now), so a row written or rewritten after the
// signature, or another row of the same action, changes nothing (review 3,
// F1). It goes through the gates a write goes through: an audit row first,
// the path validator, the size cap, the in-kernel resolution beneath the
// sandbox root, and a snapshot of itself before it touches anything, so a
// revert can be reverted. It refuses a file that is not exactly what the
// change left. A change that created the file is reverted by removing it.
func (c *Champion) RevertAction(ctx context.Context, spec RevertSpec) error {
	start := time.Now()
	revertID, auditErr := c.logMutation(ctx, "file.revert", fmt.Sprintf("Revert action %d (snapshot %d)", spec.ActionID, spec.SnapshotID), "user")
	if auditErr != nil {
		return auditErr
	}
	fail := func(err error) error {
		c.completeAction(ctx, revertID, "failed", "", err.Error(), time.Since(start))
		return err
	}
	if err := spec.check(); err != nil {
		return fail(err)
	}
	if c.snapshotStore == nil {
		return fail(errors.New("revert: no snapshot store is configured"))
	}
	rec, err := c.snapshotStore.GetSnapshotRecord(ctx, spec.SnapshotID)
	if err != nil {
		return fail(fmt.Errorf("revert: %w", err))
	}
	path := spec.Path
	existed := rec.Existed
	if !rec.HasExisted {
		if rec.Before == "" {
			return fail(ErrRevertAmbiguous)
		}
		existed = true // an older row with a before: the file was there
	}
	switch {
	case rec.ID != spec.SnapshotID || rec.ActionID != spec.ActionID:
		return fail(fmt.Errorf("%w: snapshot %d is not action %d's", ErrRevertMismatch, spec.SnapshotID, spec.ActionID))
	case rec.ResourceType != "file":
		return fail(fmt.Errorf("%w: action %d changed a %s, not a file", ErrRevertMismatch, spec.ActionID, rec.ResourceType))
	case rec.ResourceID != path:
		return fail(fmt.Errorf("%w: the snapshot names another file", ErrRevertMismatch))
	case sha256Hex(rec.Before) != spec.BeforeSHA:
		return fail(fmt.Errorf("%w: the snapshot's before is not the signed one", ErrRevertMismatch))
	case existed != spec.Existed:
		return fail(fmt.Errorf("%w: the snapshot says otherwise whether the file existed", ErrRevertMismatch))
	case rec.AbsentAfter != spec.Absent:
		return fail(fmt.Errorf("%w: the snapshot says otherwise whether the change left a file", ErrRevertMismatch))
	case !spec.Absent && sha256Hex(rec.After) != spec.ExpectSHA:
		return fail(fmt.Errorf("%w: the snapshot's after is not the signed one", ErrRevertMismatch))
	}
	if err := c.validatePath(path); err != nil {
		return fail(fmt.Errorf("path denied: %w", err))
	}
	if len(rec.Before) > MaxWriteBytes {
		return fail(fmt.Errorf("%w: %d bytes, cap %d", ErrWriteTooLarge, len(rec.Before), MaxWriteBytes))
	}

	// The file must be exactly what the change left.
	current, err := c.readBeneath(path)
	present := true
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		present = false
	default:
		return fail(fmt.Errorf("revert: cannot read %s: %w", path, err))
	}
	if spec.Absent {
		if present {
			return fail(fmt.Errorf("%w: %s exists; the change left none", ErrRevertStale, path))
		}
	} else {
		if !present {
			return fail(fmt.Errorf("%w: %s is gone", ErrRevertStale, path))
		}
		if sha256Hex(current) != spec.ExpectSHA {
			return fail(fmt.Errorf("%w: %s", ErrRevertStale, path))
		}
	}

	// The revert's own snapshot first, so it can be reverted in turn.
	if err := c.saveSnapshot(ctx, revertID, path, current, rec.Before, present, !existed); err != nil {
		return fail(err)
	}
	if existed {
		err = c.writeBeneath(path, rec.Before, !present)
	} else {
		err = c.removeBeneath(path)
	}
	if err != nil {
		return fail(fmt.Errorf("revert %s: %w", path, err))
	}
	summary := fmt.Sprintf("Reverted action %d: restored %d bytes to %s", spec.ActionID, len(rec.Before), path)
	if !existed {
		summary = fmt.Sprintf("Reverted action %d: removed %s, which it had created", spec.ActionID, path)
	}
	c.completeAction(ctx, revertID, "completed", summary, "", time.Since(start))
	return nil
}

// SpecFor is the RevertSpec for a snapshot record as it stands: what
// `zhen-claude confirm revert` shows the person and has them sign.
func SpecFor(rec SnapshotRecord) (RevertSpec, error) {
	if rec.ResourceType != "file" {
		return RevertSpec{}, fmt.Errorf("snapshot %d is of a %s, not a file", rec.ID, rec.ResourceType)
	}
	existed := rec.Existed
	if !rec.HasExisted {
		if rec.Before == "" {
			return RevertSpec{}, ErrRevertAmbiguous
		}
		existed = true
	}
	s := RevertSpec{ActionID: rec.ActionID, SnapshotID: rec.ID, Path: rec.ResourceID, BeforeSHA: sha256Hex(rec.Before), Existed: existed, Absent: rec.AbsentAfter}
	if !existed {
		s.BeforeSHA = sha256Hex("")
	}
	if !rec.AbsentAfter {
		s.ExpectSHA = sha256Hex(rec.After)
	}
	return s, s.check()
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// removeBeneath removes the regular file at a validated path through its
// sandbox root: no component may be a symlink and none may leave the root.
func (c *Champion) removeBeneath(absPath string) error {
	root, rel, err := c.sandboxRel(absPath)
	if err != nil {
		return err
	}
	rootFD, err := openRoot(root)
	if err != nil {
		return err
	}
	defer closeFD(rootFD)
	return removeRegularBeneath(rootFD, rel)
}

// KanbanTask represents a task for Kanban operations.
type KanbanTask struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Type        string `json:"type"`
	Owner       string `json:"owner"`
	Progress    int    `json:"progress"`
}

// KanbanStore is the interface for Kanban task persistence.
type KanbanStore interface {
	CreateTask(ctx context.Context, task *KanbanTask) error
	UpdateTask(ctx context.Context, id string, updates map[string]interface{}) error
	GetTask(ctx context.Context, id string) (*KanbanTask, error)
	ListTasks(ctx context.Context) ([]KanbanTask, error)
}

// CreateKanbanTask creates a new Kanban task with action logging.
func (c *Champion) CreateKanbanTask(ctx context.Context, task *KanbanTask) error {
	start := time.Now()

	paramsJSON, _ := json.Marshal(task)
	actionID, auditErr := c.logMutation(ctx, "kanban.create", fmt.Sprintf("Create task: %s", task.Title), "user")
	if auditErr != nil {
		return auditErr
	}

	if c.kanbanStore == nil {
		c.completeAction(ctx, actionID, "failed", "", "no kanban store configured", time.Since(start))
		return fmt.Errorf("no kanban store configured")
	}

	if err := c.kanbanStore.CreateTask(ctx, task); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("create task: %w", err)
	}

	summary := fmt.Sprintf("Created task %s: %s (params: %s)", task.ID, task.Title, string(paramsJSON))
	c.completeAction(ctx, actionID, "completed", summary, "", time.Since(start))
	return nil
}

// snapshotCard keeps the card as it is before a change. A card that cannot be
// read, or with a snapshot store set not be kept, stops the change.
func (c *Champion) snapshotCard(ctx context.Context, actionID int64, id string) error {
	existing, err := c.kanbanStore.GetTask(ctx, id)
	if err == nil && existing == nil {
		err = errors.New("the store has no such card")
	}
	if err != nil {
		return fmt.Errorf("card %s cannot be read before the change (nothing changed): %w", id, err)
	}
	if c.snapshotStore == nil {
		return nil
	}
	if actionID <= 0 {
		return fmt.Errorf("card %s: no action to keep a snapshot under (nothing changed)", id)
	}
	before, err := json.Marshal(existing)
	if err == nil {
		err = c.snapshotStore.SaveSnapshot(ctx, actionID, "kanban_task", id, string(before), "", nil)
	}
	if err != nil {
		return fmt.Errorf("snapshot of card %s before the change (nothing changed): %w", id, err)
	}
	return nil
}

// UpdateKanbanTask updates a Kanban task with snapshot for revert.
func (c *Champion) UpdateKanbanTask(ctx context.Context, id string, updates map[string]interface{}) error {
	start := time.Now()

	actionID, auditErr := c.logMutation(ctx, "kanban.update", fmt.Sprintf("Update task: %s", id), "user")
	if auditErr != nil {
		return auditErr
	}

	if c.kanbanStore == nil {
		c.completeAction(ctx, actionID, "failed", "", "no kanban store configured", time.Since(start))
		return fmt.Errorf("no kanban store configured")
	}

	// The card as it is first: a change that cannot be put back is not made.
	if err := c.snapshotCard(ctx, actionID, id); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return err
	}

	if err := c.kanbanStore.UpdateTask(ctx, id, updates); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return fmt.Errorf("update task: %w", err)
	}

	updatesJSON, _ := json.Marshal(updates)
	summary := fmt.Sprintf("Updated task %s: %s", id, string(updatesJSON))
	c.completeAction(ctx, actionID, "completed", summary, "", time.Since(start))
	return nil
}

// ListKanbanTasks lists all Kanban tasks with action logging.
func (c *Champion) ListKanbanTasks(ctx context.Context) ([]KanbanTask, error) {
	start := time.Now()
	actionID, _ := c.logAction(ctx, "kanban.list", "List kanban tasks", "user")

	if c.kanbanStore == nil {
		c.completeAction(ctx, actionID, "failed", "", "no kanban store configured", time.Since(start))
		return nil, fmt.Errorf("no kanban store configured")
	}

	tasks, err := c.kanbanStore.ListTasks(ctx)
	if err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return nil, err
	}

	summary := fmt.Sprintf("Listed %d tasks", len(tasks))
	c.completeAction(ctx, actionID, "completed", summary, "", time.Since(start))
	return tasks, nil
}

// ------------------------------------------------------------------
// RUNBOOK EXECUTION (WAVE15 Phase 2b)
//
// Champion-gated subprocess of scripts/run-runbook.py. The runbook
// name is constrained to the runbooks/ directory tree under the
// project root; arbitrary paths are rejected before exec. Output is
// captured (stdout + stderr merged) and returned in the action
// summary so the audit log retains the full execution trace.
//
// This is the canonical kingdom-mutation path that the rewired
// raft/zhen_app.py hits via cmd/zhen-agentd /api/v1/tool/exec —
// closing the real T6 attack surface (mutation paths must traverse
// pkg/champion's gate; chat paths display answers and don't execute).
// ------------------------------------------------------------------

// RunbookExecuteResult is the shape returned to the caller after a
// runbook subprocess completes. ExitCode 0 = success; non-zero =
// failure (output still captured for diagnosis).
type RunbookExecuteResult struct {
	Name     string `json:"name"` // runbook name, relative to runbooks/
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"` // stdout+stderr merged, truncated
	Elapsed  string `json:"elapsed_ms"`
}

// runbookRunLimit caps one run: a longer runbook has to be split.
var runbookRunLimit = 10 * time.Minute

// RunbookExecute runs scripts/run-runbook.py against the named
// runbook. The name is validated against the runbooks/ tree under
// the project root. Output is capped at 64 KiB to keep the action
// audit row bounded. A run past runbookRunLimit, or whose caller has gone, is
// killed with everything it started.
func (c *Champion) RunbookExecute(ctx context.Context, name string, dryRun bool) (*RunbookExecuteResult, error) {
	start := time.Now()
	intent := fmt.Sprintf("Execute runbook: %s (dry-run=%v)", name, dryRun)
	actionID, auditErr := c.logMutation(ctx, "runbook.execute", intent, "user")
	if auditErr != nil {
		return nil, auditErr
	}

	// Reject empty / suspicious names early.
	if name == "" {
		c.completeAction(ctx, actionID, "failed", "", "empty runbook name", time.Since(start))
		return nil, fmt.Errorf("empty runbook name")
	}

	// The runbook lookup: <project_root>/runbooks/<name>.yaml. The name
	// may include a category prefix (e.g., "infra/host-bootstrap") which
	// resolves to runbooks/infra/host-bootstrap.yaml. Reject .. or
	// absolute paths so a malicious caller can't escape the runbooks
	// directory.
	if strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		c.completeAction(ctx, actionID, "denied",
			summarizeArgs(map[string]any{"name": name}),
			"runbook name contains '..' or absolute path",
			time.Since(start))
		return nil, fmt.Errorf("runbook name %q escapes runbooks/ tree", name)
	}

	runbookPath := filepath.Join(c.config.ProjectRoot, "runbooks", name+".yaml")
	// Re-validate the resolved path stays under runbooks/.
	absRunbooks := filepath.Join(c.config.ProjectRoot, "runbooks")
	rel, err := filepath.Rel(absRunbooks, runbookPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		c.completeAction(ctx, actionID, "denied",
			summarizeArgs(map[string]any{"name": name}),
			"runbook path escapes runbooks/ tree",
			time.Since(start))
		return nil, fmt.Errorf("runbook %q resolves outside runbooks/ tree", name)
	}
	if _, err := os.Stat(runbookPath); err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return nil, fmt.Errorf("runbook not found: %w", err)
	}
	// A symlink out of runbooks/ is refused, dry run included, the same
	// check RunbookShow makes (S-CHAMPION-HARDENING Step 199).
	if _, err := c.runbookFile(name); err != nil {
		c.completeAction(ctx, actionID, "denied",
			summarizeArgs(map[string]any{"name": name}), err.Error(), time.Since(start))
		return nil, err
	}

	// RT-08: manifest hash, the approval rule, and a private copy of the
	// verified bytes for a live run (runbookmanifest.go).
	execPath, cleanup, err := c.verifyRunbookForExec(runbookPath, rel, dryRun)
	if err != nil {
		c.completeAction(ctx, actionID, "denied",
			summarizeArgs(map[string]any{"name": name}), err.Error(), time.Since(start))
		if errors.Is(err, ErrRunbookStatusNotApproved) {
			return nil, err // the sentence names the file itself
		}
		return nil, fmt.Errorf("runbook %q: %w", name, err)
	}
	defer cleanup()

	// Subprocess: scripts/run-runbook.py [--dry-run] <execPath>
	args := []string{filepath.Join(c.config.ProjectRoot, "scripts", "run-runbook.py")}
	if dryRun {
		args = append(args, "--dry-run")
	}
	args = append(args, execPath)

	cmdCtx, cancel := context.WithTimeout(ctx, runbookRunLimit)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "python3", args...) // #nosec G204 -- runbook path validated inside runbooks/ (see above); python3 fixed, argv programmatic
	cmd.Dir = c.config.ProjectRoot
	// RUNBOOK_REF names the runbook in run-runbook.py's progress events
	// (Wotan runbooks.progress, Kanban's step k/n): a live run executes a
	// private copy whose path does not say which runbook it is. exec keeps
	// the last value of a duplicated key, so an inherited one is replaced.
	cmd.Env = append(os.Environ(), "RUNBOOK_REF="+strings.TrimSuffix(filepath.ToSlash(rel), ".yaml"))
	// The runner's steps end with it, and one that will not lets go of the call.
	killProcessGroupOnCancel(cmd)
	cmd.WaitDelay = 5 * time.Second
	out, runErr := cmd.CombinedOutput()
	elapsed := time.Since(start)
	if errors.Is(runErr, exec.ErrWaitDelay) && cmdCtx.Err() == nil {
		runErr = nil // the runner ended well; something it left behind holds its output
	}

	output := string(out)
	const outputCap = 64 * 1024
	truncated := false
	if len(output) > outputCap {
		output = output[:outputCap] + "\n[…output truncated to 64 KiB]"
		truncated = true
	}
	var stopped string
	if runErr != nil && cmdCtx.Err() != nil {
		stopped = fmt.Sprintf("runbook stopped after %s (%v): neither its remaining steps nor its rollback ran", elapsed.Round(time.Second), cmdCtx.Err())
		output += "\n[" + stopped + "]"
	}

	exitCode := 0
	if runErr != nil {
		// Try to extract the exit code from *exec.ExitError; otherwise -1.
		exitCode = -1
		if ee, ok := runErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		}
	}

	result := &RunbookExecuteResult{
		Name:     name,
		ExitCode: exitCode,
		Output:   output,
		Elapsed:  elapsed.String(),
	}

	status := "completed"
	if exitCode != 0 {
		status = "failed"
	}
	summary := fmt.Sprintf("runbook=%s exit=%d output_bytes=%d truncated=%v",
		name, exitCode, len(out), truncated)
	c.completeAction(ctx, actionID, status, summary, stopped, elapsed)

	return result, nil
}

// maxRunbookShowBytes caps runbook_show's output (the largest runbook is
// well under it; a bigger file is refused rather than truncated).
const maxRunbookShowBytes = 256 * 1024

// runbookFile resolves a runbook name ("category/name", no extension) to
// its file under <project_root>/runbooks, refusing names that escape the
// tree, and symlinks that resolve outside it.
func (c *Champion) runbookFile(name string) (string, error) {
	if name == "" {
		return "", errors.New("empty runbook name")
	}
	if strings.Contains(name, "..") || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00") {
		return "", fmt.Errorf("runbook name %q escapes runbooks/ tree", name)
	}
	dir := filepath.Join(c.config.ProjectRoot, "runbooks")
	p := filepath.Join(dir, name+".yaml")
	rel, err := filepath.Rel(dir, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("runbook %q resolves outside runbooks/ tree", name)
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("runbooks/: %w", err)
	}
	realP, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("runbook not found: %w", err)
	}
	if !strings.HasPrefix(realP, realDir+string(filepath.Separator)) {
		return "", fmt.Errorf("runbook %q resolves outside runbooks/ tree", name)
	}
	return realP, nil
}

// RunbookList returns every runbook's name ("category/name"), sorted:
// the *.yaml files under <project_root>/runbooks. Read-only; logged.
func (c *Champion) RunbookList(ctx context.Context) ([]string, error) {
	start := time.Now()
	actionID, _ := c.logAction(ctx, "runbook.list", "List runbooks", "user")
	dir := filepath.Join(c.config.ProjectRoot, "runbooks")
	var names []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && strings.HasSuffix(p, ".yaml") {
			rel, rerr := filepath.Rel(dir, p)
			if rerr != nil {
				return rerr
			}
			names = append(names, filepath.ToSlash(strings.TrimSuffix(rel, ".yaml")))
		}
		return nil
	})
	if err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return nil, fmt.Errorf("list runbooks: %w", err)
	}
	sort.Strings(names)
	c.completeAction(ctx, actionID, "completed", fmt.Sprintf("Listed %d runbooks", len(names)), "", time.Since(start))
	return names, nil
}

// RunbookShow returns one runbook's YAML text. The name is checked like
// RunbookExecute's, and a symlink out of runbooks/ is refused.
func (c *Champion) RunbookShow(ctx context.Context, name string) (string, error) {
	start := time.Now()
	actionID, _ := c.logAction(ctx, "runbook.show", "Show runbook: "+name, "user")
	p, err := c.runbookFile(name)
	if err != nil {
		c.completeAction(ctx, actionID, "denied", summarizeArgs(map[string]any{"name": name}), err.Error(), time.Since(start))
		return "", err
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		msg := fmt.Sprintf("runbook %q is not a regular file", name)
		c.completeAction(ctx, actionID, "failed", "", msg, time.Since(start))
		return "", errors.New(msg)
	}
	if info.Size() > maxRunbookShowBytes {
		msg := fmt.Sprintf("runbook %q is %d bytes, over %d", name, info.Size(), maxRunbookShowBytes)
		c.completeAction(ctx, actionID, "failed", "", msg, time.Since(start))
		return "", errors.New(msg)
	}
	data, err := os.ReadFile(p) // #nosec G304 -- p is resolved by runbookFile inside <root>/runbooks
	if err != nil {
		c.completeAction(ctx, actionID, "failed", "", err.Error(), time.Since(start))
		return "", fmt.Errorf("read runbook: %w", err)
	}
	c.completeAction(ctx, actionID, "completed", fmt.Sprintf("Showed %s (%d bytes)", name, len(data)), "", time.Since(start))
	return string(data), nil
}

// replaceFirst replaces the first occurrence of old with new in s.
func replaceFirst(s, old, new string) string {
	i := indexOf(s, old)
	if i < 0 {
		return s
	}
	return s[:i] + new + s[i+len(old):]
}

func indexOf(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

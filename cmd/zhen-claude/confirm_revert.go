// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/champion"
	"unheaded/pkg/champion/pgstore"
	"unheaded/pkg/claudebridge"
)

// `zhen-claude confirm revert <action-id>` asks zhen-agentd to put back one
// of its file changes (review 2026-12-07, F1; ADR-157 section 3). It reads
// the change's snapshot through the person's own Well login (app_zhen reads
// zhen_action_snapshots), queues a revert_action row for the daemon that
// names the action and the hash the file must have now, and signs it with
// both signatures as `approve -for-daemon` does, so the person signs the
// exact bytes that will be replaced (S-HOMECOMING Step 69). Nothing runs
// here: the executor runs it, refusing a file that changed since.

// DefaultDaemonRoot is zhen-agentd's project root (deploy/systemd/zhen-agentd.service).
const DefaultDaemonRoot = "/var/zhen/projects/default"

// revertTTL is how long a queued revert waits for its signatures: the typed
// code's wait and a margin; the executor takes a signature at most
// -confirm-max-age old.
const revertTTL = 2 * champion.PendingConfirmTTL

// revertStore is a queue that can add a row and read an action's snapshot
// rows, only those the executor's own login wrote.
type revertStore interface {
	Enqueue(ctx context.Context, c claudebridge.QueuedCall) error
	SnapshotsOfAction(ctx context.Context, actionID int64) ([]champion.SnapshotRecord, error)
}

// execWriter is the login whose snapshot rows a revert trusts: the
// executor's (migration 064). Rows app_zhen wrote are never offered (third
// review of the executor, F1).
const execWriter = "app_zhen_exec"

// wellConfirm is the Well as the confirm subcommands use it: the queue and,
// for a revert, the executor's snapshot rows, over one app_zhen connection.
type wellConfirm struct {
	claudebridge.SQLConfirmQueue
	snaps *pgstore.Store
}

func newWellConfirm(db *sql.DB) wellConfirm {
	return wellConfirm{SQLConfirmQueue: claudebridge.SQLConfirmQueue{DB: db}, snaps: pgstore.New(db).RequireWriter(execWriter)}
}

func (w wellConfirm) SnapshotsOfAction(ctx context.Context, actionID int64) ([]champion.SnapshotRecord, error) {
	return w.snaps.SnapshotsOfAction(ctx, actionID)
}

// parseActionID reads a positive action id, as revert_action carries it.
func parseActionID(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || n > 1<<53 || strconv.FormatInt(n, 10) != s {
		return 0, fmt.Errorf("want an action id, a whole number from 1 to 2^53, not %q", s)
	}
	return n, nil
}

// newQueueID is a fresh 16-hex row id. A variable so tests can fix it.
var newQueueID = func() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func confirmRevert(ctx context.Context, store confirmStore, actionID int64, daemonRoot string, stdout, stderr io.Writer) int {
	refuse := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "zhen-claude confirm: revert %d refused: %s\n", actionID, fmt.Sprintf(format, a...))
		return 1
	}
	rs, ok := store.(revertStore)
	if !ok {
		return refuse("this queue cannot read snapshots")
	}
	root := filepath.Clean(daemonRoot)
	if !filepath.IsAbs(root) || root == "/" {
		return refuse("-daemon-root %q is not an absolute directory", daemonRoot)
	}
	// Signing needs the approver's key; without it nothing is queued.
	if strings.TrimSpace(os.Getenv(envApproverKey)) == "" {
		return refuse("%s is not set; nothing queued", envApproverKey)
	}
	recs, err := rs.SnapshotsOfAction(ctx, actionID)
	if err != nil {
		return refuse("snapshots of action %d: %v", actionID, err)
	}
	if len(recs) != 1 {
		return refuse("action %d has %d snapshot rows the executor wrote; a revert needs exactly one", actionID, len(recs))
	}
	spec, err := champion.SpecFor(recs[0])
	if err != nil {
		return refuse("%v", err)
	}
	path := spec.Path
	if !strings.HasPrefix(path, root+string(filepath.Separator)) {
		return refuse("action %d changed %s, outside zhen-agentd's root %s", actionID, strconv.QuoteToASCII(path), root)
	}
	args := spec.Args()
	_, sum, err := champion.CanonicalCall(champion.RevertTool, args, root)
	if err != nil {
		return refuse("%v", err)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return refuse("%v", err)
	}
	id, err := newQueueID()
	if err != nil {
		return refuse("%v", err)
	}
	at := time.Now().UTC()
	qc := claudebridge.QueuedCall{ID: id, CreatedAt: at, ExpiresAt: at.Add(revertTTL), SourceService: "zhen-agentd",
		EmittedBy: "person/" + confirmedBy(), ProjectRoot: root, Tool: champion.RevertTool, Call: raw, CallSHA256: sum,
		Summary: oneLine(fmt.Sprintf("revert_action %d %s", actionID, path)), Status: "pending"}
	if err := rs.Enqueue(ctx, qc); err != nil {
		return refuse("queue: %v", err)
	}
	_, _ = fmt.Fprintf(stdout, "revert of action %d queued as %s; what it does is shown on the terminal, before the code\n", actionID, id)
	return confirmApproveSigned(ctx, store, id, true, stdout, stderr)
}

// describeRevert says in words what a signed revert_action call does. It
// reads only the signed arguments, so what the person reads is what they
// sign (third review of the executor, F2).
func describeRevert(args map[string]any) string {
	spec, err := champion.RevertArgs(args)
	if err != nil {
		return "revert:   the call is malformed: " + oneLine(err.Error()) + "\n"
	}
	now := "sha256 " + spec.ExpectSHA
	if spec.Absent {
		now = "absent (the change removed it)"
	}
	back := "sha256 " + spec.BeforeSHA
	if !spec.Existed {
		back = "removed (the change created it)"
	}
	return fmt.Sprintf("revert:   action %d, snapshot %d\nfile:     %s\nnow:      %s (else nothing is written)\nbecomes:  %s\n",
		spec.ActionID, spec.SnapshotID, strconv.QuoteToASCII(spec.Path), now, back)
}

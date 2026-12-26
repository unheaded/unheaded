// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/zhenapproval"
)

// The executor (M-218.5) runs writes a person approved inside this daemon's
// own project root, which the person's account cannot open. Off unless
// -confirm-execute is given. It believes nothing the Well says about who
// approved what, because every app_zhen login can write that: a call runs
// only with the approver's two signatures over its row (pkg/zhenapproval:
// ML-DSA, and a security key's with PIN and touch), checked against keys
// this process cannot replace, not older than -confirm-max-age, for one of
// three tools, write_file, patch_file or revert_action (the revert of one of
// its writes, pkg/champion RevertAction), in this one root. It is claimed
// before it runs and is never run again, so a crash costs a call and repeats
// none.

const (
	executorBatch   = 5
	executorTimeout = 30 * time.Second
	executorSource  = "zhen-agentd"
)

// DefaultApproverKey is the approver's public key, root's.
const DefaultApproverKey = "/etc/unheaded/zhen/approver.pub"

// DefaultDeviceKeys are the public keys of the approver's security keys,
// root's.
const DefaultDeviceKeys = "/etc/unheaded/zhen/approver-devices.pub"

type executorFlags struct {
	on      bool
	key     string
	devices string
	poll    time.Duration
	maxAge  time.Duration
	start   string // ADR-156's settings: per_action_device_signature
	deploy  string // this Kingdom's name, signed into every approval
}

func registerExecutorFlags(fs *flag.FlagSet, f *executorFlags) {
	fs.BoolVar(&f.on, "confirm-execute", false, "run file writes in -project-root that a person approved and signed (zhen-claude confirm -for-daemon approve); reads and finishes rows only as its own Well login (WELL_ZHEN_EXEC_DSN, app_zhen_exec) and needs migration 062; off by default")
	fs.StringVar(&f.key, "confirm-approver-key", DefaultApproverKey, "with -confirm-execute: the approver's ML-DSA public key; it and its directory must be root's and writable by nobody else")
	fs.StringVar(&f.devices, "confirm-device-keys", DefaultDeviceKeys, "with -confirm-execute: the public keys of the approver's security keys, one to a line; root's, as the approver key")
	fs.DurationVar(&f.poll, "confirm-execute-poll", 10*time.Second, "with -confirm-execute: how often to look (1s..10m)")
	fs.DurationVar(&f.maxAge, "confirm-max-age", 10*time.Minute, "with -confirm-execute: the oldest signature accepted (10s..1h)")
	fs.StringVar(&f.deploy, "confirm-deployment", zhenapproval.DefaultDeployment, "with -confirm-execute: this Kingdom's name, root's; an approval signed for another deployment is refused")
	fs.StringVar(&f.start, "confirm-start-config", zhenapproval.DefaultStartConfig, "with -confirm-execute: ADR-156's settings, root's; per_action_device_signature: false lets an approval go without a security key's signature (missing: required)")
}

type executorStore interface {
	SignedApprovals(ctx context.Context, source, root string, limit int) ([]claudebridge.SignedCall, error)
	Claim(ctx context.Context, id string) error
	Finish(ctx context.Context, id, status string) error
}

type executor struct {
	store       executorStore
	approver    *zhenapproval.Approver
	root        string
	maxAge      time.Duration
	poll        time.Duration
	now         func() time.Time
	log         *slog.Logger
	newChampion func(id string) (*champion.Champion, error)
	audit       claudebridge.ConfirmAuditor // every refusal, claim, run and failure (review 2026-12-02, M1)
	deployment  string                      // the Kingdom every approval must name (review 2026-12-02, L2)
	reload      func() (trust, error)       // nil in tests: the keys as set
	deviceMode  string                      // "required" until ADR-156 S1's setting is built
}

// buildExecutor returns nil when the executor is off, and an error rather
// than a weaker executor when anything it stands on is missing.
func buildExecutor(f executorFlags, queue claudebridge.ConfirmQueue, root string, actions champion.ActionStore, snaps champion.SnapshotStore, actionKind string, aud *agentdAudit, log *slog.Logger) (*executor, error) {
	if !f.on {
		return nil, nil
	}
	// Every write and every refusal on a durable record, or no executor
	// (review 2026-12-02, M2): the Well's action trail, and an auditor that
	// writes to the Well's audit_events or Wotan.
	if actionKind != "pg" {
		return nil, fmt.Errorf("-confirm-execute needs -action-store=pg, not %q: its writes must be on the Well's record", actionKind)
	}
	if aud.wellMissing() {
		// Wotan keeps nothing, so it does not stand in for the trail.
		return nil, errors.New("-audit-well was asked for and the Well's audit trail is not there: no approved call runs without it")
	}
	ca, ok := aud.auditor.(claudebridge.ConfirmAuditor)
	if aud.auditor == nil || !ok {
		return nil, errors.New("-confirm-execute needs -audit-well or -audit-wotan: every run and refusal is audited")
	}
	// Every write it makes can be reverted (review 2026-12-02, M3).
	if snaps == nil {
		return nil, errors.New("-confirm-execute needs the Well's snapshot store (-action-store=pg): every write it makes can be reverted")
	}
	store, ok := queue.(executorStore)
	if !ok {
		return nil, errors.New("-confirm-execute needs its own Well login (WELL_ZHEN_EXEC_DSN, app_zhen_exec)")
	}
	if f.poll < time.Second || f.poll > 10*time.Minute {
		return nil, fmt.Errorf("-confirm-execute-poll %v is outside 1s..10m", f.poll)
	}
	if f.maxAge < 10*time.Second || f.maxAge > time.Hour {
		return nil, fmt.Errorf("-confirm-max-age %v is outside 10s..1h", f.maxAge)
	}
	if err := checkExecRoot(root, os.Geteuid()); err != nil {
		return nil, err
	}
	t, err := loadTrust(f)
	if err != nil {
		return nil, err
	}
	log.Info("executor: per-action device signature", "mode", t.mode, "settings", f.start)
	return &executor{store: store, approver: t.approver, root: root, maxAge: f.maxAge, poll: f.poll, now: time.Now, log: log,
		newChampion: execChampion(root, actions, snaps), audit: ca, deviceMode: t.mode, deployment: t.deployment,
		reload: func() (trust, error) { return loadTrust(f) }}, nil
}

// trust is what the executor believes about who may approve: re-read at
// every poll (review 2026-12-02, L5), so a key removed from its file stops
// at the next one, not at the next restart.
type trust struct {
	approver   *zhenapproval.Approver
	deployment string
	mode       string
}

func loadTrust(f executorFlags) (trust, error) {
	key, err := zhenapproval.LoadApproverKey(f.key)
	if err != nil {
		return trust{}, err
	}
	deployment, err := zhenapproval.LoadDeployment(f.deploy)
	if err != nil {
		return trust{}, err
	}
	// ADR-156 S1: the per-action device signature is a setting, read from a
	// root-owned file; anything but an explicit false is "required".
	required, err := zhenapproval.LoadDeviceRequired(f.start)
	if err != nil {
		return trust{}, err
	}
	mode := "required"
	var devices zhenapproval.DeviceKeys
	if required {
		if devices, err = zhenapproval.LoadDeviceKeys(f.devices); err != nil {
			return trust{}, err
		}
	} else {
		mode = "off"
		// Keys that are enrolled still check a device signature that is there.
		if _, statErr := os.Lstat(f.devices); statErr == nil {
			if devices, err = zhenapproval.LoadDeviceKeys(f.devices); err != nil {
				return trust{}, err
			}
		}
	}
	return trust{approver: &zhenapproval.Approver{Key: key, Devices: devices, DeviceOptional: !required}, deployment: deployment, mode: mode}, nil
}

// execChampion makes a Champion that can reach root and nothing else (its
// default allowlist is wider).
func execChampion(root string, actions champion.ActionStore, snaps champion.SnapshotStore) func(string) (*champion.Champion, error) {
	return func(id string) (*champion.Champion, error) {
		c, err := champion.New(champion.Config{ProjectRoot: root, AllowedPaths: []string{root}, SessionID: "exec-" + id}, actions)
		if err != nil || snaps == nil {
			return c, err
		}
		return c.WithSnapshotStore(snaps), nil
	}
}

// checkExecRoot: the root is a real directory of this account's, and nobody
// else can change what is in it.
func checkExecRoot(root string, uid int) error {
	if !filepath.IsAbs(root) || root == "/" || filepath.Clean(root) != root {
		return fmt.Errorf("-confirm-execute: project root %q is not a clean absolute path", root)
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("-confirm-execute: %w", err)
	}
	if real != root {
		return fmt.Errorf("-confirm-execute: project root %s goes through a symlink", root)
	}
	fi, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("-confirm-execute: %w", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.IsDir() || int(st.Uid) != uid || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("-confirm-execute: project root %s must be a directory of this account's that nobody else can write", root)
	}
	return nil
}

func (x *executor) run(ctx context.Context) {
	t := time.NewTicker(x.poll)
	defer t.Stop()
	for {
		x.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// dsnUser is a URL's user part, which a driver's error can carry.
var dsnUser = regexp.MustCompile(`(://)[^/@\s]*@`)

func clean(err error) string { return dsnUser.ReplaceAllString(err.Error(), "${1}[redacted]@") }

func (x *executor) tick(ctx context.Context) {
	if x.reload != nil {
		t, err := x.reload()
		if err != nil {
			// What it trusts cannot be read now: nothing runs, nothing is
			// marked; the rows wait, and expire if this lasts.
			x.log.Error("executor: keys or settings unreadable; nothing runs", "error", err.Error())
			executorCalls.WithLabelValues("untrusted").Inc()
			return
		}
		if t.mode != x.deviceMode {
			x.log.Warn("executor: per-action device signature changed", "mode", t.mode)
		}
		x.approver, x.deployment, x.deviceMode = t.approver, t.deployment, t.mode
	}
	rows, err := x.store.SignedApprovals(ctx, executorSource, x.root, executorBatch)
	if err != nil {
		if ctx.Err() == nil {
			x.log.Error("executor: list", "error", clean(err))
		}
		return
	}
	for _, r := range rows {
		if ctx.Err() != nil {
			return
		}
		x.one(ctx, r)
	}
}

// errLapsed is a genuine approval that is too old, or whose row expired,
// before the executor got to it: the daemon was down, or the poll late.
var errLapsed = errors.New("lapsed")

// noAgeLimit verifies signatures without judging their age.
const noAgeLimit = 100 * 365 * 24 * time.Hour

// hex64 is a sha256 in lower-case hex.
var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// approvalOf is what the approver of r must have signed.
func approvalOf(r claudebridge.SignedCall, deployment string) zhenapproval.Approval {
	return zhenapproval.Approval{ID: r.ID, SourceService: r.SourceService, EmittedBy: r.EmittedBy, ProjectRoot: r.ProjectRoot,
		Tool: r.Tool, CallSHA256: r.CallSHA256, ApprovedBy: r.DecidedBy, SignedAt: r.SignedAt, Deployment: deployment}
}

// verify decides from the row and the keys alone.
func (x *executor) verify(r claudebridge.SignedCall) (champion.PendingCall, error) {
	var p champion.PendingCall
	if r.SourceService != executorSource || r.ProjectRoot != x.root {
		return p, errors.New("not this daemon's row")
	}
	// Every signature first, with no age limit: a row whose signatures do
	// not hold is refused however old it is, so a forged row cannot pass for
	// a lapsed one (review 2026-12-07, F3). One signed in the future is
	// refused too.
	a := approvalOf(r, x.deployment)
	if err := x.approver.Verify(a, r.ApprovalSig, r.DeviceSig, x.now(), noAgeLimit); err != nil {
		return p, err
	}
	// Signed as it should be, and only too old or past its row's expiry:
	// lapsed, not refused, and no intrusion page.
	if !x.now().Before(r.ExpiresAt) {
		return p, fmt.Errorf("%w: the row expired", errLapsed)
	}
	if err := x.approver.Verify(a, r.ApprovalSig, r.DeviceSig, x.now(), x.maxAge); err != nil {
		if errors.Is(err, zhenapproval.ErrStale) {
			return p, fmt.Errorf("%w: %v", errLapsed, err)
		}
		return p, err
	}
	var args map[string]any
	if err := json.Unmarshal(r.Call, &args); err != nil || args == nil {
		return p, errors.New("the stored call is not a JSON object")
	}
	if _, sum, err := champion.CanonicalCall(r.Tool, args, x.root); err != nil || sum != r.CallSHA256 {
		return p, errors.New("the stored call no longer matches its hash")
	}
	// A patch runs only against the file its approver saw: the daemon binds
	// target_sha256 when it queues one, and a row without it (one written by
	// hand) is not run (review 2026-12-07, F4).
	if r.Tool == "patch_file" {
		t, ok := args["target_sha256"].(string)
		if !ok || !hex64.MatchString(t) {
			return p, errors.New("patch_file without a target_sha256 binding")
		}
	}
	// A revert names an action and, normally, the hash the file must have;
	// any other shape is refused before the claim, not failed after it.
	if r.Tool == champion.RevertTool {
		if _, err := champion.RevertArgs(args); err != nil {
			return p, err
		}
	}
	return champion.PendingCall{Tool: r.Tool, Args: args, ProjectRoot: x.root, EmittedBy: r.EmittedBy, ExpiresAt: r.ExpiresAt}, nil
}

func (x *executor) one(ctx context.Context, r claudebridge.SignedCall) {
	log := x.log.With("id", r.ID, "tool", r.Tool, "sha256", r.CallSHA256, "approved_by", r.DecidedBy)
	p, err := x.verify(r)
	if errors.Is(err, errLapsed) {
		// A genuine approval nobody ran in time: ended, audited at warning.
		log.Info("executor: lapsed", "error", err.Error())
		executorCalls.WithLabelValues("lapsed").Inc()
		x.record(ctx, r, "exec_lapsed", err.Error())
		x.finish(ctx, log, r.ID, "lapsed")
		return
	}
	if err != nil {
		// A signature that does not hold for its row is what a forged
		// approval looks like: refused, kept apart from a failed run, and
		// audited as critical.
		log.Warn("executor: refused", "error", err.Error())
		executorCalls.WithLabelValues("refused").Inc()
		x.record(ctx, r, "exec_refused", err.Error())
		x.finish(ctx, log, r.ID, "refused")
		return
	}
	// Claim before anything happens: from here the call is spent.
	if err := x.store.Claim(ctx, r.ID); err != nil {
		if !errors.Is(err, claudebridge.ErrNotPending) {
			log.Error("executor: claim", "error", clean(err))
		}
		return
	}
	x.record(ctx, r, "exec_claimed", "")
	if err := x.execute(ctx, p, r); err != nil {
		log.Error("executor: failed", "error", err.Error())
		executorCalls.WithLabelValues("failed").Inc()
		x.record(ctx, r, "exec_failed", err.Error())
		x.finish(ctx, log, r.ID, "failed")
		return
	}
	log.Info("executor: executed")
	executorCalls.WithLabelValues("executed").Inc()
	x.record(ctx, r, "exec_executed", "")
	x.finish(ctx, log, r.ID, "executed")
}

func (x *executor) execute(ctx context.Context, p champion.PendingCall, r claudebridge.SignedCall) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v", v)
		}
	}()
	c, err := x.newChampion(r.ID)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, executorTimeout)
	defer cancel()
	// The Champion's own gate runs again: path allowlist with symlinks
	// resolved, destructive verbs, the hash.
	_, err = c.ConfirmCall(cctx, p, r.CallSHA256, champion.QueuePrincipal)
	return err
}

// record audits one step of r, even when the daemon is being stopped.
func (x *executor) record(ctx context.Context, r claudebridge.SignedCall, action, reason string) {
	if x.audit == nil {
		return
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	x.audit.Confirmation(actx, claudebridge.ConfirmRecord{Conversation: "exec-" + r.ID, Tool: r.Tool, Action: action, QueueID: r.ID,
		CallSHA256: r.CallSHA256, DecidedBy: r.DecidedBy, Source: "zhen-agentd", Reason: reason, SignedAt: r.SignedAt,
		DeviceKey: zhenapproval.DeviceKeyFingerprint(r.DeviceSig), DeviceMode: x.deviceMode})
}

// finish records the outcome even when the daemon is being stopped.
func (x *executor) finish(ctx context.Context, log *slog.Logger, id, status string) {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := x.store.Finish(fctx, id, status); err != nil {
		log.Error("executor: record", "status", status, "error", clean(err))
	}
}

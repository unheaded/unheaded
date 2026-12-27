// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"golang.org/x/crypto/ssh"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/crypto/mlsig/mlsigtest"

	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/gungnir"
	"unheaded/pkg/zhenapproval"
	"unheaded/pkg/zhenapproval/approvaltest"
)

// execRows is an in-memory executorStore with 062's rules.
type execRows struct {
	mu       sync.Mutex
	rows     map[string]*claudebridge.SignedCall
	claimed  map[string]bool
	order    []string // claim and finish, in order
	claimErr error
}

func (s *execRows) SignedApprovals(_ context.Context, source, root string, limit int) ([]claudebridge.SignedCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []claudebridge.SignedCall
	for _, r := range s.rows {
		if r.Status == "approved" && r.SourceService == source && r.ProjectRoot == root && !s.claimed[r.ID] && len(out) < limit {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (s *execRows) Claim(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claimErr != nil {
		return s.claimErr
	}
	if s.claimed[id] || s.rows[id].Status != "approved" {
		return claudebridge.ErrNotPending
	}
	s.claimed[id] = true
	s.order = append(s.order, "claim "+id)
	return nil
}

func (s *execRows) Finish(_ context.Context, id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows[id].Status != "approved" {
		return claudebridge.ErrNotPending
	}
	s.rows[id].Status = status
	s.order = append(s.order, status+" "+id)
	return nil
}

type execRig struct {
	t       *testing.T
	root    string
	store   *execRows
	x       *executor
	sign    *gungnir.Signer
	dev     *approvaltest.Device
	log     *bytes.Buffer
	audit   execAudit
	snaps   execSnaps
	actions execActions
}

// execActions numbers the Champion's actions, as the Well's store does.
type execActions struct {
	mu sync.Mutex
	n  int64
}

func (a *execActions) LogAction(_ context.Context, act *champion.Action) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	act.ID = a.n
	return a.n, nil
}

func (a *execActions) UpdateAction(context.Context, int64, string, string, string, int) error {
	return nil
}

func (a *execActions) GetActions(context.Context, string, int) ([]champion.Action, error) {
	return nil, nil
}

// execSnaps keeps every snapshot the executor's Champion saves.
type execSnaps struct {
	mu     sync.Mutex
	before []string
	recs   map[int64]champion.SnapshotRecord // by row id
	next   int64
}

func (s *execSnaps) SaveSnapshot(_ context.Context, actionID int64, resourceType, resourceID, before, after string, meta map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = append(s.before, before)
	if s.recs == nil {
		s.recs = map[int64]champion.SnapshotRecord{}
	}
	s.next++
	r := champion.NewSnapshotRecord(resourceType, resourceID, before, after, meta)
	r.ID, r.ActionID, r.WrittenBy = s.next, actionID, ExecRole
	s.recs[s.next] = r
	return nil
}

func (s *execSnaps) GetSnapshotRecord(_ context.Context, id int64) (champion.SnapshotRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[id]
	if !ok {
		return champion.SnapshotRecord{}, errors.New("no snapshot")
	}
	return r, nil
}

func signer(t *testing.T, b byte) (*gungnir.Signer, *mlsig.PublicKey) {
	t.Helper()
	priv := mlsigtest.SeedKey(t, b)
	s, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s, priv.Public()
}

func newExecRig(t *testing.T) *execRig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	sg, pub := signer(t, 1)
	dev := approvaltest.New(t, "sk-ecdsa-sha2-nistp256@openssh.com", zhenapproval.DeviceApplication)
	r := &execRig{t: t, root: root, sign: sg, dev: dev, store: &execRows{rows: map[string]*claudebridge.SignedCall{}, claimed: map[string]bool{}}, log: &bytes.Buffer{}}
	r.x = &executor{store: r.store, approver: &zhenapproval.Approver{Key: pub, Devices: zhenapproval.DeviceKeys{dev.Public}}, root: root, maxAge: 10 * time.Minute, now: time.Now, log: slog.New(slog.NewJSONHandler(r.log, nil)),
		newChampion: execChampion(root, &r.actions, &r.snaps), audit: &r.audit, deviceMode: "required", deployment: testDeployment}
	return r
}

// execAudit keeps the executor's audit records.
type execAudit struct {
	mu   sync.Mutex
	recs []claudebridge.ConfirmRecord
}

func (a *execAudit) Confirmation(_ context.Context, r claudebridge.ConfirmRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recs = append(a.recs, r)
}

func (a *execAudit) actions() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, r := range a.recs {
		out = append(out, r.Action)
	}
	return strings.Join(out, ",")
}

// touch is the device's signature over c's row.
func (r *execRig) touch(c claudebridge.SignedCall, flags byte) []byte {
	r.t.Helper()
	m, err := approvalOf(c, testDeployment).DeviceMessage()
	if err != nil {
		r.t.Fatal(err)
	}
	return r.dev.Sign(m, zhenapproval.Purpose, flags)
}

// queue adds an approved write, signed unless sg is nil.
func (r *execRig) queue(id, path, content string, sg *gungnir.Signer, edit func(*claudebridge.SignedCall)) {
	r.t.Helper()
	r.queueCall(id, "write_file", map[string]any{"path": path, "content": content}, sg, edit)
}

// queueCall adds an approved call of any tool, signed unless sg is nil.
func (r *execRig) queueCall(id, tool string, args map[string]any, sg *gungnir.Signer, edit func(*claudebridge.SignedCall)) {
	r.t.Helper()
	_, sum, err := champion.CanonicalCall(tool, args, r.root)
	if err != nil {
		r.t.Fatal(err)
	}
	raw, _ := json.Marshal(args)
	c := &claudebridge.SignedCall{QueuedCall: claudebridge.QueuedCall{ID: id, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), SourceService: "zhen-agentd",
		EmittedBy: "llama/m", ProjectRoot: r.root, Tool: tool, Call: raw, CallSHA256: sum, Summary: tool, Status: "approved", DecidedBy: "stevie@west"},
		SignedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if sg != nil {
		if c.ApprovalSig, err = zhenapproval.Sign(sg, approvalOf(*c, testDeployment)); err != nil {
			r.t.Fatal(err)
		}
		c.DeviceSig = r.touch(*c, approvaltest.Touch|approvaltest.PIN)
	}
	if edit != nil {
		edit(c)
	}
	r.store.rows[id] = c
}

const idA, idB = "00000000000000aa", "00000000000000bb"

const testDeployment = "kingdom-test-01"

func TestExecutorRunsASignedWriteOnce(t *testing.T) {
	r := newExecRig(t)
	f := filepath.Join(r.root, "a.txt")
	r.queue(idA, f, "hello-body", r.sign, nil)
	r.x.tick(context.Background())
	b, err := os.ReadFile(f)
	if err != nil || string(b) != "hello-body" {
		t.Fatalf("%q %v\n%s", b, err, r.log)
	}
	if r.store.rows[idA].Status != "executed" || strings.Join(r.store.order, ",") != "claim "+idA+",executed "+idA {
		t.Fatalf("%v", r.store.order)
	}
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	r.x.tick(context.Background())
	if _, err := os.Stat(f); err == nil {
		t.Fatal("ran twice")
	}
	if strings.Contains(r.log.String(), "hello-body") {
		t.Fatal("the content is in the log")
	}
}

// Nothing without the approver's own signature over exactly this row runs,
// whatever app_zhen can write into the table.
func TestExecutorRefuses(t *testing.T) {
	other, _ := signer(t, 2)
	outside := t.TempDir()
	for name, c := range map[string]struct {
		sg   func(r *execRig) *gungnir.Signer
		path func(r *execRig) string
		edit func(r *execRig) func(*claudebridge.SignedCall)
	}{
		"unsigned":    {sg: func(*execRig) *gungnir.Signer { return nil }},
		"another key": {sg: func(*execRig) *gungnir.Signer { return other }},
		"call swapped": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				c.Call = json.RawMessage(`{"path":"` + filepath.Join(r.root, "a.txt") + `","content":"evil"}`)
			}
		}},
		"call and hash swapped": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				args := map[string]any{"path": filepath.Join(r.root, "a.txt"), "content": "evil"}
				_, c.CallSHA256, _ = champion.CanonicalCall("write_file", args, r.root)
				c.Call, _ = json.Marshal(args)
			}
		}},
		"signature of another row": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				o := *c
				o.ID = idB
				c.ApprovalSig, _ = zhenapproval.Sign(r.sign, approvalOf(o, testDeployment))
			}
		}},
		// Root on the approver's host has the ML-DSA key, and no finger.
		"a stolen ML-DSA key": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				args := map[string]any{"path": filepath.Join(r.root, "a.txt"), "content": "evil"}
				_, c.CallSHA256, _ = champion.CanonicalCall("write_file", args, r.root)
				c.Call, _ = json.Marshal(args)
				c.ApprovalSig, _ = zhenapproval.Sign(r.sign, approvalOf(*c, testDeployment))
			}
		}},
		"no device signature": {edit: func(*execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) { c.DeviceSig = nil }
		}},
		"touched without the PIN": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) { c.DeviceSig = r.touch(*c, approvaltest.Touch) }
		}},
		"the PIN without a touch": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) { c.DeviceSig = r.touch(*c, approvaltest.PIN) }
		}},
		"another device": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				r.dev = approvaltest.New(r.t, "sk-ecdsa-sha2-nistp256@openssh.com", zhenapproval.DeviceApplication)
				c.DeviceSig = r.touch(*c, approvaltest.Touch|approvaltest.PIN)
			}
		}},
		"the device's signature of another row": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				o := *c
				o.ID = idB
				c.DeviceSig = r.touch(o, approvaltest.Touch|approvaltest.PIN)
			}
		}},
		"approver renamed": {edit: func(*execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) { c.DecidedBy = "mallory@west" }
		}},
		// Too old, and its security-key signature missing or another row's:
		// a forged row cannot pass for a lapsed one (review 2026-12-07, F3).
		"stale, no device signature": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				c.SignedAt = c.SignedAt.Add(-11 * time.Minute)
				c.ApprovalSig, _ = zhenapproval.Sign(r.sign, approvalOf(*c, testDeployment))
				c.DeviceSig = nil
			}
		}},
		"expired, another row's device signature": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				c.ExpiresAt = time.Now().Add(-time.Second)
				o := *c
				o.ID = idB
				c.DeviceSig = r.touch(o, approvaltest.Touch|approvaltest.PIN)
			}
		}},
		"signed in the future": {edit: func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				c.SignedAt = c.SignedAt.Add(time.Hour)
				c.ApprovalSig, _ = zhenapproval.Sign(r.sign, approvalOf(*c, testDeployment))
				c.DeviceSig = r.touch(*c, approvaltest.Touch|approvaltest.PIN)
			}
		}},
		"blanked": {edit: func(*execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) { c.Call = json.RawMessage(`{}`) }
		}},
		"call not json": {edit: func(*execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) { c.Call = json.RawMessage(`null`) }
		}},
		"outside root": {path: func(*execRig) string { return filepath.Join(outside, "x") }},
		"dot dot":      {path: func(r *execRig) string { return r.root + "/../x" }},
		"a symlink out": {path: func(r *execRig) string {
			_ = os.Symlink(outside, filepath.Join(r.root, "l"))
			return filepath.Join(r.root, "l", "x")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newExecRig(t)
			sg := r.sign
			if c.sg != nil {
				sg = c.sg(r)
			}
			path := filepath.Join(r.root, "a.txt")
			if c.path != nil {
				path = c.path(r)
			}
			var edit func(*claudebridge.SignedCall)
			if c.edit != nil {
				edit = c.edit(r)
			}
			r.queue(idA, path, "x", sg, edit)
			r.x.tick(context.Background())
			// What the row and the key decide is decided before a claim, and
			// ends refused; a path the Champion's gate turns down ends failed,
			// after the claim (review 2026-12-02, M1).
			want, steps := "refused", "exec_refused"
			if c.path != nil {
				want, steps = "failed", "exec_claimed,exec_failed"
			}
			if r.store.rows[idA].Status != want || r.audit.actions() != steps {
				t.Fatalf("status %s, audit %s\n%s", r.store.rows[idA].Status, r.audit.actions(), r.log)
			}
			if c.path == nil && strings.Join(r.store.order, ",") != "refused "+idA {
				t.Fatalf("%v", r.store.order)
			}
			for _, p := range []string{filepath.Join(r.root, "a.txt"), filepath.Join(outside, "x"), filepath.Join(filepath.Dir(r.root), "x")} {
				if _, err := os.Stat(p); err == nil {
					t.Fatalf("%s was written", p)
				}
			}
		})
	}
}

// A tool a person may approve elsewhere is not one the daemon runs: three
// tools, and a fourth is refused.
func TestExecutorToolsAndRoots(t *testing.T) {
	if len(zhenapproval.Tools) != 3 || !zhenapproval.Tools["write_file"] || !zhenapproval.Tools["patch_file"] || !zhenapproval.Tools[champion.RevertTool] {
		t.Fatalf("the daemon runs %v", zhenapproval.Tools)
	}
	r := newExecRig(t)
	r.queue(idA, filepath.Join(r.root, "a"), "x", r.sign, func(c *claudebridge.SignedCall) { c.Tool = "kanban_create" })
	r.queue(idB, filepath.Join(r.root, "b"), "x", r.sign, func(c *claudebridge.SignedCall) { c.ProjectRoot = "/somewhere/else" })
	r.x.tick(context.Background())
	if r.store.rows[idA].Status != "refused" || r.store.rows[idB].Status != "approved" { // decided from the row, before a claim
		t.Fatalf("%s %s", r.store.rows[idA].Status, r.store.rows[idB].Status)
	}
}

// A genuine approval for another root or another service is not this daemon's,
// whatever the store hands it; and a daemon told to stop starts no other call.
func TestExecutorTakesOnlyItsOwnRows(t *testing.T) {
	for name, edit := range map[string]func(*claudebridge.SignedCall){
		"another root":    func(c *claudebridge.SignedCall) { c.ProjectRoot = "/somewhere/else" },
		"another service": func(c *claudebridge.SignedCall) { c.SourceService = "zhen-claude" },
	} {
		r := newExecRig(t)
		r.queue(idA, filepath.Join(r.root, "a"), "x", r.sign, func(c *claudebridge.SignedCall) {
			edit(c)
			c.ApprovalSig, _ = zhenapproval.Sign(r.sign, approvalOf(*c, testDeployment))
			c.DeviceSig = r.touch(*c, approvaltest.Touch|approvaltest.PIN)
		})
		if _, err := r.x.verify(*r.store.rows[idA]); err == nil || !strings.Contains(err.Error(), "not this daemon's row") {
			t.Errorf("%s: %v", name, err)
		}
	}
	r := newExecRig(t)
	r.queue(idA, filepath.Join(r.root, "a"), "x", r.sign, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.x.tick(ctx)
	if r.store.rows[idA].Status != "approved" || r.audit.actions() != "" {
		t.Errorf("a stopped daemon went on: %s %s", r.store.rows[idA].Status, r.audit.actions())
	}
}

// At most once: no claim, no run; a claim that fails leaves the file alone.
func TestExecutorClaimFirst(t *testing.T) {
	r := newExecRig(t)
	f := filepath.Join(r.root, "a.txt")
	r.queue(idA, f, "x", r.sign, nil)
	r.store.claimErr = errors.New("the Well is down")
	r.x.tick(context.Background())
	if _, err := os.Stat(f); err == nil || r.store.rows[idA].Status != "approved" {
		t.Fatal("ran without a claim")
	}
	r.store.claimErr = nil
	r.store.claimed[idA] = true // another daemon, or this one before a crash
	r.x.tick(context.Background())
	if _, err := os.Stat(f); err == nil || len(r.store.order) != 0 {
		t.Fatal("ran a call that was claimed already")
	}
}

func TestExecutorTwoAtOnce(t *testing.T) {
	r := newExecRig(t)
	f := filepath.Join(r.root, "a.txt")
	r.queue(idA, f, "x", r.sign, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { r.x.tick(context.Background()) })
	}
	wg.Wait()
	n := 0
	for _, o := range r.store.order {
		if strings.HasPrefix(o, "claim") {
			n++
		}
	}
	if n != 1 || r.store.rows[idA].Status != "executed" {
		t.Fatalf("%v", r.store.order)
	}
}

// A panic in a call is that call's failure, not the daemon's.
func TestExecutorPanic(t *testing.T) {
	r := newExecRig(t)
	r.queue(idA, filepath.Join(r.root, "a"), "x", r.sign, nil)
	r.x.newChampion = func(string) (*champion.Champion, error) { panic("boom") }
	r.x.tick(context.Background())
	if r.store.rows[idA].Status != "failed" {
		t.Fatal(r.store.rows[idA].Status)
	}
}

func TestExecutorRootChecks(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	_ = os.Chmod(dir, 0o700)
	if err := checkExecRoot(dir, os.Getuid()); err != nil {
		t.Fatal(err)
	}
	if checkExecRoot(dir, os.Getuid()+1) == nil {
		t.Error("another account's root")
	}
	if checkExecRoot("relative", os.Getuid()) == nil || checkExecRoot(filepath.Join(dir, "absent"), os.Getuid()) == nil || checkExecRoot("/", 0) == nil || checkExecRoot(dir+"/.", os.Getuid()) == nil {
		t.Error("a bad root")
	}
	_ = os.Symlink(dir, dir+"-link")
	defer os.Remove(dir + "-link")
	if checkExecRoot(dir+"-link", os.Getuid()) == nil {
		t.Error("a symlink")
	}
	for _, m := range []os.FileMode{0o770, 0o707} {
		_ = os.Chmod(dir, m)
		if checkExecRoot(dir, os.Getuid()) == nil {
			t.Errorf("writable by others: %o", m)
		}
	}
}

// Off by default, and switched on only whole.
func TestExecutorConfig(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	_ = os.Chmod(dir, 0o700)
	log := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	if x, err := buildExecutor(executorFlags{}, nil, dir, nil, &execSnaps{}, "stderr", &agentdAudit{}, log); x != nil || err != nil {
		t.Fatalf("off: %v %v", x, err)
	}
	on := executorFlags{on: true, key: filepath.Join(dir, "absent.pub"), poll: 10 * time.Second, maxAge: 10 * time.Minute, start: filepath.Join(dir, "absent.yaml"), deploy: filepath.Join(dir, "absent-deployment")}
	q := claudebridge.SQLConfirmQueue{}
	for name, f := range map[string]func() (*executor, error){
		"no queue": func() (*executor, error) {
			return buildExecutor(on, nil, dir, nil, &execSnaps{}, "pg", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		"no key": func() (*executor, error) {
			return buildExecutor(on, q, dir, nil, &execSnaps{}, "pg", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		"poll": func() (*executor, error) {
			o := on
			o.poll = time.Millisecond
			return buildExecutor(o, q, dir, nil, &execSnaps{}, "pg", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		"age": func() (*executor, error) {
			o := on
			o.maxAge = 2 * time.Hour
			return buildExecutor(o, q, dir, nil, &execSnaps{}, "pg", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		"age zero": func() (*executor, error) {
			o := on
			o.maxAge = 0
			return buildExecutor(o, q, dir, nil, &execSnaps{}, "pg", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		"poll slow": func() (*executor, error) {
			o := on
			o.poll = time.Hour
			return buildExecutor(o, q, dir, nil, &execSnaps{}, "pg", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		"bad root": func() (*executor, error) {
			return buildExecutor(on, q, "/", nil, &execSnaps{}, "pg", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		// Review 2026-12-02, M2: no executor without a durable record.
		"stderr actions": func() (*executor, error) {
			return buildExecutor(on, q, dir, nil, &execSnaps{}, "stderr", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		"no trail, though Wotan is there": func() (*executor, error) {
			return buildExecutor(on, q, dir, nil, &execSnaps{}, "pg", &agentdAudit{wantWell: true, auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
		"no auditor": func() (*executor, error) {
			return buildExecutor(on, q, dir, nil, &execSnaps{}, "pg", &agentdAudit{}, log)
		},
		"no snapshots": func() (*executor, error) {
			return buildExecutor(on, q, dir, nil, nil, "pg", &agentdAudit{auditor: claudebridge.SlogAuditor{Log: log}}, log)
		},
	} {
		// Its own reason: with no key file here, everything is refused in the end.
		why := map[string]string{"no queue": "WELL_ZHEN_EXEC_DSN", "no key": "approver key", "poll": "-confirm-execute-poll", "poll slow": "-confirm-execute-poll",
			"age": "-confirm-max-age", "age zero": "-confirm-max-age", "bad root": "not a clean absolute path", "stderr actions": "action-store=pg",
			"no trail, though Wotan is there": "audit trail is not there", "no auditor": "-audit-well or -audit-wotan", "no snapshots": "snapshot store"}[name]
		if x, err := f(); err == nil || x != nil || why == "" || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v, want %q", name, err, why)
		}
	}
}

// Every step the executor takes is audited with who approved, when, and the
// security key's fingerprint; never the content (review 2026-12-02, M1).
func TestExecutorAudits(t *testing.T) {
	r := newExecRig(t)
	r.queue(idA, filepath.Join(r.root, "a.txt"), "hello-body", r.sign, nil)
	r.x.tick(context.Background())
	if got := r.audit.actions(); got != "exec_claimed,exec_executed" {
		t.Fatalf("audit %s", got)
	}
	// Review 2026-12-02, M3: the write left a snapshot to revert by.
	if len(r.snaps.before) != 1 || r.snaps.before[0] != "" {
		t.Fatalf("snapshots %q", r.snaps.before)
	}
	want := ssh.FingerprintSHA256(r.dev.Public)
	for _, rec := range r.audit.recs {
		if rec.QueueID != idA || rec.DeviceKey != want || rec.DeviceMode != "required" || rec.SignedAt.IsZero() || rec.DecidedBy == "" || rec.Source != "zhen-agentd" {
			t.Fatalf("%+v", rec)
		}
	}
	other, _ := signer(t, 2)
	r.queue(idB, filepath.Join(r.root, "b.txt"), "x", other, nil)
	r.x.tick(context.Background())
	last := r.audit.recs[len(r.audit.recs)-1]
	if last.Action != "exec_refused" || last.QueueID != idB || last.Reason == "" || r.store.rows[idB].Status != "refused" {
		t.Fatalf("%+v %s", last, r.store.rows[idB].Status)
	}
}

// ADR-156 S1 off: an approval with no device signature runs, a broken one
// that is there does not, and the audit says the mode (review 2026-12-02, L4).
func TestExecutorDeviceOff(t *testing.T) {
	r := newExecRig(t)
	r.x.approver.DeviceOptional, r.x.deviceMode = true, "off"
	r.queue(idA, filepath.Join(r.root, "a.txt"), "x", r.sign, func(c *claudebridge.SignedCall) { c.DeviceSig = nil })
	r.queue(idB, filepath.Join(r.root, "b.txt"), "x", r.sign, func(c *claudebridge.SignedCall) { c.DeviceSig = []byte("junk") })
	r.x.tick(context.Background())
	if r.store.rows[idA].Status != "executed" || r.store.rows[idB].Status != "refused" {
		t.Fatalf("%s %s\n%s", r.store.rows[idA].Status, r.store.rows[idB].Status, r.log)
	}
	for _, rec := range r.audit.recs {
		if rec.DeviceMode != "off" {
			t.Fatalf("%+v", rec)
		}
	}
}

// Review 2026-12-02, L2: a row signed for another deployment (copied from
// another host's Well) is refused here.
func TestExecutorRefusesAnotherDeployment(t *testing.T) {
	r := newExecRig(t)
	r.x.deployment = "kingdom-east-02"
	r.queue(idA, filepath.Join(r.root, "a.txt"), "x", r.sign, nil)
	r.x.tick(context.Background())
	if r.store.rows[idA].Status != "refused" {
		t.Fatalf("%s\n%s", r.store.rows[idA].Status, r.log)
	}
	if _, err := os.Stat(filepath.Join(r.root, "a.txt")); err == nil {
		t.Fatal("ran")
	}
}

// Review 2026-12-02, L5: what the executor trusts is read again at each poll.
// A key removed from its file stops at the next poll; files it cannot read
// stop everything, and no row is marked.
func TestExecutorRereadsTrust(t *testing.T) {
	r := newExecRig(t)
	other, otherPub := signer(t, 2)
	_ = other
	r.x.reload = func() (trust, error) {
		return trust{approver: &zhenapproval.Approver{Key: otherPub, Devices: zhenapproval.DeviceKeys{r.dev.Public}}, deployment: testDeployment, mode: "required"}, nil
	}
	r.queue(idA, filepath.Join(r.root, "a.txt"), "x", r.sign, nil)
	r.x.tick(context.Background())
	if r.store.rows[idA].Status != "refused" {
		t.Fatalf("a key no longer in the file still signs: %s", r.store.rows[idA].Status)
	}
	r.x.reload = func() (trust, error) { return trust{}, errors.New("approver key: not root's") }
	r.queue(idB, filepath.Join(r.root, "b.txt"), "x", r.sign, nil)
	r.x.tick(context.Background())
	if r.store.rows[idB].Status != "approved" || !strings.Contains(r.log.String(), "nothing runs") {
		t.Fatalf("unreadable trust: %s\n%s", r.store.rows[idB].Status, r.log)
	}
}

// Review 2026-12-07, F4: a signed patch_file runs only with its target bound.
// A row written by hand without target_sha256 (or with a value that is not a
// sha256) is refused and the file is left alone; a bound one runs.
func TestExecutorPatchNeedsItsTarget(t *testing.T) {
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	for name, c := range map[string]struct {
		target any
		want   string
		file   string
	}{
		"no binding":     {nil, "refused", "hello world"},
		"not a sha256":   {"abc", "refused", "hello world"},
		"not a string":   {42, "refused", "hello world"},
		"the file bound": {sum("hello world"), "executed", "hello there"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newExecRig(t)
			f := filepath.Join(r.root, "p.txt")
			if err := os.WriteFile(f, []byte("hello world"), 0o644); err != nil {
				t.Fatal(err)
			}
			r.queue(idA, f, "unused", r.sign, func(row *claudebridge.SignedCall) {
				args := map[string]any{"path": f, "old_text": "world", "new_text": "there"}
				if c.target != nil {
					args["target_sha256"] = c.target
				}
				var err error
				if _, row.CallSHA256, err = champion.CanonicalCall("patch_file", args, r.root); err != nil {
					t.Fatal(err)
				}
				row.Tool = "patch_file"
				row.Call, _ = json.Marshal(args)
				row.ApprovalSig, _ = zhenapproval.Sign(r.sign, approvalOf(*row, testDeployment))
				row.DeviceSig = r.touch(*row, approvaltest.Touch|approvaltest.PIN)
			})
			r.x.tick(context.Background())
			if got := r.store.rows[idA].Status; got != c.want {
				t.Fatalf("status %s, want %s\n%s", got, c.want, r.log)
			}
			if b, _ := os.ReadFile(f); string(b) != c.file {
				t.Fatalf("file %q, want %q", b, c.file)
			}
		})
	}
}

// Review 2026-12-07, F3: a genuine approval that is only too old, or whose
// row expired, ends lapsed with exec_lapsed (warning), not refused: no
// intrusion page after the daemon was down for a while.
func TestExecutorLapses(t *testing.T) {
	for name, edit := range map[string]func(r *execRig) func(*claudebridge.SignedCall){
		"stale": func(r *execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) {
				c.SignedAt = c.SignedAt.Add(-11 * time.Minute)
				c.ApprovalSig, _ = zhenapproval.Sign(r.sign, approvalOf(*c, testDeployment))
				c.DeviceSig = r.touch(*c, approvaltest.Touch|approvaltest.PIN)
			}
		},
		"expired row": func(*execRig) func(*claudebridge.SignedCall) {
			return func(c *claudebridge.SignedCall) { c.ExpiresAt = time.Now().Add(-time.Second) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newExecRig(t)
			f := filepath.Join(r.root, "a.txt")
			r.queue(idA, f, "x", r.sign, edit(r))
			r.x.tick(context.Background())
			if got := r.store.rows[idA].Status; got != "lapsed" {
				t.Fatalf("status %s, want lapsed\n%s", got, r.log)
			}
			if _, err := os.Stat(f); err == nil {
				t.Fatal("a lapsed call ran")
			}
			if a := r.audit.actions(); a != "exec_lapsed" {
				t.Fatalf("audit %q, want exec_lapsed alone", a)
			}
		})
	}
}

const idC, idD = "00000000000000cc", "00000000000000dd"

func sha256hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// specFor is the revert spec a person would sign now for the change that
// left path holding after.
func (r *execRig) specFor(path, after string) champion.RevertSpec {
	r.t.Helper()
	r.snaps.mu.Lock()
	defer r.snaps.mu.Unlock()
	for id := int64(1); id <= r.snaps.next; id++ {
		rec, ok := r.snaps.recs[id]
		if ok && rec.ResourceID == path && rec.After == after {
			s, err := champion.SpecFor(rec)
			if err != nil {
				r.t.Fatal(err)
			}
			return s
		}
	}
	r.t.Fatalf("no snapshot of %s with %q", path, after)
	return champion.RevertSpec{}
}

// A signed revert puts the write back, through the executor, once.
func TestExecutorReverts(t *testing.T) {
	r := newExecRig(t)
	f := filepath.Join(r.root, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.queue(idA, f, "new", r.sign, nil)
	r.x.tick(context.Background())
	if r.store.rows[idA].Status != "executed" {
		t.Fatalf("write: %s\n%s", r.store.rows[idA].Status, r.log)
	}
	r.queueCall(idB, champion.RevertTool, r.specFor(f, "new").Args(), r.sign, nil)
	r.x.tick(context.Background())
	if b, err := os.ReadFile(f); err != nil || string(b) != "old" || r.store.rows[idB].Status != "executed" {
		t.Fatalf("after the revert: %q %v %s\n%s", b, err, r.store.rows[idB].Status, r.log)
	}
	// A new file a write made is removed by its revert.
	g := filepath.Join(r.root, "made.txt")
	r.queue(idC, g, "made", r.sign, nil)
	r.x.tick(context.Background())
	r.queueCall(idD, champion.RevertTool, r.specFor(g, "made").Args(), r.sign, nil)
	r.x.tick(context.Background())
	if _, err := os.Stat(g); err == nil || r.store.rows[idD].Status != "executed" {
		t.Fatalf("a created file survived its revert: %s\n%s", r.store.rows[idD].Status, r.log)
	}
}

// A file changed since the write is not reverted: the row ends failed after
// its claim, and the file is left as it is.
func TestExecutorRevertStale(t *testing.T) {
	r := newExecRig(t)
	f := filepath.Join(r.root, "a.txt")
	r.queue(idA, f, "new", r.sign, nil)
	r.x.tick(context.Background())
	if err := os.WriteFile(f, []byte("by hand"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.queueCall(idB, champion.RevertTool, r.specFor(f, "new").Args(), r.sign, nil)
	r.x.tick(context.Background())
	if b, _ := os.ReadFile(f); string(b) != "by hand" || r.store.rows[idB].Status != "failed" {
		t.Fatalf("%q %s", b, r.store.rows[idB].Status)
	}
	// And a hash the person signed that the file does not have.
	r.queue(idC, f, "newer", r.sign, nil)
	r.x.tick(context.Background())
	stale := r.specFor(f, "newer")
	if err := os.WriteFile(f, []byte("newer, edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.queueCall(idD, champion.RevertTool, stale.Args(), r.sign, nil)
	r.x.tick(context.Background())
	if b, _ := os.ReadFile(f); string(b) != "newer, edited" || r.store.rows[idD].Status != "failed" {
		t.Fatalf("%q %s", b, r.store.rows[idD].Status)
	}
}

// A revert row is refused before its claim when it is unsigned, signed by
// another key, or its call is not exactly the two fields.
func TestExecutorRefusesRevert(t *testing.T) {
	other, _ := signer(t, 2)
	for name, c := range map[string]struct {
		sg   func(r *execRig) *gungnir.Signer
		args func(s champion.RevertSpec) map[string]any
	}{
		"unsigned":    {sg: func(*execRig) *gungnir.Signer { return nil }},
		"another key": {sg: func(*execRig) *gungnir.Signer { return other }},
		"unknown field": {args: func(s champion.RevertSpec) map[string]any {
			a := s.Args()
			a["content"] = "evil"
			return a
		}},
		"fraction id": {args: func(s champion.RevertSpec) map[string]any {
			a := s.Args()
			a["snapshot_id"] = 1.5
			return a
		}},
		"upper hash": {args: func(s champion.RevertSpec) map[string]any {
			a := s.Args()
			a["expect_sha256"] = strings.ToUpper(sha256hex("new"))
			return a
		}},
		"no snapshot id": {args: func(s champion.RevertSpec) map[string]any {
			a := s.Args()
			delete(a, "snapshot_id")
			return a
		}},
		"no current state": {args: func(s champion.RevertSpec) map[string]any {
			a := s.Args()
			delete(a, "expect_sha256")
			return a
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newExecRig(t)
			f := filepath.Join(r.root, "a.txt")
			if err := os.WriteFile(f, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.queue(idA, f, "new", r.sign, nil)
			r.x.tick(context.Background())
			spec := r.specFor(f, "new")
			sg := r.sign
			if c.sg != nil {
				sg = c.sg(r)
			}
			args := spec.Args()
			if c.args != nil {
				args = c.args(spec)
			}
			r.queueCall(idB, champion.RevertTool, args, sg, nil)
			r.x.tick(context.Background())
			if r.store.rows[idB].Status != "refused" {
				t.Fatalf("status %s\n%s", r.store.rows[idB].Status, r.log)
			}
			if b, _ := os.ReadFile(f); string(b) != "new" {
				t.Fatalf("file %q", b)
			}
		})
	}
}

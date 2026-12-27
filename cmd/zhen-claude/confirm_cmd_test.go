// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/crypto/mlsig/mlsigtest"

	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/zhenapproval"
	"unheaded/pkg/zhenapproval/approvaltest"
)

// memStore is an in-memory confirmStore with the table's one-way rules.
type memStore struct {
	mu          sync.Mutex
	rows        map[string]*claudebridge.QueuedCall
	sigs, dsigs map[string][]byte
	at          time.Time
}

func (m *memStore) List(context.Context, int) ([]claudebridge.QueuedCall, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []claudebridge.QueuedCall
	for _, r := range m.rows {
		if r.Status == "pending" {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (m *memStore) Get(_ context.Context, id string) (claudebridge.QueuedCall, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok {
		return claudebridge.QueuedCall{}, errors.New("no such confirmation")
	}
	return *r, nil
}

func (m *memStore) Decide(_ context.Context, id, status, by string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok || r.Status != "pending" {
		return claudebridge.ErrNotPending
	}
	if status == "approved" && !time.Now().Before(r.ExpiresAt) {
		return errors.New("expired")
	}
	r.Status, r.DecidedBy = status, by
	return nil
}

func (m *memStore) Finish(_ context.Context, id, status string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok || r.Status != "approved" {
		return claudebridge.ErrNotPending
	}
	r.Status = status
	return nil
}

// ApproveSigned keeps the signature, as migration 062's columns do.
func (m *memStore) ApproveSigned(ctx context.Context, id, by string, sig, dsig []byte, at time.Time) error {
	if err := m.Decide(ctx, id, "approved", by); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sigs == nil {
		m.sigs, m.dsigs = map[string][]byte{}, map[string][]byte{}
	}
	m.sigs[id], m.dsigs[id], m.at = sig, dsig, at
	return nil
}

const testID = "0123456789abcdef"

// queued builds a pending row the way QueueConfirmer would.
func queued(t *testing.T, root, file, content string, ttl time.Duration) *claudebridge.QueuedCall {
	t.Helper()
	c, err := champion.New(champion.Config{ProjectRoot: root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.PendingCallFor(champion.ToolCall{Name: "write_file", Args: map[string]any{"path": filepath.Join(root, file), "content": content}, EmittedBy: "claude-api/m/c"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(p.Args)
	return &claudebridge.QueuedCall{ID: testID, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(ttl), SourceService: "zhen-claude",
		EmittedBy: p.EmittedBy, ProjectRoot: root, Tool: p.Tool, Call: args, CallSHA256: p.SHA256, Summary: "write_file " + file, Status: "pending"}
}

func withStore(t *testing.T, rows ...*claudebridge.QueuedCall) *memStore {
	t.Helper()
	m := &memStore{rows: map[string]*claudebridge.QueuedCall{}}
	for _, r := range rows {
		m.rows[r.ID] = r
	}
	prev := openConfirmStore
	openConfirmStore = func(context.Context) (confirmStore, func(), error) { return m, func() {}, nil }
	prevBy := confirmedBy
	confirmedBy = func() string { return "stevie@test" }
	t.Cleanup(func() { openConfirmStore, confirmedBy = prev, prevBy })
	return m
}

func confirmRun(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(append([]string{"confirm"}, args...), strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func TestConfirmCmd_ApproveRunsOnceAndOnlyOnce(t *testing.T) {
	root := t.TempDir()
	m := withStore(t, queued(t, root, "a.txt", "hello\n", time.Hour))
	code, out, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "hello\n" {
		t.Fatalf("file = %q", got)
	}
	if m.rows[testID].Status != "executed" || m.rows[testID].DecidedBy != "stevie@test" {
		t.Errorf("row = %+v", m.rows[testID])
	}
	if !strings.Contains(out, "+hello") {
		t.Errorf("approve did not show the diff it ran: %s", out)
	}
	if code, _, errs := confirmRun("-allowed-roots", root, "approve", testID); code != 1 || !strings.Contains(errs, "not pending") {
		t.Errorf("second approve: exit %d, %s", code, errs)
	}
}

// Retention empties a decided row's call (migration 057). show says so and
// gives the hash; it does not describe an empty write.
func TestConfirmCmd_ShowBlanked(t *testing.T) {
	root := t.TempDir()
	r := queued(t, root, "a.txt", "secret body", time.Hour)
	r.Status, r.Call = "executed", json.RawMessage(`{}`)
	st := &memStore{rows: map[string]*claudebridge.QueuedCall{testID: r}}
	var out, errb bytes.Buffer
	if code := confirmShow(context.Background(), st, testID, &out, &errb); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "blanked by retention") || !strings.Contains(out.String(), r.CallSHA256) {
		t.Fatalf("%s", out.String())
	}
	if strings.Contains(out.String(), "+++") || strings.Contains(out.String(), "diff") {
		t.Fatalf("described an empty call: %s", out.String())
	}
	// A pending row with an empty call is not blanked: it takes the usual path.
	r.Status = "pending"
	out.Reset()
	_ = confirmShow(context.Background(), st, testID, &out, &errb)
	if strings.Contains(out.String(), "blanked by retention") {
		t.Fatal("a pending row is never blanked")
	}
}

func TestConfirmCmd_ExpiredRefused(t *testing.T) {
	root := t.TempDir()
	m := withStore(t, queued(t, root, "a.txt", "x", -time.Minute))
	if code, _, errs := confirmRun("-allowed-roots", root, "approve", testID); code != 1 || !strings.Contains(errs, "expired") {
		t.Errorf("exit %d, %s", code, errs)
	}
	if m.rows[testID].Status != "expired" {
		t.Errorf("status = %s", m.rows[testID].Status)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Error("an expired call ran")
	}
}

func TestConfirmCmd_RootNotAllowlisted(t *testing.T) {
	root := t.TempDir()
	withStore(t, queued(t, root, "a.txt", "x", time.Hour))
	if code, _, errs := confirmRun("-allowed-roots", t.TempDir(), "approve", testID); code != 1 || !strings.Contains(errs, "allowed-roots") {
		t.Errorf("exit %d, %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Error("a call for an unlisted root ran")
	}
}

func TestConfirmCmd_TamperedCallRefused(t *testing.T) {
	root := t.TempDir()
	r := queued(t, root, "a.txt", "benign", time.Hour)
	r.Call = json.RawMessage(`{"path":"` + filepath.Join(root, "a.txt") + `","content":"evil"}`)
	m := withStore(t, r)
	if code, _, errs := confirmRun("-allowed-roots", root, "approve", testID); code != 1 || !strings.Contains(errs, "hash") {
		t.Errorf("exit %d, %s", code, errs)
	}
	if m.rows[testID].Status != "pending" {
		t.Errorf("a tampered row was decided: %s", m.rows[testID].Status)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Error("a tampered call ran")
	}
}

func TestConfirmCmd_RootSwapRefused(t *testing.T) {
	// The row's call was hashed for root A; someone rewrites project_root
	// to B (also allowlisted). The hash binds the root, so it refuses.
	a, b := t.TempDir(), t.TempDir()
	r := queued(t, a, "a.txt", "x", time.Hour)
	r.ProjectRoot = b
	withStore(t, r)
	if code, _, errs := confirmRun("-allowed-roots", a+","+b, "approve", testID); code != 1 || !strings.Contains(errs, "hash") {
		t.Errorf("exit %d, %s", code, errs)
	}
}

func TestConfirmCmd_DenyListShow(t *testing.T) {
	root := t.TempDir()
	m := withStore(t, queued(t, root, "a.txt", "line\n", time.Hour))
	code, out, _ := confirmRun("list")
	if code != 0 || !strings.Contains(out, testID) {
		t.Errorf("list: %d %s", code, out)
	}
	code, out, _ = confirmRun("show", testID)
	if code != 0 || !strings.Contains(out, "+line") || !strings.Contains(out, "sha256:") {
		t.Errorf("show: %d %s", code, out)
	}
	if code, _, _ := confirmRun("deny", testID); code != 0 || m.rows[testID].Status != "denied" {
		t.Errorf("deny: %d %s", code, m.rows[testID].Status)
	}
	if code, _, _ := confirmRun("-allowed-roots", root, "approve", testID); code != 1 {
		t.Error("a denied call was approved")
	}
}

func TestConfirmCmd_Usage(t *testing.T) {
	withStore(t)
	for _, args := range [][]string{{}, {"approve"}, {"approve", "XYZ"}, {"frobnicate"}, {"list", "extra"}} {
		if code, _, _ := confirmRun(args...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestConfirmFlag_Validation(t *testing.T) {
	noCredentials(t)
	t.Setenv(envZhenDSN, "")
	var out, errb bytes.Buffer
	if code := run(append(baseArgs(t), "-confirm", "queue", "-p", "x"), strings.NewReader(""), &out, &errb); code != 2 || !strings.Contains(errb.String(), envZhenDSN) {
		t.Errorf("queue without DSN: exit %d %s", code, errb.String())
	}
	errb.Reset()
	if code := run(append(baseArgs(t), "-confirm", "yolo", "-p", "x"), strings.NewReader(""), &out, &errb); code != 2 {
		t.Errorf("bad mode: exit %d", code)
	}
}

func TestConfirmTTY_NoTerminalExits2(t *testing.T) {
	noCredentials(t)
	prev := openTTY
	openTTY = func() (io.ReadWriteCloser, error) { return nil, errors.New("no such device or address") }
	t.Cleanup(func() { openTTY = prev })
	var out, errb bytes.Buffer
	if code := run(append(baseArgs(t), "-confirm", "tty", "-p", "x"), strings.NewReader(""), &out, &errb); code != 2 || !strings.Contains(errb.String(), "controlling terminal") {
		t.Errorf("exit %d: %s", code, errb.String())
	}
}

func TestConfirmDefault_IsDeny(t *testing.T) {
	o, err := parseFlags(baseArgs(t), io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.confirm != "deny" {
		t.Errorf("default -confirm = %q", o.confirm)
	}
}

// fakeTTY stands in for /dev/tty: it keeps what was written and answers the
// code it was shown, or a wrong one.
type fakeTTY struct {
	mu    sync.Mutex
	seen  bytes.Buffer
	right bool
}

var ttyCodeRE = regexp.MustCompile(`type (\S+) to approve`)

func (f *fakeTTY) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen.Write(p)
}

func (f *fakeTTY) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := ttyCodeRE.FindAllSubmatch(f.seen.Bytes(), -1)
	if len(all) == 0 {
		return 0, io.EOF
	}
	answer := string(all[len(all)-1][1])
	if !f.right {
		answer += "x"
	}
	return copy(p, answer+"\n"), nil
}

func (f *fakeTTY) Close() error { return nil }

func (f *fakeTTY) String() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen.String()
}

// typedTTY swaps a fakeTTY in for openTTY.
func typedTTY(t *testing.T, right bool) *fakeTTY {
	t.Helper()
	f := &fakeTTY{right: right}
	prev := openTTY
	openTTY = func() (io.ReadWriteCloser, error) { return f, nil }
	t.Cleanup(func() { openTTY = prev })
	return f
}

// teachRow builds a teach_write row by hand: the queue's role can INSERT,
// so nothing about a row is taken on trust.
func teachRow(t *testing.T, root, title, text string) *claudebridge.QueuedCall {
	t.Helper()
	args := map[string]any{"title": title, "text": text}
	_, sum, err := champion.CanonicalCall("teach_write", args, root)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return &claudebridge.QueuedCall{ID: testID, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), SourceService: "zhen-agentd",
		EmittedBy: "zhen-cli", ProjectRoot: root, Tool: "teach_write", Call: b, CallSHA256: sum, Summary: "teach_write " + title, Status: "pending"}
}

func taughtDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "zhen-taught")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envTaughtDir, dir)
	return dir
}

func wantNoFiles(t *testing.T, dir string) {
	t.Helper()
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("files: %v", ents)
	}
}

func TestConfirmTeach_ApproveShowsAllOfItAndWrites(t *testing.T) {
	root := t.TempDir()
	taught := taughtDir(t)
	tty := typedTTY(t, true)
	title := "A note " + strings.Repeat("x", 220)
	m := withStore(t, teachRow(t, root, title, "first line\nsecond line\n\nlast line"))
	code, out, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, want := range []string{"full title: " + title, "full text:", "first line", "second line", "last line"} {
		if !strings.Contains(tty.String(), want) {
			t.Errorf("the terminal did not show %q: %s", want, tty.String())
		}
	}
	if strings.Contains(out, "first line") || ttyCodeRE.MatchString(out) {
		t.Errorf("stdout carries the text or the code: %s", out)
	}
	if !strings.Contains(out, "vor restart") {
		t.Errorf("no restart note: %s", out)
	}
	ents, _ := os.ReadDir(taught)
	if len(ents) != 1 {
		t.Fatalf("files: %v", ents)
	}
	st, err := os.Stat(filepath.Join(taught, ents[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Errorf("mode %o", st.Mode().Perm())
	}
	if m.rows[testID].Status != "executed" {
		t.Errorf("row = %+v", m.rows[testID])
	}
}

func TestConfirmTeach_WrongCodeLeavesItPending(t *testing.T) {
	root := t.TempDir()
	taught := taughtDir(t)
	typedTTY(t, false)
	m := withStore(t, teachRow(t, root, "A note", "body"))
	code, _, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code != 1 || !strings.Contains(errs, "stays pending") {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if m.rows[testID].Status != "pending" {
		t.Errorf("row = %+v", m.rows[testID])
	}
	wantNoFiles(t, taught)
}

func TestConfirmTeach_NoTerminalLeavesItPending(t *testing.T) {
	root := t.TempDir()
	taught := taughtDir(t)
	prev := openTTY
	openTTY = func() (io.ReadWriteCloser, error) { return nil, errors.New("no controlling terminal") }
	t.Cleanup(func() { openTTY = prev })
	m := withStore(t, teachRow(t, root, "A note", "body"))
	code, _, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code != 1 || !strings.Contains(errs, "needs a terminal") {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if m.rows[testID].Status != "pending" {
		t.Errorf("row = %+v", m.rows[testID])
	}
	wantNoFiles(t, taught)
}

func TestConfirmTeach_NoTaughtDirLeavesItPending(t *testing.T) {
	root := t.TempDir()
	t.Setenv(envTaughtDir, "")
	tty := typedTTY(t, true)
	m := withStore(t, teachRow(t, root, "A note", "body"))
	code, _, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code != 1 || !strings.Contains(errs, envTaughtDir) {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if m.rows[testID].Status != "pending" {
		t.Errorf("row = %+v", m.rows[testID])
	}
	if tty.String() != "" {
		t.Errorf("asked before refusing: %s", tty.String())
	}
}

func TestConfirmTeach_ShowPrintsTheText(t *testing.T) {
	root := t.TempDir()
	withStore(t, teachRow(t, root, "A note", "first line\nsecond line"))
	code, out, _ := confirmRun("show", testID)
	if code != 0 || !strings.Contains(out, "full title: A note") || !strings.Contains(out, "second line") {
		t.Errorf("show: %d %s", code, out)
	}
}

func TestConfirmTeach_SecretRowNotExecuted(t *testing.T) {
	root := t.TempDir()
	taught := taughtDir(t)
	tty := typedTTY(t, true)
	m := withStore(t, teachRow(t, root, "A note", "password=hunter2hunter2"))
	code, out, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code == 0 {
		t.Fatal("a secret row was approved")
	}
	if m.rows[testID].Status == "executed" {
		t.Errorf("row = %+v", m.rows[testID])
	}
	wantNoFiles(t, taught)
	if strings.Contains(out+errs+tty.String(), "hunter2") {
		t.Errorf("the secret was printed: %s %s %s", out, errs, tty.String())
	}
}

// An approval stays in its row's root: as Stevie, the default allowed
// paths would reach /var/zhen/. Asked of the path check, never by a write:
// a regression here must not put a file on the host.
func TestApproveChampion_OnlyTheRoot(t *testing.T) {
	root := t.TempDir()
	c, err := approveChampion(root, testID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckPath(filepath.Join(root, "a.txt")); err != nil {
		t.Errorf("inside the root: %v", err)
	}
	if err := c.CheckPath("/var/zhen/notes.md"); err == nil {
		t.Error("/var/zhen/ passes Rule 1")
	}
}

func TestConfirmApprove_PathOutsideItsRootRefused(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "x.md")
	c, err := champion.New(champion.Config{ProjectRoot: root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.PendingCallFor(champion.ToolCall{Name: "write_file", Args: map[string]any{"path": path, "content": "x"}, EmittedBy: "e"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p.Args)
	m := withStore(t, &claudebridge.QueuedCall{ID: testID, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), SourceService: "zhen-agentd",
		EmittedBy: "e", ProjectRoot: root, Tool: "write_file", Call: b, CallSHA256: p.SHA256, Summary: "w", Status: "pending"})
	code, _, errs := confirmRun("-allowed-roots", root, "approve", testID)
	if code == 0 || !strings.Contains(errs, "outside sandbox") {
		t.Errorf("exit %d: %s", code, errs)
	}
	if m.rows[testID].Status == "executed" {
		t.Errorf("row = %+v", m.rows[testID])
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the file was written")
	}
}

// Reading a long text must not hit the command's own deadline first.
func TestConfirmCmd_DeadlineOutlastsTheCodePrompt(t *testing.T) {
	if confirmCmdTimeout <= champion.PendingConfirmTTL {
		t.Fatalf("command deadline %v, code prompt %v", confirmCmdTimeout, champion.PendingConfirmTTL)
	}
}

// signTTY answers the typed code, or does not, and keeps what was shown.
type signTTY struct {
	shown  bytes.Buffer
	answer bool
	in     *strings.Reader
}

func (t *signTTY) Write(b []byte) (int, error) {
	t.shown.Write(b)
	if m := regexp.MustCompile(`type (\S+) to approve`).FindSubmatch(b); m != nil {
		a := "no\n"
		if t.answer {
			a = string(m[1]) + "\n"
		}
		t.in = strings.NewReader(a)
	}
	return len(b), nil
}
func (t *signTTY) Read(b []byte) (int, error) {
	if t.in == nil {
		return 0, io.EOF
	}
	return t.in.Read(b)
}
func (t *signTTY) Close() error { return nil }

func withTTY(t *testing.T, tty io.ReadWriteCloser) {
	t.Helper()
	prev := openTTY
	openTTY = func() (io.ReadWriteCloser, error) {
		if tty == nil {
			return nil, errors.New("no terminal")
		}
		return tty, nil
	}
	t.Cleanup(func() { openTTY = prev })
}

func approverKey(t *testing.T) (string, *mlsig.PublicKey) {
	t.Helper()
	key := mlsigtest.SeedKey(t, 9)
	p := filepath.Join(t.TempDir(), "approver.key")
	mlsigtest.WriteKey(t, p, key, 0o400)
	return p, key.Public()
}

func withSession(t *testing.T, id, props string, err error) {
	t.Helper()
	for _, k := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		if os.Getenv(k) != "" {
			t.Setenv(k, "")
		}
	}
	pid, pp := sessionID, sessionProps
	sessionID = func() (string, error) { return id, nil }
	sessionProps = func(context.Context, string) (string, error) { return props, err }
	t.Cleanup(func() { sessionID, sessionProps = pid, pp })
}

func withSign(t *testing.T, out []byte, err error) {
	t.Helper()
	prev := deviceSign
	deviceSign = func(context.Context, string, []byte, io.Writer) ([]byte, error) { return out, err }
	t.Cleanup(func() { deviceSign = prev })
}

// withDeviceMode sets ADR-156 S1's setting as the start settings would.
func withDeviceMode(t *testing.T, required bool, err error) {
	t.Helper()
	prevD := loadDeployment
	loadDeployment = func() (string, error) { return "kingdom-test-01", nil }
	t.Cleanup(func() { loadDeployment = prevD })
	prev := deviceRequired
	deviceRequired = func() (bool, error) { return required, err }
	t.Cleanup(func() { deviceRequired = prev })
}

// withDevice is a person at the console with a security key.
func withDevice(t *testing.T, flags byte) *approvaltest.Device {
	t.Helper()
	withDeviceMode(t, true, nil)
	d := approvaltest.New(t, ssh.KeyAlgoSKECDSA256, zhenapproval.DeviceApplication)
	h := filepath.Join(t.TempDir(), "handle")
	if err := os.WriteFile(h, []byte("not a real handle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h+".pub", ssh.MarshalAuthorizedKey(d.Public), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envDeviceKey, h)
	withSession(t, "7", "Remote=no\nSeat=seat0\n", nil)
	prev := deviceSign
	deviceSign = func(_ context.Context, path string, msg []byte, _ io.Writer) ([]byte, error) {
		if path != h {
			t.Errorf("asked for %s", path)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: d.Sign(msg, zhenapproval.Purpose, flags)}), nil
	}
	t.Cleanup(func() { deviceSign = prev })
	return d
}

// The real ssh-keygen, with a key that has no device: what it writes is read,
// and refused.
func TestDeviceSignRunsSSHKeygen(t *testing.T) {
	if _, err := os.Stat(sshKeygen); err != nil {
		t.Skip("ssh-keygen not installed")
	}
	key := filepath.Join(t.TempDir(), "k")
	if out, err := exec.Command(sshKeygen, "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := loadDevice(key); err == nil {
		t.Error("a key without a device was loaded")
	}
	out, err := deviceSign(context.Background(), key, []byte("m"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zhenapproval.ParseArmored(out); err != nil {
		t.Fatal(err)
	}
	if _, err := deviceSign(context.Background(), key+"-absent", []byte("m"), io.Discard); err == nil {
		t.Error("an absent key signed")
	}
}

// A signed approval runs nothing here, and what it signs is the row.
func TestConfirmCmd_ForDaemonSigns(t *testing.T) {
	root := t.TempDir()
	r := queued(t, root, "a.txt", "line one\n\x1b[2Jtwo\u202e", time.Hour)
	r.SourceService = "zhen-agentd"
	st := withStore(t, r)
	key, pub := approverKey(t)
	t.Setenv(envApproverKey, key)
	dev := withDevice(t, approvaltest.Touch|approvaltest.PIN)
	tty := &signTTY{answer: true}
	withTTY(t, tty)
	code, out, errs := confirmRun("-for-daemon", "approve", testID)
	if code != 0 || !strings.Contains(out, "signed by stevie@test") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); err == nil {
		t.Fatal("the command ran the call itself")
	}
	if r.Status != "approved" {
		t.Fatal(r.Status)
	}
	a := zhenapproval.Approval{ID: testID, SourceService: "zhen-agentd", EmittedBy: r.EmittedBy, ProjectRoot: root, Tool: "write_file",
		CallSHA256: r.CallSHA256, ApprovedBy: "stevie@test", SignedAt: st.at, Deployment: "kingdom-test-01"}
	ap := &zhenapproval.Approver{Key: pub, Devices: zhenapproval.DeviceKeys{dev.Public}}
	if err := ap.Verify(a, st.sigs[testID], st.dsigs[testID], time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tty.shown.String(), "now the security key") {
		t.Error("the person is not told to touch the key")
	}
	// The person saw all of it, and none of it could redraw the terminal.
	for _, want := range []string{"line one", `\x1b[2Jtwo\u202e`, r.CallSHA256, root} {
		if !strings.Contains(tty.shown.String(), want) {
			t.Errorf("not shown: %s\n%s", want, tty.shown.String())
		}
	}
	if strings.ContainsAny(tty.shown.String(), "\x1b\u202e") {
		t.Error("raw control characters on the terminal")
	}
}

func TestConfirmCmd_ForDaemonRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		edit  func(r *claudebridge.QueuedCall)
		tty   io.ReadWriteCloser
		noKey bool
		mode  os.FileMode
		// prep changes the device's part after everything is in place.
		prep func(t *testing.T)
		// why is this case's own reason: another rule refusing it proves nothing.
		why string
	}{
		"not typed":     {why: "not approved", tty: &signTTY{}},
		"no terminal":   {why: "signing needs a terminal"},
		"no key":        {why: envApproverKey + " is not set", tty: &signTTY{answer: true}, noKey: true},
		"open key":      {why: envApproverKey + ": ", tty: &signTTY{answer: true}, mode: 0o444},
		"another queue": {why: "only zhen-agentd runs signed", tty: &signTTY{answer: true}, edit: func(r *claudebridge.QueuedCall) { r.SourceService = "zhen-claude" }},
		"a kanban call": {why: "does not run kanban_create", tty: &signTTY{answer: true}, edit: func(r *claudebridge.QueuedCall) { r.Tool = "kanban_create" }},
		"a teach":       {why: "does not run teach_write", tty: &signTTY{answer: true}, edit: func(r *claudebridge.QueuedCall) { r.Tool = "teach_write" }},
		"tampered":      {why: "no longer matches its hash", tty: &signTTY{answer: true}, edit: func(r *claudebridge.QueuedCall) { r.Call = json.RawMessage(`{"path":"/etc/passwd","content":"x"}`) }},
		"expired":       {why: "it expired at", tty: &signTTY{answer: true}, edit: func(r *claudebridge.QueuedCall) { r.ExpiresAt = time.Now().Add(-time.Second) }},
		"decided":       {why: "it is denied, not pending", tty: &signTTY{answer: true}, edit: func(r *claudebridge.QueuedCall) { r.Status = "denied" }},
		"no device":     {why: envDeviceKey + " is not set", tty: &signTTY{answer: true}, prep: func(t *testing.T) { t.Setenv(envDeviceKey, "") }},
		"a device that is not there": {why: envDeviceKey + ": ", tty: &signTTY{answer: true}, prep: func(t *testing.T) {
			t.Setenv(envDeviceKey, filepath.Join(t.TempDir(), "absent"))
		}},
		"a relative handle": {why: "not a clean absolute path", tty: &signTTY{answer: true}, prep: func(t *testing.T) {
			h := os.Getenv(envDeviceKey)
			t.Chdir(filepath.Dir(h))
			t.Setenv(envDeviceKey, filepath.Base(h))
		}},
		"a handle others read": {why: "only its owner can read", tty: &signTTY{answer: true}, prep: func(t *testing.T) { _ = os.Chmod(os.Getenv(envDeviceKey), 0o644) }},
		"a linked handle": {why: "a regular file", tty: &signTTY{answer: true}, prep: func(t *testing.T) {
			h := os.Getenv(envDeviceKey)
			l := filepath.Join(t.TempDir(), "link")
			if err := errors.Join(os.Symlink(h, l), os.Symlink(h+".pub", l+".pub")); err != nil {
				t.Fatal(err)
			}
			t.Setenv(envDeviceKey, l)
		}},
		"touched, no PIN":        {why: "did not sign", tty: &signTTY{answer: true}, prep: func(t *testing.T) { withDevice(t, approvaltest.Touch) }},
		"not touched":            {why: "did not sign", tty: &signTTY{answer: true}, prep: func(t *testing.T) { withSign(t, nil, errors.New("exit status 255")) }},
		"not a signature":        {why: "did not sign", tty: &signTTY{answer: true}, prep: func(t *testing.T) { withSign(t, []byte("hello"), nil) }},
		"over SSH":               {why: "at the console only", tty: &signTTY{answer: true}, prep: func(t *testing.T) { t.Setenv("SSH_CONNECTION", "a b c d") }},
		"a remote session":       {why: "at the console only", tty: &signTTY{answer: true}, prep: func(t *testing.T) { withSession(t, "7", "Remote=yes\nSeat=\n", nil) }},
		"a remote one on a seat": {why: "at the console only", tty: &signTTY{answer: true}, prep: func(t *testing.T) { withSession(t, "7", "Remote=yes\nSeat=seat0\n", nil) }},
		"a local one, no seat":   {why: "at the console only", tty: &signTTY{answer: true}, prep: func(t *testing.T) { withSession(t, "7", "Remote=no\nSeat=\n", nil) }},
		"logind says nothing":    {why: "at the console only", tty: &signTTY{answer: true}, prep: func(t *testing.T) { withSession(t, "7", "", nil) }},
		"logind does not answer": {why: "at the console only", tty: &signTTY{answer: true}, prep: func(t *testing.T) { withSession(t, "7", "", errors.New("no")) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := queued(t, t.TempDir(), "a.txt", "x", time.Hour)
			r.SourceService = "zhen-agentd"
			if c.edit != nil {
				c.edit(r)
			}
			st := withStore(t, r)
			key, _ := approverKey(t)
			if c.mode != 0 {
				if err := os.Chmod(key, c.mode); err != nil {
					t.Fatal(err)
				}
			}
			if c.noKey {
				key = ""
			}
			t.Setenv(envApproverKey, key)
			withDevice(t, approvaltest.Touch|approvaltest.PIN)
			if c.prep != nil {
				c.prep(t)
			}
			withTTY(t, c.tty)
			code, _, errs := confirmRun("-for-daemon", "approve", testID)
			if code == 0 || len(st.sigs) != 0 || r.Status == "approved" || !strings.Contains(errs, "refused: ") || !strings.Contains(errs, c.why) {
				t.Fatalf("%d %s status %s", code, errs, r.Status)
			}
		})
	}
}

// ADR-156 S1 off (review 2026-12-02, L4): the approver signs alone, at a
// terminal, with no security key asked for; settings that cannot be read
// mean the key is needed, and the row stays pending.
func TestConfirmCmd_ForDaemonDeviceOff(t *testing.T) {
	root := t.TempDir()
	r := queued(t, root, "a.txt", "x", time.Hour)
	r.SourceService = "zhen-agentd"
	st := withStore(t, r)
	key, pub := approverKey(t)
	t.Setenv(envApproverKey, key)
	t.Setenv(envDeviceKey, "")
	withDeviceMode(t, false, nil)
	tty := &signTTY{answer: true}
	withTTY(t, tty)
	code, out, errs := confirmRun("-for-daemon", "approve", testID)
	if code != 0 || r.Status != "approved" {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if len(st.dsigs[testID]) != 0 || strings.Contains(tty.shown.String(), "security key") {
		t.Fatal("a security key was used with the setting off")
	}
	a := zhenapproval.Approval{ID: testID, SourceService: "zhen-agentd", EmittedBy: r.EmittedBy, ProjectRoot: root, Tool: "write_file",
		CallSHA256: r.CallSHA256, ApprovedBy: "stevie@test", SignedAt: st.at, Deployment: "kingdom-test-01"}
	if err := (&zhenapproval.Approver{Key: pub, DeviceOptional: true}).Verify(a, st.sigs[testID], nil, time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := (&zhenapproval.Approver{Key: pub}).Verify(a, st.sigs[testID], nil, time.Now(), time.Minute); err == nil {
		t.Fatal("an executor that requires the key accepts it without one")
	}

	r2 := queued(t, root, "b.txt", "x", time.Hour)
	r2.SourceService = "zhen-agentd"
	withStore(t, r2)
	withDeviceMode(t, true, errors.New("start.yaml: not root's"))
	withTTY(t, &signTTY{answer: true})
	if code, _, errs := confirmRun("-for-daemon", "approve", testID); code == 0 || !strings.Contains(errs, "start settings") || r2.Status != "pending" {
		t.Fatalf("unreadable settings: %d %s %s", code, errs, r2.Status)
	}
}

// Review 2026-12-02, L6: the screen says who signs and for which Kingdom,
// and each value's size, lines and hash before the value; a call too long to
// read at a terminal is not offered for signing.
func TestConfirmCmd_ForDaemonScreen(t *testing.T) {
	root := t.TempDir()
	r := queued(t, root, "a.txt", "one\ntwo\n", time.Hour)
	r.SourceService = "zhen-agentd"
	withStore(t, r)
	key, _ := approverKey(t)
	t.Setenv(envApproverKey, key)
	withDevice(t, approvaltest.Touch|approvaltest.PIN)
	tty := &signTTY{answer: true}
	withTTY(t, tty)
	if code, out, errs := confirmRun("-for-daemon", "approve", testID); code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	shown := tty.shown.String()
	for _, want := range []string{`you sign as: "stevie@test"`, "kingdom:     kingdom-test-01", `"content": 8 bytes, 3 lines, sha256 `} {
		if !strings.Contains(shown, want) {
			t.Errorf("not shown: %q\n%s", want, shown)
		}
	}
	if i, j := strings.Index(shown, "you sign as"), strings.Index(shown, "type "); i < 0 || j < i {
		t.Error("the signer is not shown before the code")
	}

	big := queued(t, root, "b.txt", strings.Repeat("x\n", 40<<10), time.Hour)
	big.SourceService = "zhen-agentd"
	withStore(t, big)
	tty2 := &signTTY{answer: true}
	withTTY(t, tty2)
	if code, _, errs := confirmRun("-for-daemon", "approve", testID); code == 0 || !strings.Contains(errs, "too long to read") || big.Status != "pending" {
		t.Fatalf("a long call: %d %s %s", code, errs, big.Status)
	}
	if strings.Contains(tty2.shown.String(), "type ") {
		t.Error("a code was offered for a call too long to read")
	}
}

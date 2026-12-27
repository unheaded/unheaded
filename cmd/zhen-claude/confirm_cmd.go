// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/gungnir"
	"unheaded/pkg/zhenapproval"
)

// `zhen-claude confirm list|show <id>|approve <id>|deny <id>|revert <action-id>` decides
// calls queued by -confirm queue (or zhen-agentd). It runs as Stevie, in
// his own process, with his own Well login (WELL_ZHEN_DSN, unheaded_zhen as
// app_zhen; ADR-149): nothing it does is visible to, or can be answered by,
// a model.

// envZhenDSN reaches Zhen's own tables (unheaded_zhen as app_zhen, ADR-149);
// envAppZhenDSN reaches the board (unheaded_app as app_zhen), and only the
// review command, which moves a card, needs it.
const (
	envZhenDSN    = "WELL_ZHEN_DSN"
	envAppZhenDSN = "WELL_APP_ZHEN_DSN"
)

// envTaughtDir names the zhen-taught directory for approving a teach_write
// row. Only this command reads it: no daemon has a taught dir.
const envTaughtDir = "ZHEN_TAUGHT_DIR"

// confirmCmdTimeout bounds one subcommand. It outlasts the wait for a typed
// code, with a minute left for the Well once the code is in.
const confirmCmdTimeout = champion.PendingConfirmTTL + time.Minute

// confirmStore is the queue as the subcommand uses it.
type confirmStore interface {
	List(ctx context.Context, limit int) ([]claudebridge.QueuedCall, error)
	Get(ctx context.Context, id string) (claudebridge.QueuedCall, error)
	Decide(ctx context.Context, id, status, by string) error
	Finish(ctx context.Context, id, status string) error
}

// openConfirmStore opens the queue. A variable so tests can stub it.
var openConfirmStore = func(ctx context.Context) (confirmStore, func(), error) {
	dsn := strings.TrimSpace(os.Getenv(envZhenDSN))
	if dsn == "" {
		return nil, func() {}, fmt.Errorf("%s is not set (unheaded_zhen as app_zhen); it is read from the environment only", envZhenDSN)
	}
	db, err := openWellDB(ctx, dsn)
	if err != nil {
		return nil, func() {}, fmt.Errorf("connect to the Well: %s", redactDSN(err.Error()))
	}
	return newWellConfirm(db), func() { _ = db.Close() }, nil
}

// confirmedBy names the human deciding: $USER@short-hostname.
var confirmedBy = func() string {
	u := os.Getenv("USER")
	if u == "" {
		u = "unknown"
	}
	h, _ := os.Hostname()
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	if h == "" {
		h = "localhost"
	}
	return u + "@" + h
}

func runConfirmCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("zhen-claude confirm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	roots := fs.String("allowed-roots", "", "comma-separated project roots an approval may run in (default: the current directory)")
	daemonRoot := fs.String("daemon-root", DefaultDaemonRoot, "with revert: zhen-agentd's project root; the change reverted must be under it")
	forDaemon := fs.Bool("for-daemon", false, "with approve: sign the approval and leave the call to zhen-agentd (-confirm-execute), which can open its own root and you cannot; needs the approver's key in "+envApproverKey+", a security key's handle in "+envDeviceKey+" and a terminal at this host's console")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: zhen-claude confirm [-allowed-roots a,b] [-for-daemon] [-daemon-root dir] list | show <id> | approve <id> | deny <id> | revert <action-id>")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return 2
	}
	verb := rest[0]
	var id string
	var actionID int64
	switch verb {
	case "revert":
		if len(rest) != 2 {
			_, _ = fmt.Fprintln(stderr, "zhen-claude confirm: want one action id")
			return 2
		}
		n, err := parseActionID(rest[1])
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "zhen-claude confirm:", err)
			return 2
		}
		actionID = n
	case "list":
		if len(rest) != 1 {
			fs.Usage()
			return 2
		}
	case "show", "approve", "deny":
		if len(rest) != 2 || !claudebridge.ValidQueueID(rest[1]) {
			_, _ = fmt.Fprintln(stderr, "zhen-claude confirm: want one 16-hex id")
			return 2
		}
		id = rest[1]
	default:
		fs.Usage()
		return 2
	}
	allowed, err := allowedRoots(*roots)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "zhen-claude confirm:", err)
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), confirmCmdTimeout)
	defer cancel()
	store, closeStore, err := openConfirmStore(ctx)
	defer closeStore()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "zhen-claude confirm:", err)
		return 1
	}
	switch verb {
	case "revert":
		return confirmRevert(ctx, store, actionID, *daemonRoot, stdout, stderr)
	case "list":
		return confirmList(ctx, store, stdout, stderr)
	case "show":
		return confirmShow(ctx, store, id, stdout, stderr)
	case "deny":
		if err := store.Decide(ctx, id, "denied", confirmedBy()); err != nil {
			_, _ = fmt.Fprintf(stderr, "zhen-claude confirm: deny %s: %v\n", id, err)
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "%s denied\n", id)
		return 0
	default:
		if *forDaemon {
			return confirmApproveSigned(ctx, store, id, false, stdout, stderr)
		}
		return confirmApprove(ctx, store, id, allowed, stdout, stderr)
	}
}

func allowedRoots(list string) (map[string]bool, error) {
	out := map[string]bool{}
	if strings.TrimSpace(list) == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		list = wd
	}
	for _, r := range strings.Split(list, ",") {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		abs, err := filepath.Abs(r)
		if err != nil {
			return nil, err
		}
		out[filepath.Clean(abs)] = true
	}
	return out, nil
}

func confirmList(ctx context.Context, store confirmStore, stdout, stderr io.Writer) int {
	rows, err := store.List(ctx, 100)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "zhen-claude confirm: list:", err)
		return 1
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(stdout, "no pending confirmations")
		return 0
	}
	for _, r := range rows {
		_, _ = fmt.Fprintf(stdout, "%s  %s  expires %s  %s  %s\n", r.ID, r.SourceService,
			r.ExpiresAt.Format(time.RFC3339), r.Tool, oneLine(r.Summary))
	}
	return 0
}

// callBlanked reports a decided row whose call text retention emptied
// (migration 057, class zhen-confirmations). The hash stays. No queued call
// is empty: every queueable tool has required arguments.
func callBlanked(r claudebridge.QueuedCall) bool {
	var args map[string]json.RawMessage
	return r.Status != "pending" && json.Unmarshal(r.Call, &args) == nil && args != nil && len(args) == 0
}

// pendingFromRow rebuilds the Champion's view of a queued call.
func pendingFromRow(r claudebridge.QueuedCall) (champion.PendingCall, error) {
	var args map[string]any
	if err := json.Unmarshal(r.Call, &args); err != nil || args == nil {
		return champion.PendingCall{}, errors.New("stored call is not a JSON object")
	}
	return champion.PendingCall{Tool: r.Tool, Args: args, ProjectRoot: r.ProjectRoot, EmittedBy: r.EmittedBy, ExpiresAt: r.ExpiresAt}, nil
}

func confirmShow(ctx context.Context, store confirmStore, id string, stdout, stderr io.Writer) int {
	r, err := store.Get(ctx, id)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "zhen-claude confirm: %s: %v\n", id, err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "id:       %s\nstatus:   %s\nsource:   %s\nasked by: %s\ncreated:  %s\nexpires:  %s\nsummary:  %s\n",
		r.ID, r.Status, r.SourceService, oneLine(r.EmittedBy), r.CreatedAt.Format(time.RFC3339), r.ExpiresAt.Format(time.RFC3339), oneLine(r.Summary))
	if callBlanked(r) {
		_, _ = fmt.Fprintf(stdout, "call:     blanked by retention (sha256 %s)\n", oneLine(r.CallSHA256))
		return 0
	}
	p, err := pendingFromRow(r)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "zhen-claude confirm:", err)
		return 1
	}
	champ, err := champion.New(champion.Config{ProjectRoot: r.ProjectRoot}, nil)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "zhen-claude confirm:", err)
		return 1
	}
	_, _ = io.WriteString(stdout, claudebridge.DescribeCall(champ, p))
	return 0
}

// confirmApprove re-reads the row and checks it end to end before running
// it: still pending, not expired, a project root on the allowlist, and a
// call that still hashes to what was queued. The diff is recomputed here
// (not trusted from an earlier `show`), and the Champion's gate (Rules 3
// and 1, symlinks resolved) runs again at execution.
func confirmApprove(ctx context.Context, store confirmStore, id string, allowed map[string]bool, stdout, stderr io.Writer) int {
	refuse := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "zhen-claude confirm: approve %s refused: %s\n", id, fmt.Sprintf(format, a...))
		return 1
	}
	r, err := store.Get(ctx, id)
	if err != nil {
		return refuse("%v", err)
	}
	if r.Status != "pending" {
		return refuse("it is %s, not pending", r.Status)
	}
	if !time.Now().Before(r.ExpiresAt) {
		_ = store.Decide(ctx, id, "expired", "system")
		return refuse("it expired at %s", r.ExpiresAt.Format(time.RFC3339))
	}
	root := filepath.Clean(r.ProjectRoot)
	if !allowed[root] {
		return refuse("project root %s is not on -allowed-roots", oneLine(root))
	}
	p, err := pendingFromRow(r)
	if err != nil {
		return refuse("%v", err)
	}
	if p.Tool == champion.RevertTool {
		return refuse("a revert is signed and run by zhen-agentd: zhen-claude confirm -for-daemon approve %s", id)
	}
	_, sum, err := champion.CanonicalCall(p.Tool, p.Args, root)
	if err != nil || sum != r.CallSHA256 {
		return refuse("the stored call no longer matches its hash")
	}
	taught := strings.TrimSpace(os.Getenv(envTaughtDir))
	if champion.QueueOnlyTools[p.Tool] && taught == "" {
		return refuse("%s is not set; the row stays pending", envTaughtDir)
	}
	champ, err := approveChampion(root, id, taught)
	if err != nil {
		return refuse("%v", err)
	}
	if champion.QueueOnlyTools[p.Tool] {
		// Stevie reads the whole text and types a code on the terminal
		// before anything is decided. A pipe or an unattended run has no
		// terminal, so the row stays pending.
		tty, err := openTTY()
		if err != nil {
			return refuse("approving %s needs a terminal; the row stays pending: %v", p.Tool, err)
		}
		defer tty.Close()
		_, _ = io.WriteString(tty, claudebridge.DescribeCall(champ, p))
		if err := claudebridge.TypedApproval(ctx, tty, champion.PendingConfirmTTL); err != nil {
			return refuse("not approved, the row stays pending: %v", err)
		}
	} else {
		_, _ = io.WriteString(stdout, claudebridge.DescribeCall(champ, p))
	}
	by := confirmedBy()
	if err := store.Decide(ctx, id, "approved", by); err != nil {
		return refuse("%v", err)
	}
	// The queue confirms as QueuePrincipal (RT-03): this command runs
	// under Stevie's own Well login, the out-of-band channel that may
	// confirm any requester's call. by (the human) is what the row records.
	out, err := champ.ConfirmCall(ctx, p, r.CallSHA256, champion.QueuePrincipal)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "zhen-claude confirm: %s approved by %s but failed: %v\n", id, by, err)
		if ferr := finishCall(ctx, store, id, "failed"); ferr != nil {
			_, _ = fmt.Fprintf(stderr, "zhen-claude confirm: %s: recording the failure failed too, the row says approved: %v\n", id, ferr)
		}
		return 1
	}
	if ferr := finishCall(ctx, store, id, "executed"); ferr != nil {
		_, _ = fmt.Fprintf(stderr, "zhen-claude confirm: %s ran, but recording it failed: %v\n", id, ferr)
		return 1
	}
	msg := fmt.Sprintf("%s approved by %s and executed", id, by)
	if s, ok := out.(string); ok && s != "" {
		msg += ": " + oneLine(s)
	}
	_, _ = fmt.Fprintln(stdout, msg)
	return 0
}

// approveChampion is the Champion an approval runs in: the row's root
// alone. This runs as Stevie, so the default /var/zhen/ would let a row do
// what the daemon's own unit forbids.
func approveChampion(root, id, taught string) (*champion.Champion, error) {
	champ, err := champion.New(champion.Config{ProjectRoot: root, AllowedPaths: []string{root}, SessionID: "confirm-" + id}, nil)
	if err != nil {
		return nil, err
	}
	return champ.WithTaughtDir(taught), nil
}

// envApproverKey names the approver's private key: the
// ML-DSA key file unheaded-keygen writes, 0400. It is the person's: no service of Zhen's
// may be able to read it.
const envApproverKey = "ZHEN_APPROVER_KEY"

// signedStore is a queue that keeps an approval's signature (migration 062).
type signedStore interface {
	ApproveSigned(ctx context.Context, id, by string, sig, deviceSig []byte, signedAt time.Time) error
}

// confirmApproveSigned approves a write zhen-agentd queued in its own root
// and signs the approval; the daemon runs it (M-218.5). The person sees the
// whole call and types a code on the terminal first. Nothing runs here, so
// no project root is opened and -allowed-roots does not apply.
//
// fromRevert says the row was built just now by `confirm revert`: a
// revert_action row is signed only then, never one found in the queue,
// which any app_zhen login could have written (third review of the
// executor, F2).
func confirmApproveSigned(ctx context.Context, store confirmStore, id string, fromRevert bool, stdout, stderr io.Writer) int {
	refuse := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "zhen-claude confirm: approve %s refused: %s\n", id, fmt.Sprintf(format, a...))
		return 1
	}
	ss, ok := store.(signedStore)
	if !ok {
		return refuse("this queue keeps no signatures")
	}
	r, err := store.Get(ctx, id)
	if err != nil {
		return refuse("%v", err)
	}
	if r.Status != "pending" {
		return refuse("it is %s, not pending", r.Status)
	}
	if !time.Now().Before(r.ExpiresAt) {
		_ = store.Decide(ctx, id, "expired", "system")
		return refuse("it expired at %s", r.ExpiresAt.Format(time.RFC3339))
	}
	if r.SourceService != "zhen-agentd" {
		return refuse("%s queued it, and only zhen-agentd runs signed approvals", r.SourceService)
	}
	if !zhenapproval.Tools[r.Tool] {
		return refuse("zhen-agentd does not run %s from an approval; approve it without -for-daemon", r.Tool)
	}
	if r.Tool == champion.RevertTool && !fromRevert {
		return refuse("a revert is signed only as `zhen-claude confirm revert <action-id>` builds it")
	}
	p, err := pendingFromRow(r)
	if err != nil {
		return refuse("%v", err)
	}
	if _, sum, err := champion.CanonicalCall(p.Tool, p.Args, r.ProjectRoot); err != nil || sum != r.CallSHA256 {
		return refuse("the stored call no longer matches its hash")
	}
	path := strings.TrimSpace(os.Getenv(envApproverKey))
	if path == "" {
		return refuse("%s is not set; the row stays pending", envApproverKey)
	}
	priv, err := gungnir.LoadSeedFile(path)
	if err != nil {
		return refuse("%s: %v", envApproverKey, err)
	}
	signer, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		return refuse("%v", err)
	}
	// ADR-156 S1: the security key signs each approval unless the
	// root-owned settings turn it off; anything unreadable means it signs.
	needDevice, err := deviceRequired()
	if err != nil {
		return refuse("the start settings: %v; the row stays pending", err)
	}
	var dpath string
	var device zhenapproval.DeviceKeys
	if needDevice {
		dpath = strings.TrimSpace(os.Getenv(envDeviceKey))
		if dpath == "" {
			return refuse("%s is not set; the row stays pending", envDeviceKey)
		}
		if device, err = loadDevice(dpath); err != nil {
			return refuse("%s: %v", envDeviceKey, err)
		}
		if err := atConsole(ctx); err != nil {
			return refuse("the security key is used at the console only; the row stays pending: %v", err)
		}
	}
	// A call nobody can read whole at a terminal is not offered for
	// signing (review 2026-12-02, L6).
	if len(r.Call) > maxSignedCall {
		return refuse("the call is %d bytes, too long to read at a terminal (%d at most); the row stays pending", len(r.Call), maxSignedCall)
	}
	deployment, err := loadDeployment()
	if err != nil {
		return refuse("this Kingdom's name: %v; the row stays pending", err)
	}
	by := confirmedBy()
	tty, err := openTTY()
	if err != nil {
		return refuse("signing needs a terminal; the row stays pending: %v", err)
	}
	defer func() { _ = tty.Close() }()
	// The root is the daemon's, so there is no diff to show: the call whole,
	// after who signs and for which Kingdom.
	_, _ = fmt.Fprintf(tty, "you sign as: %s\nkingdom:     %s\n", strconv.QuoteToASCII(by), deployment)
	if r.Tool == champion.RevertTool {
		_, _ = io.WriteString(tty, describeRevert(p.Args))
	}
	_, _ = io.WriteString(tty, describeSigned(r, p))
	if err := claudebridge.TypedApproval(ctx, tty, champion.PendingConfirmTTL); err != nil {
		return refuse("not approved, the row stays pending: %v", err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	a := zhenapproval.Approval{ID: r.ID, SourceService: r.SourceService, EmittedBy: r.EmittedBy,
		ProjectRoot: r.ProjectRoot, Tool: r.Tool, CallSHA256: r.CallSHA256, ApprovedBy: by, SignedAt: at, Deployment: deployment}
	var dsig []byte
	if needDevice {
		_, _ = io.WriteString(tty, "now the security key: its PIN, then a touch\n")
		if dsig, err = signWithDevice(ctx, dpath, device, a, stderr); err != nil {
			return refuse("the security key did not sign, the row stays pending: %v", err)
		}
	}
	sig, err := zhenapproval.Sign(signer, a)
	if err != nil {
		return refuse("%v", err)
	}
	if err := ss.ApproveSigned(ctx, id, by, sig, dsig, at); err != nil {
		return refuse("%v", err)
	}
	_, _ = fmt.Fprintf(stdout, "%s approved and signed by %s; zhen-agentd runs it within minutes or not at all (zhen-claude confirm show %s)\n", id, by, id)
	return 0
}

// deviceRequired reads per_action_device_signature (ADR-156 S1); a test
// sets it.
var loadDeployment = func() (string, error) { return zhenapproval.LoadDeployment(zhenapproval.DefaultDeployment) }

var deviceRequired = func() (bool, error) { return zhenapproval.LoadDeviceRequired(zhenapproval.DefaultStartConfig) }

// maxSignedCall bounds a call offered for signing at a terminal: what is
// signed must be read, and 64 KiB is about 1,500 lines.
const maxSignedCall = 64 << 10

// describeSigned shows everything the signature covers. Every byte that is
// not printable is escaped, so nothing in the call can redraw the terminal.
func describeSigned(r claudebridge.QueuedCall, p champion.PendingCall) string {
	var b strings.Builder
	fmt.Fprintf(&b, "id:       %s\ntool:     %s\nroot:     %s\nasked by: %s\nexpires:  %s\nsha256:   %s\n",
		r.ID, r.Tool, strconv.QuoteToASCII(r.ProjectRoot), strconv.QuoteToASCII(r.EmittedBy), r.ExpiresAt.Format(time.RFC3339), r.CallSHA256)
	keys := make([]string, 0, len(p.Args))
	for k := range p.Args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v, ok := p.Args[k].(string)
		if !ok {
			raw, _ := json.Marshal(p.Args[k])
			v = string(raw)
		}
		// Its size, lines and hash first: what is signed, even if the text
		// is long (review 2026-12-02, L6).
		sum := sha256.Sum256([]byte(v))
		fmt.Fprintf(&b, "%s: %d bytes, %d lines, sha256 %s\n", strconv.QuoteToASCII(k), len(v), strings.Count(v, "\n")+1, hex.EncodeToString(sum[:]))
		for _, line := range strings.Split(v, "\n") {
			q := strconv.QuoteToASCII(line)
			fmt.Fprintf(&b, "  | %s\n", q[1:len(q)-1])
		}
	}
	return b.String()
}

// oneLine is text from the Well as part of one line of a terminal: each
// control character (the 8-bit ones too), invisible or direction-changing
// character and line separator is a space, at most 200 bytes.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.C, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
	if len(s) > 200 {
		n := 200
		for !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n] + "..."
	}
	return s
}

// finishCall records how an approved call ended, although the command's own
// time may have run out on it.
func finishCall(ctx context.Context, store confirmStore, id, status string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return store.Finish(ctx, id, status)
}

// openTTY opens the controlling terminal for -confirm tty. Never stdin:
// a piped prompt (or a model's text) must not be able to answer.
var openTTY = func() (io.ReadWriteCloser, error) {
	return os.OpenFile("/dev/tty", os.O_RDWR, 0)
}

// buildConfirmer returns the Confirmer for -confirm, plus a closer.
func buildConfirmer(ctx context.Context, o *options, champ *champion.Champion, aud *auditSetup) (claudebridge.Confirmer, func(), error) {
	switch o.confirm {
	case "", "deny":
		return claudebridge.DenyConfirmer{}, func() {}, nil
	case "tty":
		if o.tty == nil {
			return nil, func() {}, errors.New("-confirm tty needs a controlling terminal")
		}
		return &claudebridge.TTYConfirmer{Champion: champ, TTY: o.tty}, func() {}, nil
	case "queue":
		dsn := strings.TrimSpace(os.Getenv(envZhenDSN))
		db, err := openWellDB(ctx, dsn)
		if err != nil {
			return nil, func() {}, fmt.Errorf("-confirm queue: connect to the Well: %s", redactDSN(err.Error()))
		}
		qc := &claudebridge.QueueConfirmer{Champion: champ, Queue: claudebridge.SQLConfirmQueue{DB: db}, Source: "zhen-claude"}
		if aud != nil && aud.wotan != nil {
			qc.Pub = aud.wotan
		}
		return qc, func() { _ = db.Close() }, nil
	}
	return nil, func() {}, fmt.Errorf("-confirm %q: want deny, tty or queue", o.confirm)
}

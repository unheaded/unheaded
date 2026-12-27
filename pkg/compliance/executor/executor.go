// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package executor applies fixes from the remediation model (ADR-099
// phase 2) as scripts/host/remediate.sh did before it was retired on parity: plan by default and
// writing nothing; apply as root, backing up everything it touches and
// recording an undo record that replays newest-first, reloads last; any failed
// validation undoes the whole fix. It runs only the closed action set and
// only allowlisted commands, as argv, never through a shell.
//
// Stricter than the script in two ways: it refuses to write or chmod
// through a symlink, and every failed validation restores the fix (the
// script left a halting auditd.conf installed and only told you how to
// undo it).
package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"unheaded/pkg/compliance/remediation"
)

// ErrRefused is a fix refused before or during apply; anything it had
// changed has been restored.
var ErrRefused = errors.New("fix refused")

// errRestoreFailed marks an apply whose own restore failed: the host is in
// a state nobody chose, and the journal says so.
var errRestoreFailed = errors.New("restore failed")

// Commands are the executables actions may run, by role. They default to
// the names on PATH and take the same environment overrides as
// remediate.sh, so the test harness can substitute fakes.
type Commands struct {
	Sysctl, Systemctl, SSHD, Visudo, Apt, Sudo, Augenrules string
	AAEnforce, AppArmorParser, DpkgQuery, DpkgDivert, Aide string
}

// CommandsFromEnv reads SYSCTL, SYSTEMCTL, SSHD, VISUDO, APT, SUDO_BIN,
// AUGENRULES, AA_ENFORCE, APPARMOR_PARSER, DPKG_QUERY, DPKG_DIVERT and AIDE.
func CommandsFromEnv() Commands {
	get := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	return Commands{
		Sysctl: get("SYSCTL", "sysctl"), Systemctl: get("SYSTEMCTL", "systemctl"), SSHD: get("SSHD", "sshd"),
		Visudo: get("VISUDO", "visudo"), Apt: get("APT", "apt-get"), Sudo: get("SUDO_BIN", "sudo"),
		Augenrules: get("AUGENRULES", "augenrules"), AAEnforce: get("AA_ENFORCE", "aa-enforce"),
		AppArmorParser: get("APPARMOR_PARSER", "apparmor_parser"), DpkgQuery: get("DPKG_QUERY", "dpkg-query"),
		DpkgDivert: get("DPKG_DIVERT", "dpkg-divert"), Aide: get("AIDE", "aide"),
	}
}

// aideConfig is the config remediation.ValidateAideConfig checks.
const aideConfig = "/etc/aide/aide-unheaded.conf"

// argv maps an allowlisted run or validate string to its argv.
func (c Commands) argv(s string) ([]string, error) {
	switch s {
	case "sysctl --system":
		return []string{c.Sysctl, "--system"}, nil
	case "systemctl reload ssh.service":
		return []string{c.Systemctl, "reload", "ssh.service"}, nil
	case "sshd -t":
		return []string{c.SSHD, "-t"}, nil
	case "visudo -c":
		return []string{c.Visudo, "-c"}, nil
	case "augenrules --load":
		return []string{c.Augenrules, "--load"}, nil
	case "systemctl restart systemd-journald.service":
		return []string{c.Systemctl, "restart", "systemd-journald.service"}, nil
	case "systemctl restart chrony.service":
		return []string{c.Systemctl, "restart", "chrony.service"}, nil
	case "systemctl daemon-reload":
		return []string{c.Systemctl, "daemon-reload"}, nil
	}
	return nil, fmt.Errorf("%w: %q is not an allowlisted command", ErrRefused, s)
}

// Options configure an Executor.
type Options struct {
	Root         string // filesystem root; "" is /
	State        string // backups and journal; default /var/lib/unheaded/remediate
	Host         string // west or east
	Operator     string
	ModelCommit  string
	AllowNonRoot bool // tests only: apply without root, ownership changes best-effort
	Cmd          Commands
	Out          io.Writer
	Now          func() time.Time
}

// Executor plans and applies fixes on one host.
type Executor struct {
	o     Options
	facts remediation.Facts
}

var sudoRSRe = regexp.MustCompile(`(?m)^sudo-rs`)

// New checks the options and learns the host's facts (sudo-rs or not:
// sudo-rs prints its version on stderr).
func New(ctx context.Context, o Options) (*Executor, error) {
	known := false
	for _, h := range remediation.KnownHosts {
		known = known || h == o.Host
	}
	if !known {
		return nil, fmt.Errorf("%w: host %q is not west or east; host-specific content is not defined for it", ErrRefused, o.Host)
	}
	if o.State == "" {
		o.State = "/var/lib/unheaded/remediate"
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if strings.TrimSpace(o.Operator) == "" {
		o.Operator = "unknown"
	}
	e := &Executor{o: o}
	out, _ := exec.CommandContext(ctx, o.Cmd.Sudo, "--version").CombinedOutput() // #nosec G204 -- the operator-configured sudo binary, fixed argument
	e.facts.SudoRS = sudoRSRe.Match(out)
	return e, nil
}

// Facts reports what New learned about the host.
func (e *Executor) Facts() remediation.Facts { return e.facts }

func (e *Executor) path(p string) string { return filepath.Join(e.o.Root, p) }

func (e *Executor) printf(format string, a ...any) { fmt.Fprintf(e.o.Out, format, a...) }

// --- undo record --------------------------------------------------------------

type undoStep struct {
	// restore, remove, rmdir, chmod, run, and reload: a fix's reload or
	// restart, replayed after every other step so the restored files are
	// what gets reloaded (records written before reload existed say run).
	Op   string `json:"op"`
	Path string `json:"path,omitempty"`
	// Tree is the directory a chmod must not leave (chmodUnder); without it,
	// the path's own directory.
	Tree   string   `json:"tree,omitempty"`
	Backup string   `json:"backup,omitempty"`
	Mode   uint32   `json:"mode,omitempty"`
	UID    int      `json:"uid"`
	GID    int      `json:"gid"`
	Argv   []string `json:"argv,omitempty"`
}

type applyRun struct {
	e     *Executor
	dir   string
	steps []undoStep
	n     int
}

// record appends an undo step and rewrites undo.json at once, so a crash
// mid-apply still leaves a record that undoes what was done.
func (r *applyRun) record(s undoStep) error {
	r.steps = append(r.steps, s)
	b, err := json.MarshalIndent(r.steps, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(r.dir, "undo.json"), b, 0o600, -1, -1, false)
}

// --- filesystem helpers -------------------------------------------------------

func ownerOf(fi fs.FileInfo) (int, int) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), int(st.Gid)
	}
	return -1, -1
}

// writeAtomic writes via a temp file in the same directory and a rename,
// so a reader never sees half a file and a symlink at path is replaced,
// not followed.
func writeAtomic(path string, data []byte, mode os.FileMode, uid, gid int, allowNonRoot bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".remediate-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }() // best-effort cleanup; gone after a successful rename
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		return err
	}
	if uid >= 0 {
		if err := os.Lchown(name, uid, gid); err != nil && (!allowNonRoot || !errors.Is(err, fs.ErrPermission)) {
			return err
		}
	}
	return os.Rename(name, path)
}

// lookupID resolves a user or group name from the host's own passwd or
// group file under root, so a fake root resolves its own names.
func (e *Executor) lookupID(file, name string) (int, error) {
	if name == "" || name == "root" {
		return 0, nil
	}
	f, err := os.Open(e.path(file)) // #nosec G304 -- /etc/passwd or /etc/group under the configured root
	if err != nil {
		return -1, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(io.LimitReader(f, 1<<20))
	for sc.Scan() {
		fields := strings.Split(sc.Text(), ":")
		if len(fields) >= 3 && fields[0] == name {
			return strconv.Atoi(fields[2])
		}
	}
	return -1, fmt.Errorf("%w: %s has no %q", ErrRefused, file, name)
}

func (e *Executor) owner(user, group string) (int, int, error) {
	uid, err := e.lookupID("/etc/passwd", user)
	if err != nil {
		return -1, -1, err
	}
	gid, err := e.lookupID("/etc/group", group)
	return uid, gid, err
}

// noSymlink refuses a path that is a symlink: writing or chmod-ing through
// one would change whatever it points at.
func noSymlink(path string, fi fs.FileInfo) error {
	if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symlink; not following it", ErrRefused, path)
	}
	return nil
}

// chmodUnder sets path's mode without following a link out of tree (path's
// own directory when tree is empty). Services write in directories of their
// own under /var/log, and could put a link to a file of root's where a log
// was between the look and the chmod, or between apply and undo.
func chmodUnder(tree, path string, mode os.FileMode) error {
	if tree == "" {
		tree = filepath.Dir(path)
	}
	rel, err := filepath.Rel(tree, path)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	return errors.Join(root.Chmod(rel, mode), root.Close())
}

// backup records p's current state (content, mode, owner, or absence).
func (r *applyRun) backup(p string) error {
	full := r.e.path(p)
	fi, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return r.record(undoStep{Op: "remove", Path: full})
	}
	if err != nil {
		return err
	}
	if err := noSymlink(p, fi); err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrRefused, p)
	}
	data, err := os.ReadFile(full) // #nosec G304 -- a model path (clean, under /etc) under the configured root
	if err != nil {
		return err
	}
	r.n++
	saved := filepath.Join(r.dir, "files", strconv.Itoa(r.n))
	if err := os.MkdirAll(filepath.Dir(saved), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(saved, data, 0o600); err != nil { // #nosec G703 -- saved is <state>/<backup dir>/files/<counter>, built here, not from input
		return err
	}
	uid, gid := ownerOf(fi)
	return r.record(undoStep{Op: "restore", Path: full, Backup: saved, Mode: uint32(fi.Mode().Perm()), UID: uid, GID: gid})
}

// --- plan and apply ------------------------------------------------------------

func (e *Executor) groupFile() (io.Reader, error) {
	b, err := os.ReadFile(e.path("/etc/group"))
	if errors.Is(err, fs.ErrNotExist) {
		return strings.NewReader(""), nil
	}
	return bytes.NewReader(b), err
}

func (e *Executor) render(fa *remediation.FileAction) ([]byte, os.FileMode, error) {
	g, err := e.groupFile()
	if err != nil {
		return nil, 0, err
	}
	content, err := fa.Render(e.o.Host, e.facts, g)
	if err != nil {
		return nil, 0, err
	}
	perm, err := fa.Perm()
	if err != nil {
		return nil, 0, err
	}
	return []byte(content), os.FileMode(perm), nil
}

// Plan prints what applying fix would change, and changes nothing.
func (e *Executor) Plan(ctx context.Context, fix remediation.Fix) error {
	e.printf("plan %s on %s:\n", fix.ID, e.o.Host)
	for _, a := range fix.Actions {
		switch {
		case a.File != nil:
			want, mode, err := e.render(a.File)
			if err != nil {
				return err
			}
			have, err := os.ReadFile(e.path(a.File.Path))
			fi, serr := os.Lstat(e.path(a.File.Path))
			if err == nil && serr == nil && bytes.Equal(have, want) && fi.Mode().Perm() == mode {
				e.printf("  %s: already as wanted\n", a.File.Path)
			} else {
				e.printf("  %s: would write (mode %04o):\n", a.File.Path, mode)
				for _, l := range strings.Split(strings.TrimRight(string(want), "\n"), "\n") {
					e.printf("    + %s\n", l)
				}
			}
		case a.Setting != nil:
			e.printf("  %s: would set %s=%s (if the file exists)\n", a.Setting.Path, a.Setting.Key, a.Setting.Value)
		case a.Mode != nil && a.Mode.Ceiling != "":
			over, err := e.overCeiling(a.Mode.Ceiling)
			if err != nil {
				return err
			}
			for _, o := range over {
				e.printf("  %s: would go from %04o to %04o\n", o.path, o.mode, o.mode&o.max)
			}
			if len(over) == 0 {
				e.printf("  %s: every file is within its ceiling\n", remediation.Ceilings[a.Mode.Ceiling].Root)
			}
		case a.Mode != nil:
			for _, p := range e.modePaths(a.Mode) {
				e.printf("  %s: would set %s %s:%s\n", p, a.Mode.Mode, a.Mode.Owner, a.Mode.Group)
			}
		case a.Absent != "":
			if _, err := os.Lstat(e.path(a.Absent)); err == nil {
				e.printf("  %s: would be removed\n", a.Absent)
			}
		case a.Divert != "":
			e.printf("  would run: %s --local --rename --add %s (unless it is diverted already; dpkg then installs it as %s.distrib)\n",
				e.o.Cmd.DpkgDivert, a.Divert, a.Divert)
		case a.Service != nil:
			e.printf("  would run: %s\n", strings.Join(e.serviceArgv(a.Service), "; "))
		case a.Package != nil:
			e.printf("  would run: %s\n", strings.Join(e.aptInstall(a.Package), " "))
		case a.AppArmor != nil:
			for _, p := range a.AppArmor.ProfilesFor(e.o.Host) {
				e.printf("  would run: %s /etc/apparmor.d/%s (if installed)\n", e.o.Cmd.AAEnforce, p)
			}
		case a.Run != "":
			e.printf("  then: %s\n", a.Run)
		case a.Validate != "":
			e.printf("  then check: %s (restored at once if it fails)\n", a.Validate)
		}
	}
	return ctx.Err()
}

// overMode is a regular file whose mode has bits above its ceiling.
type overMode struct {
	path      string // as the host names it, without the executor's root
	mode, max uint32 // all twelve mode bits, and the ceiling
}

// overCeiling walks a ceiling's tree and returns the regular files over
// their ceiling, in path order. Symlinks are not followed and not judged;
// a tree that is not there has none.
func (e *Executor) overCeiling(name string) ([]overMode, error) {
	c, ok := remediation.Ceilings[name]
	if !ok {
		return nil, fmt.Errorf("%w: mode ceiling %q is unknown", ErrRefused, name)
	}
	root := e.path(c.Root)
	var out []overMode
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // gone since the directory was read: logs rotate
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		host := c.Root + strings.TrimPrefix(p, root)
		mode, limit := unixMode(fi), c.Max(host)
		if mode&^limit != 0 {
			out = append(out, overMode{path: host, mode: mode, max: limit})
		}
		return nil
	})
	return out, err
}

// unixMode is a file's twelve mode bits as find's %m prints them: the
// permissions and setuid, setgid and sticky.
func unixMode(fi fs.FileInfo) uint32 {
	m := uint32(fi.Mode().Perm())
	if fi.Mode()&fs.ModeSetuid != 0 {
		m |= 0o4000
	}
	if fi.Mode()&fs.ModeSetgid != 0 {
		m |= 0o2000
	}
	if fi.Mode()&fs.ModeSticky != 0 {
		m |= 0o1000
	}
	return m
}

func (e *Executor) modePaths(ma *remediation.ModeAction) []string {
	if ma.Glob == "" {
		return ma.Paths
	}
	matches, _ := filepath.Glob(e.path(ma.Glob))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, "/"+strings.TrimPrefix(strings.TrimPrefix(m, filepath.Clean(e.o.Root)), "/"))
	}
	return out
}

func (e *Executor) aptInstall(p *remediation.PackageAction) []string {
	argv := []string{e.o.Cmd.Apt, "install", "-y", "-q"}
	if p.NoRecommends {
		argv = append(argv, "--no-install-recommends")
	}
	return append(argv, p.Name)
}

// enables reports a service action that turns a unit on (enable --now).
func enables(s *remediation.ServiceAction) bool {
	return s.Enabled != nil && *s.Enabled && s.Active != nil && *s.Active && s.Masked == nil
}

func (e *Executor) serviceArgv(s *remediation.ServiceAction) []string {
	if enables(s) {
		return []string{e.o.Cmd.Systemctl + " enable --now " + s.Name}
	}
	var out []string
	if s.Enabled != nil && !*s.Enabled {
		out = append(out, e.o.Cmd.Systemctl+" disable --now "+s.Name)
	}
	if s.Masked != nil && *s.Masked {
		out = append(out, e.o.Cmd.Systemctl+" mask "+s.Name)
	}
	return out
}

// Apply applies fix and returns its backup directory. On any failure after
// the first change it undoes everything this apply did, then returns the
// error.
func (e *Executor) Apply(ctx context.Context, fix remediation.Fix) (dir string, err error) {
	if os.Geteuid() != 0 && !e.o.AllowNonRoot {
		return "", fmt.Errorf("%w: apply needs root", ErrRefused)
	}
	if err := os.MkdirAll(e.o.State, 0o700); err != nil {
		return "", err
	}
	if err := e.checkJournal(); err != nil {
		return "", err
	}
	sum, err := fix.SHA256()
	if err != nil {
		return "", err
	}
	// Every apply that got as far as a backup directory is journaled,
	// whatever its outcome.
	defer func() {
		if dir == "" {
			return
		}
		if jerr := e.appendJournal(fix.ID, sum, "apply", outcomeOf(err), dir); jerr != nil {
			err = errors.Join(err, fmt.Errorf("journal: %w", jerr))
		}
	}()
	if err := os.Chmod(e.o.State, 0o700); err != nil { // #nosec G302 -- a directory: 0700 is owner-only, and it needs the x bit
		return "", err
	}
	dir = filepath.Join(e.o.State, e.o.Now().UTC().Format("20060102T150405.000000000Z")+"-"+fix.ID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	if err := writeMeta(dir, undoMeta{Fix: fix.ID, FixSHA256: sum, Host: e.o.Host}); err != nil {
		return dir, err
	}
	r := &applyRun{e: e, dir: dir}
	// An empty record from the start: undo of an apply that changed nothing
	// yet is a no-op, not a missing file.
	if err := writeAtomic(filepath.Join(dir, "undo.json"), []byte("[]\n"), 0o600, -1, -1, false); err != nil {
		return dir, err
	}
	e.printf("apply %s on %s:\n", fix.ID, e.o.Host)
	for i, a := range fix.Actions {
		if err := r.apply(ctx, a); err != nil {
			e.printf("  action %d failed: %v\n  restoring\n", i+1, err)
			uctx, cancel := undoContext(ctx)
			uerr := runUndo(uctx, r.steps, e.o.Out, e.o.AllowNonRoot)
			cancel()
			if uerr != nil {
				return dir, fmt.Errorf("%w: %w; AND the restore failed: %v (by hand: unheaded-remediate undo %s)", errRestoreFailed, err, uerr, dir)
			}
			return dir, fmt.Errorf("%w (everything this apply changed was restored)", err)
		}
	}
	e.printf("  undo: unheaded-remediate undo %s\n", dir)
	return dir, nil
}

// undoGrace is how long past the caller's deadline a failed apply may take
// to restore: less than what unheaded-baseline.service has left of its
// TimeoutStartSec=3min after -timeout, 2 minutes.
const undoGrace = 50 * time.Second

// undoContext outlives ctx: an apply cut off by its time limit is undone all
// the same, and its undo commands need a context that is not over yet.
func undoContext(ctx context.Context) (context.Context, context.CancelFunc) {
	free := context.WithoutCancel(ctx)
	if d, ok := ctx.Deadline(); ok {
		return context.WithDeadline(free, d.Add(undoGrace))
	}
	return free, func() {}
}

func (r *applyRun) apply(ctx context.Context, a remediation.Action) error {
	e := r.e
	switch {
	case a.File != nil:
		return r.applyFile(ctx, a.File)
	case a.Setting != nil:
		return r.applySetting(a.Setting)
	case a.Mode != nil:
		return r.applyMode(a.Mode)
	case a.Absent != "":
		full := e.path(a.Absent)
		fi, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := noSymlink(a.Absent, fi); err != nil {
			return err
		}
		if err := r.backup(a.Absent); err != nil {
			return err
		}
		e.printf("  removed %s\n", a.Absent)
		return os.Remove(full)
	case a.Service != nil:
		return r.applyService(ctx, a.Service)
	case a.Divert != "":
		return r.applyDivert(ctx, a.Divert)
	case a.Package != nil:
		// Undo takes away only what this apply brought: a host that had
		// auditd before must have it after a refused fix.
		if query(ctx, e.o.Cmd.DpkgQuery, "-W", "-f=${db:Status-Status}", a.Package.Name) != "installed" {
			if err := r.record(undoStep{Op: "run", Argv: []string{e.o.Cmd.Apt, "remove", "-y", a.Package.Name}}); err != nil {
				return err
			}
		}
		e.printf("  installing %s\n", a.Package.Name)
		return runCmd(ctx, e.aptInstall(a.Package), "DEBIAN_FRONTEND=noninteractive")
	case a.AppArmor != nil:
		return r.applyAppArmor(ctx, a.AppArmor)
	case a.Run != "":
		argv, err := e.o.Cmd.argv(a.Run)
		if err != nil {
			return err
		}
		// Undo replays it after every file is restored (sysctl --system
		// reloads the restored values; a reload picks up restored config).
		// Recorded before it runs, so a run that fails is replayed too.
		if err := r.record(undoStep{Op: "reload", Argv: argv}); err != nil {
			return err
		}
		return runCmd(ctx, argv)
	case a.Validate != "":
		return r.validate(ctx, a.Validate)
	}
	return fmt.Errorf("%w: empty action", ErrRefused)
}

func (r *applyRun) applyFile(ctx context.Context, fa *remediation.FileAction) error {
	e := r.e
	want, mode, err := e.render(fa)
	if err != nil {
		return err
	}
	uid, gid, err := e.owner(fa.Owner, fa.Group)
	if err != nil {
		return err
	}
	if fa.Precheck != "" {
		if err := e.precheck(ctx, fa.Precheck, want); err != nil {
			return err
		}
	}
	if err := r.ensureDir(filepath.Dir(fa.Path)); err != nil {
		return err
	}
	if err := r.backup(fa.Path); err != nil {
		return err
	}
	full := e.path(fa.Path)
	if err := writeAtomic(full, want, mode, uid, gid, e.o.AllowNonRoot); err != nil {
		return err
	}
	e.printf("  wrote %s\n", fa.Path)
	return nil
}

// ensureDir creates p and any missing parents 0755, recording each for
// undo. It runs before the file's own backup, so undo (newest first)
// removes the file, then the directories, deepest first.
func (r *applyRun) ensureDir(p string) error {
	var missing []string
	for q := p; ; q = filepath.Dir(q) {
		fi, err := os.Lstat(r.e.path(q))
		if err == nil {
			if !fi.IsDir() {
				return fmt.Errorf("%w: %s is not a directory", ErrRefused, q)
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || q == "/" {
			return err
		}
		missing = append(missing, q)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		full := r.e.path(missing[i])
		if err := os.Mkdir(full, 0o755); err != nil { // #nosec G301 -- /etc subdirectories are world-readable by convention
			return err
		}
		if err := os.Chmod(full, 0o755); err != nil { // #nosec G302 -- an /etc directory, world-readable by convention; set explicitly so the umask does not decide
			return err
		}
		if err := r.record(undoStep{Op: "rmdir", Path: full}); err != nil {
			return err
		}
	}
	return nil
}

// precheck validates content before it is installed, so a file that does
// not parse is never put in place (visudo -cf on a temp copy).
func (e *Executor) precheck(ctx context.Context, check string, content []byte) error {
	if check != "visudo -cf" {
		return fmt.Errorf("%w: precheck %q is not allowlisted", ErrRefused, check)
	}
	tmp, err := os.CreateTemp(e.o.State, ".precheck-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // best-effort cleanup of a private temp file
	if _, err := tmp.Write(content); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := runCmd(ctx, []string{e.o.Cmd.Visudo, "-cf", tmp.Name()}); err != nil {
		return fmt.Errorf("%w: the sudoers content does not parse; nothing installed: %v", ErrRefused, err)
	}
	return nil
}

func (r *applyRun) applySetting(s *remediation.SettingAction) error {
	e := r.e
	full := e.path(s.Path)
	fi, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // as remediate.sh: a setting in a file the package did not install is left alone
	}
	if err != nil {
		return err
	}
	if err := noSymlink(s.Path, fi); err != nil {
		return err
	}
	data, err := os.ReadFile(full) // #nosec G304 -- a model path under the configured root
	if err != nil {
		return err
	}
	lines := strings.SplitAfter(string(data), "\n")
	prefix := s.Key + "="
	for i, l := range lines {
		if strings.HasPrefix(l, prefix) {
			nl := ""
			if strings.HasSuffix(l, "\n") {
				nl = "\n"
			}
			lines[i] = prefix + s.Value + nl
		}
	}
	if err := r.backup(s.Path); err != nil {
		return err
	}
	uid, gid := ownerOf(fi)
	if err := writeAtomic(full, []byte(strings.Join(lines, "")), fi.Mode().Perm(), uid, gid, e.o.AllowNonRoot); err != nil {
		return err
	}
	e.printf("  %s: %s=%s\n", s.Path, s.Key, s.Value)
	return nil
}

// applyCeiling clears the bits above each file's ceiling. Owners stay as
// they are; undo puts every mode back.
func (r *applyRun) applyCeiling(name string) error {
	e := r.e
	over, err := e.overCeiling(name)
	if err != nil {
		return err
	}
	tree := e.path(remediation.Ceilings[name].Root)
	for _, o := range over {
		full := e.path(o.path)
		fi, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			continue // rotated away since the walk
		}
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			continue // replaced by something else since the walk: not ours to touch
		}
		// The special bits are restored too: os.Chmod takes them as flags.
		if err := r.record(undoStep{Op: "chmod", Path: full, Tree: tree, Mode: uint32(fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)), UID: -1, GID: -1}); err != nil {
			return err
		}
		// 0777 of the ceiling at most, so setuid, setgid and sticky go too.
		if err := chmodUnder(tree, full, os.FileMode(unixMode(fi)&o.max&0o777)); err != nil {
			return err
		}
		e.printf("  %s: %04o to %04o\n", o.path, o.mode, o.mode&o.max)
	}
	if len(over) == 0 {
		e.printf("  %s: every file is within its ceiling\n", remediation.Ceilings[name].Root)
	}
	return nil
}

func (r *applyRun) applyMode(ma *remediation.ModeAction) error {
	if ma.Ceiling != "" {
		return r.applyCeiling(ma.Ceiling)
	}
	e := r.e
	perm, err := strconv.ParseUint(ma.Mode, 8, 32)
	if err != nil {
		return err
	}
	uid, gid, err := e.owner(ma.Owner, ma.Group)
	if err != nil {
		return err
	}
	for _, p := range e.modePaths(ma) {
		full := e.path(p)
		fi, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			continue // as remediate.sh: nothing to set on a path that is not there
		}
		if err != nil {
			return err
		}
		if err := noSymlink(p, fi); err != nil {
			return err
		}
		ou, og := ownerOf(fi)
		if err := r.record(undoStep{Op: "chmod", Path: full, Mode: uint32(fi.Mode().Perm()), UID: ou, GID: og}); err != nil {
			return err
		}
		if err := chmodUnder("", full, os.FileMode(perm)); err != nil {
			return err
		}
		if err := os.Lchown(full, uid, gid); err != nil && (!e.o.AllowNonRoot || !errors.Is(err, fs.ErrPermission)) {
			return err
		}
		e.printf("  set %s to %s %s:%s\n", p, ma.Mode, ma.Owner, ma.Group)
	}
	return nil
}

// applyService supports what the model uses (disable --now, mask; enable
// --now, undone by disable --now) and refuses anything else rather than
// guess at its undo.
func (r *applyRun) applyService(ctx context.Context, s *remediation.ServiceAction) error {
	e := r.e
	// Undo puts back the state the unit had, not the opposite of the action:
	// a unit that ran before must run after a refused fix. A state systemctl
	// does not name counts as changed by the action.
	enabled := query(ctx, e.o.Cmd.Systemctl, "is-enabled", s.Name)
	active := query(ctx, e.o.Cmd.Systemctl, "is-active", s.Name)
	undo := func(argv ...string) error {
		return r.record(undoStep{Op: "run", Argv: append([]string{e.o.Cmd.Systemctl}, append(argv, s.Name)...)})
	}
	if enables(s) {
		var err error
		switch on, runs := enabled == "enabled", active == "active"; {
		case !on && !runs:
			err = undo("disable", "--now")
		case !on:
			err = undo("disable")
		case !runs:
			err = undo("stop")
		}
		if err != nil {
			return err
		}
		if err := runCmd(ctx, []string{e.o.Cmd.Systemctl, "enable", "--now", s.Name}); err != nil {
			return err
		}
		e.printf("  %s enabled and started\n", s.Name)
		return nil
	}
	if s.Active != nil && *s.Active || s.Enabled != nil && *s.Enabled || s.Masked != nil && !*s.Masked {
		return fmt.Errorf("%w: service %s: only disable/stop, mask, and enable with start are supported", ErrRefused, s.Name)
	}
	if s.Enabled != nil || s.Active != nil {
		var err error
		switch off, stopped := enabled == "disabled" || enabled == "masked", active == "inactive" || active == "failed"; {
		case !off && !stopped:
			err = undo("enable", "--now")
		case !off:
			err = undo("enable")
		case !stopped:
			err = undo("start")
		}
		if err != nil {
			return err
		}
		if err := runCmd(ctx, []string{e.o.Cmd.Systemctl, "disable", "--now", s.Name}); err != nil {
			return err
		}
	}
	if s.Masked != nil {
		if enabled != "masked" {
			if err := undo("unmask"); err != nil {
				return err
			}
		}
		if err := runCmd(ctx, []string{e.o.Cmd.Systemctl, "mask", s.Name}); err != nil {
			return err
		}
	}
	e.printf("  %s disabled and masked\n", s.Name)
	return nil
}

// applyAppArmor puts each profile in enforce mode with aa-enforce, after
// backing up its file (aa-enforce rewrites the flags). Undo restores the
// file and reloads it. A profile not installed here is skipped; one the
// operator disabled or forced to complain is refused.
func (r *applyRun) applyAppArmor(ctx context.Context, aa *remediation.AppArmorAction) error {
	e := r.e
	for _, name := range aa.ProfilesFor(e.o.Host) {
		p := "/etc/apparmor.d/" + name
		if _, err := os.Lstat(e.path(p)); errors.Is(err, fs.ErrNotExist) {
			e.printf("  %s: not installed here, nothing to enforce\n", p)
			continue
		} else if err != nil {
			return err
		}
		for _, d := range []string{"disable", "force-complain"} {
			if _, err := os.Lstat(e.path("/etc/apparmor.d/" + d + "/" + name)); err == nil {
				return fmt.Errorf("%w: profile %s is in /etc/apparmor.d/%s (the operator's choice); not enforcing it", ErrRefused, name, d)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := r.backup(p); err != nil {
			return err
		}
		if err := r.record(undoStep{Op: "reload", Argv: []string{e.o.Cmd.AppArmorParser, "-r", e.path(p)}}); err != nil {
			return err
		}
		if err := runCmd(ctx, []string{e.o.Cmd.AAEnforce, e.path(p)}); err != nil {
			return err
		}
		e.printf("  %s: enforce\n", name)
	}
	return nil
}

var auditdHaltRe = regexp.MustCompile(`(?im)^[ \t]*(disk_full_action|disk_error_action|admin_space_left_action)[ \t]*=[ \t]*halt`)

func (r *applyRun) validate(ctx context.Context, v string) error {
	e := r.e
	if v == "auditd-never-halts" {
		b, err := os.ReadFile(e.path("/etc/audit/auditd.conf"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if auditdHaltRe.Match(b) {
			return fmt.Errorf("%w: auditd.conf halts the host on a full or failing disk (ADR-098 forbids it)", ErrRefused)
		}
		return nil
	}
	argv, err := e.validateArgv(v)
	if err != nil {
		return err
	}
	if err := runCmd(ctx, argv); err != nil {
		return fmt.Errorf("%w: %s failed: %v", ErrRefused, v, err)
	}
	e.printf("  %s: ok\n", v)
	return nil
}

// validateArgv is the argv of an allowlisted validation that is a command.
func (e *Executor) validateArgv(v string) ([]string, error) {
	if v == remediation.ValidateAideConfig {
		// Parses the config and reads nothing else: no database, no tree.
		return []string{e.o.Cmd.Aide, "--config=" + e.path(aideConfig), "--config-check"}, nil
	}
	return e.o.Cmd.argv(v)
}

func runCmd(ctx context.Context, argv []string, env ...string) error {
	_, err := runOut(ctx, argv, env...)
	return err
}

// runOut runs argv and returns what it printed.
func runOut(ctx context.Context, argv []string, env ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- argv comes from the allowlist, the model's validated names, or the undo record apply wrote in the operator-named backup directory
	cmd.Env = append(os.Environ(), env...)
	stopWithChildren(ctx, cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, bytes.TrimSpace(out))
	}
	return out, nil
}

// stopWithChildren makes the end of ctx end everything cmd started: killing
// apt-get alone left dpkg at work beside the undo, and holding the output
// open. A command nothing will cut off stays in the terminal's own group, so
// Ctrl-C still reaches it.
func stopWithChildren(ctx context.Context, cmd *exec.Cmd) {
	if ctx.Done() == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
}

// applyDivert adds a local dpkg diversion for p, so the file a package
// ships there is installed as p.distrib from now on and what p held is
// renamed out of the way. A path that is diverted already, by the operator
// or by a package, is left as it is, and undo then leaves it too.
func (r *applyRun) applyDivert(ctx context.Context, p string) error {
	e := r.e
	out, err := runOut(ctx, []string{e.o.Cmd.DpkgDivert, "--listpackage", p})
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != "" {
		e.printf("  %s: diverted already, left as it is\n", p)
		return nil
	}
	if err := r.record(undoStep{Op: "run", Argv: []string{e.o.Cmd.DpkgDivert, "--local", "--rename", "--remove", p}}); err != nil {
		return err
	}
	if err := runCmd(ctx, []string{e.o.Cmd.DpkgDivert, "--local", "--rename", "--add", p}); err != nil {
		return err
	}
	e.printf("  diverted %s\n", p)
	return nil
}

// --- undo ---------------------------------------------------------------------

// Undo replays a backup directory's undo record, newest step first.
func Undo(ctx context.Context, dir string, out io.Writer, allowNonRoot bool) error {
	if os.Geteuid() != 0 && !allowNonRoot {
		return fmt.Errorf("%w: undo needs root", ErrRefused)
	}
	b, err := os.ReadFile(filepath.Join(dir, "undo.json")) // #nosec G304 -- an operator-named backup directory
	if err != nil {
		return err
	}
	var steps []undoStep
	if err := json.Unmarshal(b, &steps); err != nil {
		return fmt.Errorf("%s/undo.json: %w", dir, err)
	}
	if out == nil {
		out = io.Discard
	}
	return runUndo(ctx, steps, out, allowNonRoot)
}

// runUndo replays steps newest first, then the reloads in the order they
// were recorded, so each reload reads the restored files.
func runUndo(ctx context.Context, steps []undoStep, out io.Writer, allowNonRoot bool) error {
	var errs []error
	order := make([]undoStep, 0, len(steps))
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Op != "reload" {
			order = append(order, steps[i])
		}
	}
	for _, s := range steps {
		if s.Op == "reload" {
			order = append(order, s)
		}
	}
	for _, s := range order {
		var err error
		switch s.Op {
		case "restore":
			var data []byte
			if data, err = os.ReadFile(s.Backup); err == nil {
				err = writeAtomic(s.Path, data, os.FileMode(s.Mode), s.UID, s.GID, allowNonRoot)
			}
		case "remove":
			if err = os.Remove(s.Path); errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		case "rmdir":
			if err = syscall.Rmdir(s.Path); errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		case "chmod":
			if err = chmodUnder(s.Tree, s.Path, os.FileMode(s.Mode)); err == nil && s.UID >= 0 {
				if cerr := os.Lchown(s.Path, s.UID, s.GID); cerr != nil && (!allowNonRoot || !errors.Is(cerr, fs.ErrPermission)) {
					err = cerr
				}
			}
		case "run", "reload":
			err = runCmd(ctx, s.Argv)
		default:
			err = fmt.Errorf("unknown undo step %q", s.Op)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("undo %s %s: %w", s.Op, s.Path+strings.Join(s.Argv, " "), err))
		} else {
			fmt.Fprintf(out, "  undone: %s %s\n", s.Op, s.Path+strings.Join(s.Argv, " "))
		}
	}
	return errors.Join(errs...)
}

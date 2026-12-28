// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package lichtools

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"unheaded/pkg/sandbox"
)

// Sandbox is the confined execution substrate. Nothing a driver asks for runs
// outside it. Spawn prepares confinement (and refuses a target that will not
// fit in RAM); Exec runs one bounded command inside the confinement; Destroy
// reaps it. Implementations must be safe for concurrent use.
type Sandbox interface {
	Spawn(ctx context.Context, t Target, lim Limits) (*Handle, error)
	Exec(ctx context.Context, h *Handle, argv []string) (ExecResult, error)
	Destroy(h *Handle) error
}

// Errors the substrate returns. Callers test with errors.Is.
var (
	// ErrWontFit: the host does not have enough free RAM for this sandbox's
	// memory limit (× the safety factor). Refused rather than risking OOM.
	ErrWontFit = errors.New("lichtools: sandbox will not fit in available memory")
	// ErrNoConfinement: the unprivileged confinement tools are unavailable, so
	// no sandbox without egress and with limits can be built. Fail closed —
	// never run unconfined.
	ErrNoConfinement = errors.New("lichtools: no confinement substrate available (need unshare, prlimit and user namespaces)")
	// ErrHalted: the kill switch has tripped; no new sandbox is spawned.
	ErrHalted = errors.New("lichtools: halted by kill switch")
)

// roRootFailExit is the exit code the in-namespace bootstrap returns when it
// cannot establish the file system view — run_harness then fails closed.
const roRootFailExit = "97"

// goEnvTimeout bounds one GoDirs call.
const goEnvTimeout = 30 * time.Second

// ExecResult is one bounded command run. Output is capped; Truncated says so.
type ExecResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	TimedOut  bool
	Truncated bool
	Duration  time.Duration
}

// Handle is one live sandbox. A netns sandbox holds the currently running
// process (if any) so Destroy and the kill switch can reap it.
type Handle struct {
	ID      string
	Target  Target
	Limits  Limits
	WorkDir string // cwd for Exec (optional; e.g. the project root for lich-runner)

	mu   sync.Mutex
	proc *os.Process // the Exec process-group leader, if running
	done bool
}

// maxExecOutputBytes caps each of stdout/stderr captured from a confined run.
const maxExecOutputBytes = 64 << 10

// netnsSandbox confines each command with an unprivileged user+net+pid+mount
// namespace and prlimit resource caps:
//
//   - no egress  : unshare -n gives an unconfigured network namespace with no
//     route off the box (proven in preflight H8).
//   - no host FS : every mount is read-only, /tmp and /dev/shm are private, and
//     only the configured writable paths are rebound rw. /run, the homes and
//     sandbox.DefaultHidden are empty: the command keeps this process's groups,
//     and with docker's or LXD's a socket there is root on the host.
//   - no way back: the command runs in a second user namespace. In the first it
//     would be root over these mounts and could take them off again.
//   - environment : sandboxEnv only.
//   - pid isolation: unshare --pid --mount-proc --fork.
//   - resources  : prlimit caps processes, address space, CPU seconds; a wall
//     clock timeout kills the whole process group.
//
// It creates NO persistent host state: no LXD container, no named netns, no
// nftables rule. Creating any of those is an [ESCALATE]; this is the
// unprivileged fallback the sprint's SAFETY brief prefers.
type netnsSandbox struct {
	unshareBin string
	prlimitBin string
	shBin      string
	readOnly   []string // host dirs kept visible, read-only, under a hidden one
	writable   []string // host dirs re-bound read-write inside the sandbox
	memAvailKB func() (int64, error)
	safety     float64
}

// NewNetnsSandbox builds the unprivileged sandbox. readOnly lists host dirs the
// confined command needs although they lie under a hidden path (the repository
// and the Go toolchain under a home). writable lists host dirs it may write to
// (e.g. the results tree); everything else is read-only or hidden. Returns
// ErrNoConfinement if unshare or prlimit is unavailable, so a caller never
// silently runs unconfined or without its process and CPU limits.
func NewNetnsSandbox(memFitSafety float64, readOnly []string, writable ...string) (Sandbox, error) {
	ub, err := exec.LookPath("unshare")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoConfinement, err)
	}
	pb, err := exec.LookPath("prlimit")
	if err != nil {
		return nil, fmt.Errorf("%w: the process and CPU limits need it: %v", ErrNoConfinement, err)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		sh = "/bin/sh"
	}
	if memFitSafety < 1.0 {
		memFitSafety = DefaultMemFitSafety
	}
	return &netnsSandbox{
		unshareBin: ub,
		prlimitBin: pb,
		shBin:      sh,
		readOnly:   append([]string(nil), readOnly...),
		writable:   append([]string(nil), writable...),
		memAvailKB: readMemAvailableKB,
		safety:     memFitSafety,
	}, nil
}

// Spawn runs the memory fit preflight and reserves a handle. The caller must
// have already validated the target against scope; Spawn does not widen it.
func (s *netnsSandbox) Spawn(_ context.Context, t Target, lim Limits) (*Handle, error) {
	lim.applyDefaults()
	if err := s.fits(lim.MemBytes); err != nil {
		return nil, err
	}
	return &Handle{ID: newHandleID(t), Target: t, Limits: lim}, nil
}

// fits refuses when free RAM is below MemBytes × safety. Swap is never counted.
func (s *netnsSandbox) fits(memBytes int64) error {
	availKB, err := s.memAvailKB()
	if err != nil {
		return fmt.Errorf("lichtools: cannot read available memory: %w", err)
	}
	need := int64(float64(memBytes) * s.safety)
	if availKB*1024 < need {
		return fmt.Errorf("%w: need %d bytes (%.1f×), have %d bytes free", ErrWontFit, need, s.safety, availKB*1024)
	}
	return nil
}

// Exec runs argv inside the confinement with a wall-clock timeout and bounded
// output. The process runs in its own group so Destroy / the kill switch can
// reap the whole tree.
func (s *netnsSandbox) Exec(ctx context.Context, h *Handle, argv []string) (ExecResult, error) {
	if h == nil {
		return ExecResult{}, errors.New("lichtools: nil handle")
	}
	if len(argv) == 0 {
		return ExecResult{}, errors.New("lichtools: empty argv")
	}
	h.mu.Lock()
	if h.done {
		h.mu.Unlock()
		return ExecResult{}, errors.New("lichtools: handle destroyed")
	}
	h.mu.Unlock()

	timeout := h.Limits.WallTimeout
	if timeout <= 0 {
		timeout = DefaultWallTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	full := s.confineArgv(h.Limits, argv)
	cmd := exec.CommandContext(cctx, full[0], full[1:]...) // #nosec G204 -- argv is server-built: unshare wrapper + a fixed bootstrap; the only variable tail is the scope-gated caller argv
	if h.WorkDir != "" {
		cmd.Dir = h.WorkDir
	}
	cmd.Env = sandboxEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // whole group
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second

	outBuf := &cappedBuffer{cap: maxExecOutputBytes}
	errBuf := &cappedBuffer{cap: maxExecOutputBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return ExecResult{}, fmt.Errorf("lichtools: start confined command: %w", err)
	}
	if err := h.started(cmd.Process); err != nil {
		_ = cmd.Wait()
		return ExecResult{}, err
	}

	waitErr := cmd.Wait()
	dur := time.Since(start)

	h.mu.Lock()
	h.proc = nil
	h.mu.Unlock()

	res := ExecResult{
		Stdout:    outBuf.String(),
		Stderr:    errBuf.String(),
		Truncated: outBuf.truncated || errBuf.truncated,
		Duration:  dur,
	}
	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = -1
		return res, nil
	}
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			res.ExitCode = ee.ExitCode()
			if strconv.Itoa(res.ExitCode) == roRootFailExit {
				return res, fmt.Errorf("lichtools: could not establish confinement; refused to run: %s", tailLines(res.Stderr, 1))
			}
			return res, nil
		}
		return res, fmt.Errorf("lichtools: confined command: %w", waitErr)
	}
	res.ExitCode = 0
	return res, nil
}

// confineArgv wraps the caller argv in:
//
//	unshare -r -n -m --pid --mount-proc --fork -- sh -c '<prelude>; exec "$@"' sh \
//	    unshare -r -m -- prlimit --nproc --cpu [--as] -- argv...
//
// The prelude (runs as mapped-root inside the namespaces) builds the file
// system view; the second unshare locks it.
func (s *netnsSandbox) confineArgv(lim Limits, argv []string) []string {
	cpuSecs := max(int(lim.WallTimeout/time.Second)+5, 5) // CPU-seconds backstop beyond the wall timeout
	inner := make([]string, 0, len(argv)+10)
	inner = append(inner, s.unshareBin, "-r", "-m", "--", s.prlimitBin,
		"--nproc="+strconv.Itoa(lim.PidsMax),
		"--cpu="+strconv.Itoa(cpuSecs))
	// RLIMIT_AS only when set (>0). The Go toolchain reserves a large
	// virtual arena, so run_harness passes ASBytes<=0 to skip it and relies
	// on the fit preflight + wall timeout + pids cap + semaphore instead.
	if lim.ASBytes > 0 {
		inner = append(inner, "--as="+strconv.FormatInt(lim.ASBytes, 10))
	}
	inner = append(append(inner, "--"), argv...)

	out := []string{s.unshareBin, "-r", "-n", "-m", "--pid", "--mount-proc", "--fork", "--",
		s.shBin, "-c", s.prelude() + `exec "$@"`, "sh"}
	return append(out, inner...)
}

// preludeHead holds the prelude's functions and its private /tmp. Every step
// that fails ends the run with roRootFailExit.
//
//	keep N DIR   sets a directory aside before what holds it is covered
//	cover DIR    puts an empty tmpfs over it
//	restore N DIR  puts the directory back in its place
const preludeHead = `fail() { echo "lich-mcp: confinement: $1" >&2; exit ` + roRootFailExit + `; }
keep() {
	[ -d "$2" ] || return 0
	mkdir "/tmp/.lich/$1" && mount --rbind "$2" "/tmp/.lich/$1" || fail "keep $2"
}
cover() {
	[ -d "$1" ] || return 0
	mount -t tmpfs -o mode=0755 tmpfs "$1" || fail "hide $1"
}
restore() {
	[ -d "/tmp/.lich/$1" ] || return 0
	mkdir -p "$2" && mount --move "/tmp/.lich/$1" "$2" || fail "restore $2"
}
mount --make-rprivate / || fail "private mounts"
mount -t tmpfs -o mode=1777 tmpfs /tmp && mkdir /tmp/.lich || fail "private /tmp"
`

// preludeReadOnly makes every mount in reach read-only except the scratch
// ones; a remount of / alone leaves /var, /run or /boot writable where they are
// mounts of their own. The options are kept: a user namespace may not drop them.
const preludeReadOnly = `mount -t tmpfs -o mode=1777 tmpfs /dev/shm || fail "private /dev/shm"
cat /proc/self/mountinfo > /tmp/.lich/mounts || fail "read the mounts"
while read -r _ _ _ _ mp opts _; do
	mp=$(printf '%b' "$mp")
	case "$mp" in /proc | /proc/* | /tmp | /tmp/* | /dev/shm) continue ;; esac
	[ -e "$mp" ] || continue
	case "$opts" in rw) opts= ;; rw,*) opts=",${opts#rw,}" ;; *) continue ;; esac
	mount -o "remount,bind,ro$opts" "$mp" || fail "read-only $mp"
done < /tmp/.lich/mounts
rm -r /tmp/.lich || fail "clean up"
`

// prelude is the in-namespace bootstrap that establishes FS confinement. It is
// fixed server-side text plus the server-configured (not model-controlled)
// paths, shell-quoted.
func (s *netnsSandbox) prelude() string {
	hidden := []string{"/run", "/home", "/root"}
	if home := filepath.Clean(os.Getenv("HOME")); filepath.IsAbs(home) && home != "/" {
		hidden = append(hidden, home)
	}
	hidden = append(hidden, sandbox.DefaultHidden...)
	// NixOS keeps its programs under /run. Sorted, a path comes back before what
	// lies in it (the module cache holds toolchains), and writable ones last.
	kept := append([]string{"/run/current-system"}, s.readOnly...)
	slices.Sort(kept)
	kept = append(kept, s.writable...)

	var b strings.Builder
	b.WriteString(preludeHead)
	for i, k := range kept {
		fmt.Fprintf(&b, "keep %d %s\n", i, shSingleQuote(k))
	}
	for _, h := range hidden {
		fmt.Fprintf(&b, "cover %s\n", shSingleQuote(h))
	}
	for i, k := range kept {
		fmt.Fprintf(&b, "restore %d %s\n", i, shSingleQuote(k))
	}
	b.WriteString(preludeReadOnly)
	for _, w := range s.writable {
		q := shSingleQuote(w)
		fmt.Fprintf(&b, "[ ! -d %s ] || mount -o remount,rw,bind %s || fail 'writable results'\n", q, q)
	}
	return b.String()
}

// sandboxEnvKeys are the variables a confined command gets from this process.
// The rest stays out: the server may hold an API key, and what the command
// prints goes back to the driver.
var sandboxEnvKeys = []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "TZ", "GOROOT", "GOTOOLCHAIN"}

func sandboxEnv() []string {
	env := []string{"TMPDIR=/tmp"}
	for _, k := range sandboxEnvKeys {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// GoDirs returns the directories a Go build in dir reads outside it: the
// installed toolchain, the one go.mod selects, and the module cache.
func GoDirs(ctx context.Context, dir string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, goEnvTimeout)
	defer cancel()
	var dirs []string
	for _, extra := range []string{"GOTOOLCHAIN=local", ""} {
		cmd := exec.CommandContext(ctx, "go", "env", "GOROOT", "GOMODCACHE")
		cmd.Dir = dir
		cmd.Env = os.Environ()
		if extra != "" {
			cmd.Env = append(cmd.Env, extra)
		}
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("lichtools: go env: %w", err)
		}
		for _, d := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if filepath.IsAbs(d) && !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	return dirs, nil
}

// shSingleQuote wraps s in single quotes, escaping any embedded single quote.
func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Destroy reaps any running process group for the handle and marks it done.
func (s *netnsSandbox) Destroy(h *Handle) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.proc != nil {
		_ = syscall.Kill(-h.proc.Pid, syscall.SIGKILL)
		h.proc = nil
	}
	h.done = true
	return nil
}

// terminate asks a handle's process group to stop (SIGTERM); the kill switch
// escalates to Destroy after a grace window.
func (h *Handle) terminate() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.proc != nil {
		_ = syscall.Kill(-h.proc.Pid, syscall.SIGTERM)
	}
}

// started records the running process group. The handle may have been
// destroyed since Exec looked at it: then the group is killed here.
func (h *Handle) started(p *os.Process) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		_ = syscall.Kill(-p.Pid, syscall.SIGKILL)
		return fmt.Errorf("%w: handle destroyed while the command started", ErrHalted)
	}
	h.proc = p
	return nil
}

func newHandleID(t Target) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s%s-%s", DefaultSandboxPrefix, t.Name, hex.EncodeToString(b[:]))
}

func readMemAvailableKB() (int64, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				return strconv.ParseInt(fields[1], 10, 64)
			}
		}
	}
	return 0, errors.New("lichtools: MemAvailable not found in /proc/meminfo")
}

// cappedBuffer collects up to cap bytes, then drops the rest and flags it.
type cappedBuffer struct {
	cap       int
	buf       []byte
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if len(c.buf) >= c.cap {
		c.truncated = true
		return len(p), nil
	}
	room := c.cap - len(c.buf)
	if room >= len(p) {
		c.buf = append(c.buf, p...)
	} else {
		c.buf = append(c.buf, p[:room]...)
		c.truncated = true
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string { return string(c.buf) }

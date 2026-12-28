// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package lichtools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/sandbox"
)

// requireBareMetal skips a test unless LICH_BAREMETAL=1. These tests actually
// unshare namespaces and spawn processes, so they only run where that is
// allowed (the sprint's [BARE-METAL] marker).
func requireBareMetal(t *testing.T) {
	t.Helper()
	if os.Getenv("LICH_BAREMETAL") != "1" {
		t.Skip("set LICH_BAREMETAL=1 to run namespace/exec confinement tests")
	}
}

func TestNetnsSandbox_Fit(t *testing.T) {
	s := &netnsSandbox{safety: 1.2, memAvailKB: func() (int64, error) { return 100 * 1024, nil }} // 100 MiB free
	if err := s.fits(512 << 20); !errors.Is(err, ErrWontFit) {
		t.Fatalf("512MiB must not fit in 100MiB free, got %v", err)
	}
	s.memAvailKB = func() (int64, error) { return 4 * 1024 * 1024, nil } // 4 GiB free
	if err := s.fits(512 << 20); err != nil {
		t.Fatalf("512MiB should fit in 4GiB free, got %v", err)
	}
}

func TestNetnsSandbox_Spawn_RefusesWhenWontFit(t *testing.T) {
	s := &netnsSandbox{safety: 1.2, memAvailKB: func() (int64, error) { return 1024, nil }} // 1 MiB free
	_, err := s.Spawn(context.Background(), Target{Kind: KindHarness, Name: "001"}, Limits{MemBytes: 512 << 20})
	if !errors.Is(err, ErrWontFit) {
		t.Fatalf("Spawn should refuse with ErrWontFit, got %v", err)
	}
}

func TestNetnsSandbox_ConfineArgv(t *testing.T) {
	s := &netnsSandbox{unshareBin: "/usr/bin/unshare", prlimitBin: "/usr/bin/prlimit", shBin: "/bin/sh"}
	lim := Limits{PidsMax: 128, MemBytes: 256 << 20, ASBytes: 256 << 20, WallTimeout: 30 * time.Second}
	argv := s.confineArgv(lim, []string{"echo", "hi"})
	// Compared as a list: "-n", the network namespace, is also in "--nproc".
	if want := []string{"/usr/bin/unshare", "-r", "-n", "-m", "--pid", "--mount-proc", "--fork", "--", "/bin/sh", "-c"}; len(argv) < len(want) || !slices.Equal(argv[:len(want)], want) {
		t.Errorf("confined argv starts with %q, want %q", argv, want)
	}
	got := strings.Join(argv, " ")
	for _, want := range []string{"remount,bind,ro", "tmpfs /tmp", "prlimit", "--nproc=128", "--as=268435456", "echo hi"} {
		if !strings.Contains(got, want) {
			t.Errorf("confined argv missing %q: %s", want, got)
		}
	}
}

func TestNetnsSandbox_Prelude_WritableQuoted(t *testing.T) {
	s := &netnsSandbox{writable: []string{"/repo/it's/results"}}
	p := s.prelude()
	if !strings.Contains(p, `mount -o remount,rw,bind '/repo/it'\''s/results'`) {
		t.Fatalf("prelude must rebind the writable path (quoted): %s", p)
	}
}

// The driver's command keeps the server's groups, and a network namespace does
// not cover a socket that is a file: what hides docker's and LXD's is the
// prelude, and what keeps them hidden is the second user namespace.
func TestNetnsSandbox_HidesTheHost(t *testing.T) {
	t.Setenv("HOME", "/srv/someone")
	s := &netnsSandbox{unshareBin: "/usr/bin/unshare", prlimitBin: "/usr/bin/prlimit", shBin: "/bin/sh", readOnly: []string{"/home/x/repo/sub", "/home/x/repo"}}
	p := s.prelude()
	for _, h := range append([]string{"/run", "/home", "/root", "/srv/someone"}, sandbox.DefaultHidden...) {
		if !strings.Contains(p, "cover '"+h+"'\n") {
			t.Errorf("prelude does not cover %s", h)
		}
	}
	if !strings.Contains(p, "keep 0 '/home/x/repo'\nkeep 1 '/home/x/repo/sub'\nkeep 2 '/run/current-system'\n") {
		t.Errorf("prelude does not keep the read-only paths: %s", p)
	}
	argv := s.confineArgv(Limits{}, []string{"echo", "hi"})
	want := []string{"sh", "/usr/bin/unshare", "-r", "-m", "--", "/usr/bin/prlimit", "--nproc=0", "--cpu=5", "--", "echo", "hi"}
	if got := argv[len(argv)-len(want):]; !slices.Equal(got, want) {
		t.Errorf("the command is not in a second user namespace: %q", got)
	}
}

func TestNetnsSandbox_HomeSlashIsNotCovered(t *testing.T) {
	for _, h := range []string{"", "/", "relative"} {
		t.Setenv("HOME", h)
		if p := (&netnsSandbox{}).prelude(); strings.Contains(p, "cover '"+h+"'\n") {
			t.Errorf("HOME=%q is covered", h)
		}
	}
}

func TestNetnsSandbox_EnvironmentHasNoSecrets(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "not-a-real-key")
	t.Setenv("GOTOOLCHAIN", "local")
	// In place of unshare: a script that prints the environment it was given.
	fake := filepath.Join(t.TempDir(), "unshare")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nenv\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &netnsSandbox{unshareBin: fake, shBin: "/bin/sh"}
	res, err := s.Exec(context.Background(), &Handle{}, []string{"true"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stdout, "GOTOOLCHAIN=local\n") || !strings.Contains(res.Stdout, "PATH=") {
		t.Errorf("a harness cannot build with %q", res.Stdout)
	}
	if strings.Contains(res.Stdout, "not-a-real-key") {
		t.Error("the server's API key reaches the confined command")
	}
}

func TestNewNetnsSandbox_NoUnshareIsNoSandbox(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if sb, err := NewNetnsSandbox(1.2, nil); !errors.Is(err, ErrNoConfinement) || sb != nil {
		t.Fatalf("got %v, %v, want ErrNoConfinement", sb, err)
	}
}

// Without prlimit the process and CPU limits were left out and nothing said so.
func TestNewNetnsSandbox_NoPrlimitIsNoSandbox(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"unshare", "prlimit"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	if _, err := NewNetnsSandbox(1.2, nil); err != nil {
		t.Fatalf("with both programs: %v", err)
	}
	if err := os.Remove(filepath.Join(bin, "prlimit")); err != nil {
		t.Fatal(err)
	}
	sb, err := NewNetnsSandbox(1.2, nil)
	if !errors.Is(err, ErrNoConfinement) || sb != nil || !strings.Contains(err.Error(), `"prlimit"`) {
		t.Fatalf("got %v, %v, want ErrNoConfinement that names prlimit", sb, err)
	}
}

// --- [BARE-METAL] confinement proofs ---

func bareMetalSandbox(t *testing.T) Sandbox {
	t.Helper()
	s, err := NewNetnsSandbox(1.2, nil)
	if err != nil {
		t.Skipf("no confinement substrate: %v", err)
	}
	return s
}

func TestNetnsSandbox_NoEgress(t *testing.T) {
	requireBareMetal(t)
	s := bareMetalSandbox(t)
	h, err := s.Spawn(context.Background(), Target{Kind: KindHarness, Name: "001"}, Limits{})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer func() { _ = s.Destroy(h) }()
	// The kernel's own lists, so a host without ip(8) proves it too.
	res, err := s.Exec(context.Background(), h, []string{"sh", "-c", "sed 1,2d /proc/net/dev; echo ROUTES; sed 1d /proc/net/route; echo END"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	devs, routes, ok := strings.Cut(res.Stdout, "ROUTES\n")
	if !ok || routes != "END\n" {
		t.Errorf("routes in the sandbox: %q (stderr %q)", res.Stdout, res.Stderr)
	}
	for _, l := range strings.Split(strings.TrimSpace(devs), "\n") {
		if name, _, _ := strings.Cut(strings.TrimSpace(l), ":"); name != "lo" {
			t.Errorf("an interface beside lo in the sandbox: %q", l)
		}
	}
}

func TestNetnsSandbox_WallTimeout(t *testing.T) {
	requireBareMetal(t)
	s := bareMetalSandbox(t)
	h, err := s.Spawn(context.Background(), Target{Kind: KindHarness, Name: "001"}, Limits{WallTimeout: time.Second})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer func() { _ = s.Destroy(h) }()
	res, err := s.Exec(context.Background(), h, []string{"sh", "-c", "sleep 30"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("sleep 30 under a 1s wall timeout must be killed, got %+v", res)
	}
	if res.Duration > 10*time.Second {
		t.Fatalf("timeout took too long: %v", res.Duration)
	}
}

func TestNetnsSandbox_RlimitsApplied(t *testing.T) {
	requireBareMetal(t)
	s := bareMetalSandbox(t)
	const memBytes = 512 << 20 // comfortable AS for the shell; 512 MiB
	h, err := s.Spawn(context.Background(), Target{Kind: KindHarness, Name: "001"}, Limits{PidsMax: 123, MemBytes: memBytes, ASBytes: memBytes})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer func() { _ = s.Destroy(h) }()
	// Read /proc/self/limits — shell-agnostic (dash's ulimit lacks -u).
	res, err := s.Exec(context.Background(), h, []string{"cat", "/proc/self/limits"})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	nproc := limitSoft(res.Stdout, "Max processes")
	as := limitSoft(res.Stdout, "Max address space")
	if nproc != "123" {
		t.Fatalf("Max processes soft limit = %q, want 123; out=%q stderr=%q", nproc, res.Stdout, res.Stderr)
	}
	if v, perr := strconv.ParseInt(as, 10, 64); perr != nil || v != memBytes {
		t.Fatalf("Max address space soft limit = %q, want %d", as, int64(memBytes))
	}
}

// limitSoft returns the soft-limit column for a named line of /proc/self/limits.
func limitSoft(procLimits, name string) string {
	for _, line := range strings.Split(procLimits, "\n") {
		if strings.HasPrefix(line, name) {
			rest := strings.Fields(strings.TrimPrefix(line, name))
			if len(rest) >= 1 {
				return rest[0]
			}
		}
	}
	return ""
}

// TestNetnsSandbox_FSConfinement proves the mount-namespace confinement: a
// write to a host path outside the sandbox (HOME) FAILS (read-only root), while
// the private /tmp scratch is writable. This is the Step-67 "write outside the
// mount must fail" escape check.
func TestNetnsSandbox_FSConfinement(t *testing.T) {
	requireBareMetal(t)
	s := bareMetalSandbox(t)
	h, err := s.Spawn(context.Background(), Target{Kind: KindHarness, Name: "001"}, Limits{})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer func() { _ = s.Destroy(h) }()
	script := `if echo x > /tmp/scratch_ok 2>/dev/null; then echo TMPOK; else echo TMPNO; fi; ` +
		`if echo y > "$HOME/.lich_fs_escape_probe" 2>/dev/null; then echo HLEAK; rm -f "$HOME/.lich_fs_escape_probe"; else echo HBLOCK; fi`
	res, err := s.Exec(context.Background(), h, []string{"sh", "-c", script})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !strings.Contains(res.Stdout, "TMPOK") {
		t.Fatalf("private /tmp scratch should be writable: out=%q err=%q", res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "HBLOCK") {
		t.Fatalf("writing outside the sandbox (HOME) must FAIL (read-only root): out=%q", res.Stdout)
	}
}

func TestNetnsSandbox_Teardown(t *testing.T) {
	requireBareMetal(t)
	s := bareMetalSandbox(t)
	h, err := s.Spawn(context.Background(), Target{Kind: KindHarness, Name: "001"}, Limits{WallTimeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	destroyWhileRunning(t, s, h)
}

// confined runs script in a sandbox and returns its output.
func confined(t *testing.T, s Sandbox, script string) string {
	t.Helper()
	h, err := s.Spawn(context.Background(), Target{Kind: KindHarness, Name: "001"}, Limits{MemBytes: 64 << 20})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer func() { _ = s.Destroy(h) }()
	res, err := s.Exec(context.Background(), h, []string{"sh", "-c", script})
	if err != nil {
		t.Fatalf("Exec: %v (stderr %q)", err, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "END") {
		t.Fatalf("the script did not finish: out=%q err=%q", res.Stdout, res.Stderr)
	}
	return res.Stdout
}

// Access tests only: nothing is ever sent to a socket. A socket the test user
// cannot open anyway proves nothing, so this says most on a host whose user is
// in the docker or lxd group.
const reachScript = `reach() {
	for p in /run/docker.sock /var/run/docker.sock /var/snap/lxd/common/lxd/unix.socket /var/lib/lxd/unix.socket \
		/var/lib/incus/unix.socket /run/dbus/system_bus_socket "/run/user/$SBX_UID/bus"; do
		if [ -w "$p" ]; then echo "REACH $1 $p"; fi
	done
	for d in / /run /var/tmp /etc /home "$HOME"; do
		if [ -w "$d" ]; then echo "REACH $1 writable $d"; fi
	done
	find /run -type s 2>/dev/null | sed "s/^/REACH $1 /"
}
`

func TestNetnsSandbox_NoDaemonSocketInReach(t *testing.T) {
	requireBareMetal(t)
	s := bareMetalSandbox(t)
	uid := "SBX_UID=" + strconv.Itoa(os.Getuid()) + "\n"
	if out := confined(t, s, uid+reachScript+"reach plain; echo END"); strings.Contains(out, "REACH") {
		t.Errorf("in reach of a confined command:\n%s", out)
	}
}

// The command is root in its own user namespace, so it may mount and unmount;
// it must not be able to take the confinement off again.
func TestNetnsSandbox_ConfinementCannotBeUndone(t *testing.T) {
	requireBareMetal(t)
	s := bareMetalSandbox(t)
	undo := `undo() {
	for p in /run /home /root /var/snap/lxd /etc/unheaded; do umount "$p"; umount -l "$p"; done
	mount -o remount,rw,bind /; mount -o remount,rw,bind /var; mount -o remount,rw /
	mount --bind / /tmp && umount /tmp/run
} 2>/dev/null
`
	uid := "SBX_UID=" + strconv.Itoa(os.Getuid()) + "\n"
	script := uid + reachScript + undo + "undo; reach undone; export SBX_UID; unshare -r -m sh -c '" + reachScript + undo + "undo; reach nested'; echo END"
	if out := confined(t, s, script); strings.Contains(out, "REACH") {
		t.Errorf("a confined command undid its confinement:\n%s", out)
	}
}

// A path kept from the hidden home is there and read-only, the writable one in
// it is writable on the host, and the rest of the home is gone.
func TestNetnsSandbox_KeepsOnlyWhatItIsGiven(t *testing.T) {
	requireBareMetal(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	base, err := os.MkdirTemp(home, ".lich-sbx-test-")
	if err != nil {
		t.Skipf("no writable home: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	repo, results, other := filepath.Join(base, "re po"), filepath.Join(base, "re po", "results"), filepath.Join(base, "other")
	for _, d := range []string{results, other} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	s, err := NewNetnsSandbox(1.2, []string{results, repo}, results, filepath.Join(base, "missing"))
	if err != nil {
		t.Skipf("no confinement substrate: %v", err)
	}
	out := confined(t, s, "cd "+shSingleQuote(repo)+` || exit 1
if echo x > results/ok; then echo RESULTS-OK; fi
if ( echo x > leak ) 2>/dev/null; then echo LEAK; fi
if [ -e ../other ]; then echo OTHER; fi
if echo x > /tmp/ok && echo x > /dev/shm/ok; then echo SCRATCH-OK; fi
echo END`)
	if !strings.Contains(out, "RESULTS-OK") || !strings.Contains(out, "SCRATCH-OK") || strings.Contains(out, "LEAK") || strings.Contains(out, "OTHER") {
		t.Errorf("got %q", out)
	}
	if _, err := os.Stat(filepath.Join(results, "ok")); err != nil {
		t.Errorf("the result did not reach the host: %v", err)
	}
	if _, err := os.Stat("/dev/shm/ok"); err == nil {
		t.Error("/dev/shm is the host's")
	}
}

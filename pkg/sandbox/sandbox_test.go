// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package sandbox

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
)

func TestArgs_Confinement(t *testing.T) {
	dir := t.TempDir()
	args, err := Args(Config{Dir: dir, Writable: []string{"/var/cache/x"}, ReadOnly: []string{"/opt/go"}, Env: []string{"GOFLAGS=-mod=mod", "GOPROXY=off"}}, []string{"bash", "check.sh"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--user", "--wait", "--pipe", "PrivateNetwork=yes", "ProtectHome=tmpfs", "ProtectSystem=strict", "PrivateTmp=yes",
		"NoNewPrivileges=yes", "MemoryMax=2G", "MemorySwapMax=0", "RuntimeMaxSec=600", "TasksMax=256",
		"BindPaths=" + dir, "WorkingDirectory=" + dir, "BindPaths=/var/cache/x", "BindReadOnlyPaths=/opt/go",
		"--setenv=GOFLAGS=-mod=mod", "--setenv=GOPROXY=off",
		"InaccessiblePaths=-/etc/unheaded", "InaccessiblePaths=-/var/lib/unheaded", "InaccessiblePaths=-/srv/backups",
		"InaccessiblePaths=-/var/snap/lxd", "InaccessiblePaths=-/var/lib/lxd", "InaccessiblePaths=-/var/lib/incus", "TemporaryFileSystem=/run:ro",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	i := slices.Index(args, "--")
	if i < 0 || strings.Join(args[i+1:], " ") != "bash check.sh" {
		t.Errorf("command not after --: %v", args)
	}
}

func mkdir(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestArgs_Refuses(t *testing.T) {
	dir := t.TempDir()
	for name, cfg := range map[string]Config{
		"relative dir":   {Dir: "rel"},
		"missing dir":    {Dir: "/nonexistent/sbx"},
		"bad env key":    {Dir: dir, Env: []string{"lower=x"}},
		"env no equals":  {Dir: dir, Env: []string{"FOO"}},
		"env newline":    {Dir: dir, Env: []string{"FOO=a\nb"}},
		"bad writable":   {Dir: dir, Writable: []string{"rel/path"}},
		"writable colon": {Dir: dir, Writable: []string{"/a:/b"}},
		"bad read-only":  {Dir: dir, ReadOnly: []string{"rel"}},
		"bad memory":     {Dir: dir, MemoryMax: "lots"},
		// A colon is a second path to systemd, a space the next one.
		"dir colon":       {Dir: mkdir(t, "a:b")},
		"dir space":       {Dir: mkdir(t, "a b")},
		"read-only colon": {Dir: dir, ReadOnly: []string{"/a:/b"}},
		"bad hidden":      {Dir: dir, Hidden: []string{"rel"}},
		"hidden space":    {Dir: dir, Hidden: []string{"/a /b"}},
	} {
		if _, err := Args(cfg, []string{"true"}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Args(Config{Dir: dir}, nil); err == nil {
		t.Error("empty command accepted")
	}
	if a, _ := Args(Config{Dir: dir, RuntimeMax: 3 * time.Second, TasksMax: 9, MemoryMax: "512M"}, []string{"true"}); !strings.Contains(strings.Join(a, " "), "RuntimeMaxSec=3 -p TasksMax=9") {
		t.Errorf("limits not applied: %v", a)
	}
	if a, _ := Args(Config{Dir: dir, RuntimeMax: 300 * time.Millisecond}, []string{"true"}); !strings.Contains(strings.Join(a, " "), "RuntimeMaxSec=1 ") {
		t.Errorf("a limit under a second became no limit: %v", a)
	}
}

func TestLimitedBuffer(t *testing.T) {
	b := &limitedBuffer{n: 5}
	_, _ = b.Write([]byte("abc"))
	_, _ = b.Write([]byte("defgh"))
	if b.buf.String() != "abcde" || !b.truncated {
		t.Errorf("%q %v", b.buf.String(), b.truncated)
	}
}

// fakeSystemd writes a systemd-run that stays until killed and a systemctl
// that records its arguments.
func fakeSystemd(t *testing.T, ctlExit int) (run, ctl, runLog, ctlLog string) {
	t.Helper()
	base := t.TempDir()
	run, ctl = filepath.Join(base, "systemd-run"), filepath.Join(base, "systemctl")
	runLog, ctlLog = filepath.Join(base, "run.log"), filepath.Join(base, "ctl.log")
	script := func(p, body string) {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { // #nosec G306 -- test program
			t.Fatal(err)
		}
	}
	script(run, `echo "$@" > `+runLog+`; exec sleep 30`)
	script(ctl, `echo "$@" > `+ctlLog+`; exit `+strconv.Itoa(ctlExit))
	return run, ctl, runLog, ctlLog
}

// cancelAt cancels when p has something in it. The fake unit ends by itself
// after 30 s, so a p that never comes fails the caller, not the run.
func cancelAt(p string, cancel context.CancelFunc) {
	defer cancel()
	for range 6000 {
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRun_CancelStopsTheUnit(t *testing.T) {
	run, ctl, runLog, ctlLog := fakeSystemd(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go cancelAt(runLog, cancel)
	if _, err := Run(ctx, Config{Dir: t.TempDir(), SystemdRun: run, Systemctl: ctl}, []string{"true"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	started, err := os.ReadFile(runLog) // #nosec G304 -- test temp dir
	if err != nil {
		t.Fatal(err)
	}
	unit, ok := strings.CutPrefix(strings.Fields(string(started))[0], "--unit=")
	if !ok {
		t.Fatalf("no unit name: %s", started)
	}
	stopped, err := os.ReadFile(ctlLog) // #nosec G304 -- test temp dir
	if err != nil {
		t.Fatalf("the unit was never stopped: %v", err)
	}
	if got := strings.TrimSpace(string(stopped)); got != "--user stop -- "+unit {
		t.Errorf("systemctl %q, unit %q", got, unit)
	}
}

func TestRun_SaysSoWhenTheStopFails(t *testing.T) {
	for code, wantStopErr := range map[int]bool{5: false, 1: true} {
		run, ctl, runLog, _ := fakeSystemd(t, code)
		ctx, cancel := context.WithCancel(context.Background())
		go cancelAt(runLog, cancel)
		_, err := Run(ctx, Config{Dir: t.TempDir(), SystemdRun: run, Systemctl: ctl}, []string{"true"})
		cancel()
		if got := err != nil && strings.Contains(err.Error(), "stop sandbox-"); got != wantStopErr {
			t.Errorf("systemctl exit %d: %v", code, err)
		}
	}
}

func TestRun_NoStopWhenTheCheckEnds(t *testing.T) {
	run, ctl, _, ctlLog := fakeSystemd(t, 0)
	if err := os.WriteFile(run, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil { // #nosec G306 -- test program
		t.Fatal(err)
	}
	r, err := Run(context.Background(), Config{Dir: t.TempDir(), SystemdRun: run, Systemctl: ctl}, []string{"true"})
	if err != nil || r.Exit != 3 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := os.Stat(ctlLog); err == nil {
		t.Error("stopped a unit that had ended")
	}
}

// The bound is the caller's, and what the client could not start is an error,
// not a check that passed.
func TestRun_OutputLimitAndNoClient(t *testing.T) {
	run, ctl, _, _ := fakeSystemd(t, 0)
	if err := os.WriteFile(run, []byte("#!/bin/sh\necho 0123456789\n"), 0o700); err != nil { // #nosec G306 -- test program
		t.Fatal(err)
	}
	r, err := Run(context.Background(), Config{Dir: t.TempDir(), SystemdRun: run, Systemctl: ctl, OutputLimit: 4}, []string{"true"})
	if err != nil || r.Output != "0123" || !r.Truncated {
		t.Errorf("%+v %v", r, err)
	}
	r, err = Run(context.Background(), Config{Dir: t.TempDir(), SystemdRun: filepath.Join(t.TempDir(), "none")}, []string{"true"})
	if err == nil || r.Exit != -1 {
		t.Errorf("no client: %+v %v, want an error and exit -1", r, err)
	}
}

// Available is not satisfied by a unit that starts and fails.
func TestAvailable(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for code, want := range map[string]bool{"0": true, "1": false} {
		if err := os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\nexit "+code+"\n"), 0o700); err != nil { // #nosec G306 -- test program
			t.Fatal(err)
		}
		if err := Available(context.Background()); (err == nil) != want {
			t.Errorf("probe exits %s: %v", code, err)
		}
	}
}

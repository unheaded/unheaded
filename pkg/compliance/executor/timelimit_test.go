// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package executor

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/compliance/remediation"
)

// slowInstall makes the fake apt-get start a child on install, write its pid
// to the returned file and wait for it.
func (e *env) slowInstall() string {
	e.t.Helper()
	pid := filepath.Join(e.bin, "child")
	script := strings.Replace(recorder, "exit 0\n", fmt.Sprintf("[ \"$1\" = install ] || exit 0\nsleep 600 &\necho $! >%q.new; mv %q.new %q\nwait\n", pid, pid, pid), 1)
	if err := os.WriteFile(filepath.Join(e.bin, "apt-get"), []byte(script), 0o755); err != nil {
		e.t.Fatal(err)
	}
	return pid
}

// waitPid reads the child's pid once the fake has written it.
func waitPid(t *testing.T, file string) int {
	t.Helper()
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(file); err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
	}
	t.Fatal("apt-get never started its child")
	return 0
}

// ended reports that pid is gone, or dead and not yet reaped.
func ended(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return true
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return err != nil || strings.Contains(string(b), ") Z ")
}

// An apply cut off by its caller restores the host like any failed apply,
// commands included, and nothing it started works on beside the undo. Every
// undo command used to fail at once on the context that had just ended.
func TestApplyCutOffIsUndone(t *testing.T) {
	e := newEnv(t)
	child := e.slowInstall()
	before := e.snapshot()
	fx := inline(t, "cut-off",
		remediation.Action{File: &remediation.FileAction{Path: "/etc/sysctl.d/60-x.conf", Mode: "0644", Owner: "root", Group: "root", Parts: []remediation.Part{{Text: "kernel.kptr_restrict = 1\n"}}}},
		remediation.Action{Run: "sysctl --system"},
		remediation.Action{Package: &remediation.PackageAction{Name: "auditd"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	x := e.executor("east")
	x.o.Out = &out
	done := make(chan error, 1)
	go func() { _, err := x.Apply(ctx, fx); done <- err }()
	pid := waitPid(t, child)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	var err error
	select {
	case err = <-done:
	case <-time.After(time.Minute):
		t.Fatal("the apply did not end when its caller did")
	}
	if err == nil || !strings.Contains(err.Error(), "everything this apply changed was restored") {
		t.Errorf("err = %v", err)
	}
	if after := e.snapshot(); after != before {
		t.Errorf("not restored:\n%s\nwas:\n%s", after, before)
	}
	if want := "apt-get remove -y auditd\nsysctl --system\n"; !strings.HasSuffix(e.callLog(), want) {
		t.Errorf("calls:\n%s\nwant the undo's own at the end:\n%s", e.callLog(), want)
	}
	if j := readJournal(t, e); len(j) != 1 || j[0].Outcome != "restored" {
		t.Errorf("journal %+v, want one restored apply", j)
	}
	for end := time.Now().Add(time.Minute); !ended(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("what apt-get started is still running")
		}
	}
}

func TestUndoContextOutlivesTheDeadline(t *testing.T) {
	past := time.Now().Add(-time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), past)
	defer cancel()
	u, stop := undoContext(ctx)
	defer stop()
	if d, ok := u.Deadline(); u.Err() != nil || !ok || !d.Equal(past.Add(undoGrace)) {
		t.Errorf("err %v, deadline %v %v, want %v", u.Err(), d, ok, past.Add(undoGrace))
	}
}

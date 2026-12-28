// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build linux

package champion

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A run that is out of time, or whose caller has gone, ends with the step it
// was in, and the call returns. The audit row says that it was cut short.
func TestRunbookExecute_StoppedWithEverythingItStarted(t *testing.T) {
	needPython(t)
	for name, limit := range map[string]time.Duration{"out of time": 3 * time.Second, "caller gone": time.Hour} {
		c, store, _ := rbRoot(t, "infra/safe", safeRunbook, entry("infra/safe"))
		dir := filepath.Join(c.config.ProjectRoot, "scripts")
		child := filepath.Join(dir, "child")
		runner := "import os, subprocess, sys\nprint('begun', flush=True)\n" +
			"p = subprocess.Popen(['sleep', '600'])\n" +
			"open('" + child + ".new', 'w').write(str(p.pid))\nos.rename('" + child + ".new', '" + child + "')\np.wait()\n"
		if err := os.WriteFile(filepath.Join(dir, "run-runbook.py"), []byte(runner), 0o600); err != nil {
			t.Fatal(err)
		}
		saved := runbookRunLimit
		runbookRunLimit = limit
		ctx, cancel := context.WithCancel(context.Background())
		type answer struct {
			res *RunbookExecuteResult
			err error
		}
		done := make(chan answer, 1)
		go func() {
			res, err := c.RunbookExecute(ctx, "infra/safe", false)
			done <- answer{res, err}
		}()
		if name == "caller gone" {
			for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(child); err == nil {
					break
				}
			}
			cancel()
		}
		select {
		case a := <-done:
			if a.err != nil || a.res.ExitCode == 0 || !strings.Contains(a.res.Output, "begun") || !strings.Contains(a.res.Output, "rollback") {
				t.Errorf("%s: %+v, %v", name, a.res, a.err)
			}
			if last := lastAction(store); last.Status != "failed" || !strings.Contains(last.Error, "stopped") {
				t.Errorf("%s: action %+v", name, last)
			}
		case <-time.After(60 * time.Second):
			t.Errorf("%s: the call is still waiting", name)
		}
		wantGone(t, child)
		cancel()
		runbookRunLimit = saved
	}
}

// Something a finished runbook left running does not make it a failure.
func TestRunbookExecute_LeftoverDoesNotFailAGoodRun(t *testing.T) {
	needPython(t)
	c, _, _ := rbRoot(t, "infra/safe", safeRunbook, entry("infra/safe"))
	dir := filepath.Join(c.config.ProjectRoot, "scripts")
	child := filepath.Join(dir, "child")
	runner := "import subprocess\np = subprocess.Popen(['sleep', '600'])\nopen('" + child + "', 'w').write(str(p.pid))\nprint('did it')\n"
	if err := os.WriteFile(filepath.Join(dir, "run-runbook.py"), []byte(runner), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := c.RunbookExecute(context.Background(), "infra/safe", false)
	if b, rerr := os.ReadFile(child); rerr == nil {
		if pid, perr := strconv.Atoi(string(b)); perr == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	if err != nil || res.ExitCode != 0 || !strings.Contains(res.Output, "did it") {
		t.Fatalf("%+v, %v", res, err)
	}
}

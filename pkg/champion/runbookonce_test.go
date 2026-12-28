// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

//go:build unix

package champion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// serveTwice makes p answer its first read with first and every later one
// with second. p becomes a named pipe; before the writer closes it, which is
// what ends the first read, a regular file holding second is renamed over
// it. The returned func waits for the writer, reading p itself if nobody did.
func serveTwice(t *testing.T, p, first, second string) func() {
	t.Helper()
	next := p + ".next"
	if err := os.WriteFile(next, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		w, err := os.OpenFile(p, os.O_WRONLY, 0) // blocks until somebody reads
		if err != nil {
			done <- err
			return
		}
		_, werr := w.WriteString(first)
		rerr := os.Rename(next, p)
		done <- errors.Join(werr, rerr, w.Close())
	}()
	return func() {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serving %s: %v", p, err)
			}
		case <-time.After(30 * time.Second):
			_, _ = os.ReadFile(p)
			<-done
			t.Errorf("%s was never read", p)
		}
	}
}

func oneStep(meta, say string) string {
	return "apiVersion: runbook/v1\nkind: Runbook\nmetadata:\n  name: x\n" + meta + "steps:\n  - name: look\n    action: shell\n    command: echo " + say + "\n"
}

const (
	pipeApproved = "  status: approved\n  approved_by: stevie\n  approved_at: \"2026-11-18\"\n"
	pipeDraft    = "  status: draft\n  approved_by: \"\"\n"
)

// The bytes the manifest check hashed are the bytes the approval is judged
// on and the bytes the runner is handed: the file is read once. Each case
// is a file that answers a second read with something else.
func TestRunbookExecute_HashedJudgedAndRunAreTheSameBytes(t *testing.T) {
	needPython(t)
	for _, tc := range []struct {
		name          string
		first, second string
		runs          bool
	}{
		// An unapproved runbook that is on the manifest, swapped for an
		// approved text once the hash is taken: judged a second time it
		// would pass, and the unapproved copy would run.
		{"listed and unapproved, then approved", oneStep(pipeDraft, "listed"), oneStep(pipeApproved, "swapped"), false},
		{"listed and without a status, then approved", oneStep("", "listed"), oneStep(pipeApproved, "swapped"), false},
		// An approved runbook on the manifest, swapped afterwards: it runs,
		// and what runs is what was hashed.
		{"listed and approved, then a draft", oneStep(pipeApproved, "listed"), oneStep(pipeDraft, "swapped"), true},
		{"listed and approved, then another approved text", oneStep(pipeApproved, "listed"), oneStep(pipeApproved, "swapped"), true},
	} {
		c, store, p := rbRoot(t, "infra/x", tc.first, entry("infra/x"))
		release := serveTwice(t, p, tc.first, tc.second)
		res, err := c.RunbookExecute(context.Background(), "infra/x", false)
		release()
		last := store.actions[len(store.actions)-1]
		if !tc.runs {
			if !errors.Is(err, ErrRunbookStatusNotApproved) || last.Status != "denied" {
				t.Errorf("%s: err = %v, action %q; want the approval's refusal of the listed bytes", tc.name, err, last.Status)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !strings.HasSuffix(res.Output, tc.first) || strings.Contains(res.Output, "swapped") {
			t.Errorf("%s: the runner was handed %q, want the hashed bytes", tc.name, res.Output)
		}
	}
}

// judgeRunbookBytes is every check a live run makes on the runbook's
// content, and it has no path to read: listed, same sha256, approved,
// parsable.
func TestJudgeRunbookBytes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	approved := []byte(oneStep(pipeApproved, "hello"))
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	listed := map[string]string{"infra/x.yaml": sum(approved)}
	if err := judgeRunbookBytes("infra/x.yaml", approved, listed, now); err != nil {
		t.Fatalf("listed and approved: %v", err)
	}
	if err := judgeRunbookBytes("infra/y.yaml", approved, listed, now); !errors.Is(err, ErrRunbookUnapproved) {
		t.Errorf("not listed: %v", err)
	}
	other := []byte(oneStep(pipeApproved, "other"))
	if err := judgeRunbookBytes("infra/x.yaml", other, listed, now); !errors.Is(err, ErrRunbookUnapproved) {
		t.Errorf("another sha256: %v", err)
	}
	draft := []byte(oneStep(pipeDraft, "hello"))
	if err := judgeRunbookBytes("infra/x.yaml", draft, map[string]string{"infra/x.yaml": sum(draft)}, now); !errors.Is(err, ErrRunbookStatusNotApproved) {
		t.Errorf("listed draft: %v", err)
	}
	// The clock handed in is the clock used.
	if err := judgeRunbookBytes("infra/x.yaml", approved, listed, time.Date(2026, 11, 17, 23, 0, 0, 0, time.UTC)); !errors.Is(err, ErrRunbookStatusNotApproved) {
		t.Errorf("the day before the approval: %v", err)
	}
}

// An approved runbook that does not say one thing, or that the strict reader
// cannot take as runbook/v1, is refused, as it was before the approval rule
// (review M1): a key written twice (PyYAML, the runner, keeps the last one,
// so what runs is not what a reader meets first) or a section of the wrong
// shape.
func TestRunbookExecute_ApprovedButMalformedRefused(t *testing.T) {
	needPython(t)
	head := "apiVersion: runbook/v1\nkind: Runbook\nmetadata:\n  name: x\n" + pipeApproved
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"command twice in a step", head + "steps:\n  - name: look\n    action: shell\n    command: echo first\n    command: echo second\n", ErrRunbookStatusNotApproved},
		{"steps twice", head + "steps:\n  - name: look\n    command: echo first\nsteps:\n  - name: other\n    command: echo second\n", ErrRunbookStatusNotApproved},
		{"action twice in a step", head + "steps:\n  - name: look\n    action: manual\n    command: echo first\n    action: shell\n", ErrRunbookStatusNotApproved},
		{"steps is a mapping", head + "steps:\n  look:\n    command: echo first\n", ErrRunbookMalformed},
		{"rollback is a scalar", head + "steps:\n  - name: look\n    command: echo first\nrollback: undo\n", ErrRunbookMalformed},
	} {
		c, store, _ := rbRoot(t, "infra/x", tc.body, entry("infra/x"))
		res, err := c.RunbookExecute(context.Background(), "infra/x", false)
		if err == nil {
			t.Errorf("%s: handed to the runner: %q", tc.name, res.Output)
			continue
		}
		if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "infra/x.yaml") {
			t.Errorf("%s: err = %v, want %v naming the file", tc.name, err, tc.want)
		}
		if last := store.actions[len(store.actions)-1]; last.ActionType != "runbook.execute" || last.Status != "denied" {
			t.Errorf("%s: action %+v, want runbook.execute denied", tc.name, last)
		}
		// A dry run executes nothing and is the runner's to judge.
		if _, err := c.RunbookExecute(context.Background(), "infra/x", true); err != nil {
			t.Errorf("%s: dry run refused: %v", tc.name, err)
		}
	}
}

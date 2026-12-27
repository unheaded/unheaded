// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package lichtools

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// A ticket stamped by a clock that ran ahead must not stay approved until
// that time comes round.
func TestPending_TicketFromTheFutureIsNotHonoured(t *testing.T) {
	s := newTestStore(t)
	base := time.Now()
	s.now = func() time.Time { return base.Add(30 * 24 * time.Hour) }
	tk, err := s.Park(ToolFileFinding, "x", json.RawMessage(`{"summary":"x"}`), confirmRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(tk.ID); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return base }
	if _, ok, _ := s.FindApproved(tk.CallHash); ok {
		t.Fatal("a ticket from 30 days ahead was honoured")
	}
	// A small step back is no reason to lose one.
	tk, err = s.Park(ToolFileFinding, "y", json.RawMessage(`{"summary":"y"}`), confirmRoot)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return base.Add(-time.Minute) }
	if _, err := s.Approve(tk.ID); err != nil {
		t.Fatalf("a minute's step back: %v", err)
	}
}

func TestSafeSummary_InvisibleAndCut(t *testing.T) {
	if got := safeSummary("a\u009bb\u202ec\u200bd\u2028e"); got != "a b c d e" {
		t.Errorf("got %q", got)
	}
	if got := safeSummary("a" + strings.Repeat("é", 300)); !utf8.ValidString(got) {
		t.Errorf("cut inside a character: %q", got)
	}
}

// chanSandbox reports each Destroy.
type chanSandbox struct {
	fakeSandbox
	gone chan string
}

func (c *chanSandbox) Destroy(h *Handle) error { c.gone <- h.ID; return nil }

// A sandbox spawned while the switch trips is registered after it.
func TestKillSwitch_RegisterAfterTripIsReaped(t *testing.T) {
	sb := &chanSandbox{gone: make(chan string, 1)}
	ks := NewKillSwitch("", time.Millisecond, sb, nil)
	ks.Trip("first")
	ks.Register(&Handle{ID: "late"})
	select {
	case id := <-sb.gone:
		if id != "late" {
			t.Fatalf("reaped %q", id)
		}
	default:
		t.Fatal("a handle registered after the trip was left running")
	}
}

// blockSandbox holds Destroy until told.
type blockSandbox struct {
	fakeSandbox
	entered, release chan struct{}
}

func (b *blockSandbox) Destroy(*Handle) error { close(b.entered); <-b.release; return nil }

// The server trips the switch and exits: a second trip must not return while
// the first still has a sandbox to kill.
func TestKillSwitch_SecondTripWaitsForTheFirst(t *testing.T) {
	sb := &blockSandbox{entered: make(chan struct{}), release: make(chan struct{})}
	ks := NewKillSwitch("", time.Millisecond, sb, nil)
	ks.Register(&Handle{ID: "a"})
	go ks.Trip("halt file")
	<-sb.entered
	second := make(chan struct{})
	go func() { ks.Trip("server shutdown"); close(second) }()
	select {
	case <-second:
		t.Fatal("the second trip returned before the sandbox was gone")
	case <-time.After(100 * time.Millisecond):
	}
	close(sb.release)
	<-second
}

func startSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "300")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skipf("no sleep: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

// Destroy between Exec's look at the handle and its start of the command.
func TestExec_DestroyedWhileStarting(t *testing.T) {
	h := &Handle{ID: "x"}
	cmd := startSleep(t)
	if err := (&netnsSandbox{}).Destroy(h); err != nil {
		t.Fatal(err)
	}
	if err := h.started(cmd.Process); !errors.Is(err, ErrHalted) {
		t.Fatalf("err = %v, want ErrHalted", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the command was left running")
	}
}

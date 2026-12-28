// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// soon fails the test when f does not return: a read that hangs holds the
// mailer's lock, and with it every mail.
func soon(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s hangs", what)
	}
}

// Whatever lies where a host file should be, the mailer goes on: the digest
// goes out, an intrusion is mailed at once, and the refused file is told in
// words of the mailer's own.
func TestAHostFileThatIsNoneStopsNoMail(t *testing.T) {
	good := func(bt *bootTest) string { return hostState(bt.c.t, 2, bootAt.Add(time.Hour)) }
	plant := map[string]func(*testing.T, *bootTest, string){
		"a named pipe": func(t *testing.T, _ *bootTest, path string) {
			if err := syscall.Mkfifo(path, 0o666); err != nil {
				t.Fatal(err)
			}
		},
		"a link to a good file": func(t *testing.T, bt *bootTest, path string) {
			bt.write(t, path+".real", good(bt))
			if err := os.Symlink(filepath.Base(path)+".real", path); err != nil {
				t.Fatal(err)
			}
		},
		"a directory": func(t *testing.T, _ *bootTest, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"a file over the bound": func(t *testing.T, bt *bootTest, path string) {
			bt.write(t, path, good(bt), strings.Repeat("#", hostStateFileMax))
		},
		"another account's file": func(t *testing.T, bt *bootTest, path string) {
			bt.write(t, path, good(bt))
			bt.m.cfg.HostStateUID++
		},
	}
	why := map[string]string{"a file over the bound": "it is too large", "another account's file": "it does not belong to uid"}
	for name, put := range plant {
		for _, boots := range []bool{false, true} {
			if boots && name != "a named pipe" && name != "a directory" {
				continue // boots.jsonl is in a directory of root's: any regular file there is root's
			}
			t.Run(name+map[bool]string{true: " as boots.jsonl", false: " as host_state.prom"}[boots], func(t *testing.T) {
				bt := newBootTest(t, "send")
				bt.m.cfg.Immediate = map[string]bool{"DecoyTouched": true}
				bt.c.t = digestAt
				path := bt.state
				if boots {
					path = bt.events
				} else {
					bt.write(t, bt.events, bootRecord(bootA, bootAt, "planned", "down"))
				}
				put(t, bt, path)
				soon(t, "the tick", func() { bt.at(t, digestAt) })
				if len(bt.f.sent) != 1 {
					t.Fatalf("%d digests, want 1", len(bt.f.sent))
				}
				d := bt.f.sent[0]
				want := why[name]
				if want == "" {
					want = "it is no regular file (a link, a pipe or a directory)"
				}
				if !strings.Contains(d.Body, "refuses the host's "+filepath.Base(path)+" since ") || !strings.Contains(d.Body, want) || !strings.Contains(d.Subject, "a host file refused") {
					t.Errorf("the digest does not say what was refused:\n%s\n%s", d.Subject, d.Body)
				}
				if !boots && !strings.Contains(d.Body, "stack down at boot (no current host state)") {
					t.Errorf("the refused file was believed:\n%s", d.Body)
				}
				soon(t, "an intrusion page", func() {
					a := alert("firing", "", "")
					a.Labels["alertname"], a.Fingerprint = "DecoyTouched", "decoy"
					if err := page(bt.m, a); err != nil {
						t.Error(err)
					}
				})
				if len(bt.f.sent) != 2 || bt.f.sent[1].Urgency != "page" {
					t.Errorf("the intrusion was not mailed at once: %q", subjects(bt.f))
				}
				soon(t, "GET /v1/line", func() { bt.m.Line() })
			})
		}
	}
}

// A refusal that is over is told once, across a restart; one that lasts is
// told every day; and a file that is not there is none.
func TestARefusedFileIsToldUntilItIsOver(t *testing.T) {
	bt := newBootTest(t, "send")
	bt.at(t, digestAt)
	if len(bt.f.sent) != 0 {
		t.Fatalf("files that are not there made a digest: %q", subjects(bt.f))
	}
	if err := syscall.Mkfifo(bt.state, 0o600); err != nil {
		t.Fatal(err)
	}
	bt.at(t, digestAt.Add(time.Hour))
	bt.at(t, digestAt.Add(24*time.Hour))
	bt.at(t, digestAt.Add(48*time.Hour))
	if len(bt.f.sent) != 2 {
		t.Fatalf("a refusal that lasts: %q, want a digest a day", subjects(bt.f))
	}
	if err := os.Remove(bt.state); err != nil {
		t.Fatal(err)
	}
	bt.write(t, bt.state, hostState(digestAt.Add(49*time.Hour), 2, bootAt))
	bt.at(t, digestAt.Add(49*time.Hour))
	bt.restart(t)
	bt.at(t, digestAt.Add(72*time.Hour))
	bt.at(t, digestAt.Add(96*time.Hour))
	if len(bt.f.sent) != 3 || !strings.Contains(bt.f.sent[2].Body, "refused the host's host_state.prom from Nov 21 10:00 CST to Nov 23 10:00 CST") {
		t.Fatalf("a refusal that is over is told once: %q\n%s", subjects(bt.f), bt.f.sent[len(bt.f.sent)-1].Body)
	}
}

// Nothing of the host is read with the lock held: a page that comes while a
// read stands still goes out.
func TestTheHostsFilesAreReadBeforeTheLock(t *testing.T) {
	bt := newBootTest(t, "send")
	bt.write(t, bt.events, bootRecord(bootA, bootAt, "planned", "down"))
	bt.write(t, bt.state, hostState(digestAt, 2, bootAt))
	look := bt.m.lookAtHost(false)
	for _, f := range []string{bt.events, bt.state} {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	bt.c.t = digestAt
	bt.m.mu.Lock()
	bt.m.look = look
	bt.m.st.PipelineLast = digestAt
	err := bt.m.tick()
	bt.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if len(bt.f.sent) != 1 || !strings.Contains(bt.f.sent[0].Body, "stack up since") {
		t.Fatalf("the tick did not go by the look taken before it: %q", subjects(bt.f))
	}
}

// A refused host_state.prom may hide a stack that was started: it does not
// excuse a silent alert path as "nobody has started the stack yet".
func TestARefusedHostStateExcusesNoSilence(t *testing.T) {
	for refused, mailed := range map[bool]int{false: 0, true: 1} {
		bt := newBootTest(t, "send")
		bt.m.cfg.BeatImmediate = true
		boot := digestAt.Add(-3 * time.Hour)
		bt.write(t, bt.events, bootRecord(bootA, boot, "planned", "down"))
		if refused {
			if err := syscall.Mkfifo(bt.state, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		bt.m.st.PipelineLast, bt.m.started = boot.Add(-9*time.Hour), boot
		bt.c.t = digestAt.Add(-time.Hour)
		if err := bt.m.Tick(); err != nil {
			t.Fatal(err)
		}
		if len(bt.f.sent) != mailed {
			t.Errorf("refused %t: %q, want %d mails at once", refused, subjects(bt.f), mailed)
		}
	}
}

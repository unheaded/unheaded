// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"bufio"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A mail the relay has taken is sent, whatever comes after: said not to be,
// it goes out again at every tick and past every cap.

// quitDrops is a relay that takes a mail and closes the line at QUIT.
// refuse makes it answer 451 to the message instead.
func quitDrops(t *testing.T, refuse bool) (addr string, accepted *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted = &atomic.Int32{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
				say("220 relay")
				r, data := bufio.NewReader(c), false
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					l = strings.TrimRight(l, "\r\n")
					switch {
					case data && l != ".":
					case data && refuse:
						data = false
						say("451 not now")
					case data:
						data = false
						accepted.Add(1)
						say("250 taken")
					case strings.HasPrefix(l, "DATA"):
						data = true
						say("354 go on")
					case strings.HasPrefix(l, "QUIT"):
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	return ln.Addr().String(), accepted
}

func TestAMailTakenBeforeQuitFailsIsSent(t *testing.T) {
	addr, accepted := quitDrops(t, false)
	s := &smtpSender{addr: addr, host: "127.0.0.1", from: "a@example.org", to: []string{"b@example.org"}, timeout: 5 * time.Second}
	if err := s.Send(Message{Urgency: "page", Subject: "x", Body: "y"}); err != nil {
		t.Fatalf("the relay took the mail and Send says %v: it would be sent again", err)
	}
	if n := accepted.Load(); n != 1 {
		t.Fatalf("%d mails at the relay, want 1", n)
	}
}

func TestAMailTheRelayRefusesIsNotSent(t *testing.T) {
	addr, _ := quitDrops(t, true)
	s := &smtpSender{addr: addr, host: "127.0.0.1", from: "a@example.org", to: []string{"b@example.org"}, timeout: 5 * time.Second}
	if err := s.Send(Message{Urgency: "page", Subject: "x", Body: "y"}); err == nil {
		t.Fatal("the relay answered 451 to the message and Send says it was sent")
	}
}

// blockState makes every write of m's state fail, for root too, until the
// returned function is called.
func blockState(t *testing.T, m *Mailer) (unblock func()) {
	t.Helper()
	if err := os.Mkdir(m.statePath+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(m.statePath + ".tmp"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOneDigestWhenTheStateCannotBeWritten(t *testing.T) {
	m, f, c := newDigestTest(t, 6, "DecoyBaitTaken")
	if err := m.PipelineSeen(); err != nil {
		t.Fatal(err)
	}
	if err := m.Ticket(Webhook{Alerts: []Alert{alert("firing", "kev-feed", "slow")}}); err != nil {
		t.Fatal(err)
	}
	unblock := blockState(t, m)
	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	for range 30 {
		_ = m.PipelineSeen()
		_ = m.Tick()
		c.t = c.t.Add(time.Minute)
	}
	if len(f.sent) != 1 {
		t.Fatalf("%d digests in half an hour with an unwritable state, want 1", len(f.sent))
	}
	// The cap is not spent by copies: an intrusion alert still goes, once.
	for range 5 {
		_ = page(m, promoted("firing", "DecoyBaitTaken"))
	}
	if len(f.sent) != 2 || !strings.Contains(f.sent[1].Subject, "DecoyBaitTaken") {
		t.Fatalf("%d mails after an intrusion alert handed over five times, want the digest and one page", len(f.sent))
	}
	// Written again as soon as it can be, so a restart does not repeat it.
	unblock()
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	again, err := NewMailer(m.cfg, f, strings.TrimSuffix(m.statePath, "/state.json"), c.now)
	if err != nil {
		t.Fatal(err)
	}
	_ = again.PipelineSeen()
	if err := again.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 2 {
		t.Fatalf("%d mails after a restart, want no second digest", len(f.sent))
	}
}

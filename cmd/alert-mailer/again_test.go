// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// touched is an intrusion alert that began at `at`.
func touched(status, name string, at time.Time) Alert {
	a := promoted(status, name)
	a.StartsAt = at
	return a
}

func mailsAbout(f *fakeSender, what string) (n int) {
	for _, m := range f.sent {
		if strings.HasPrefix(m.Subject, "[page]") && strings.Contains(m.Subject, what) {
			n++
		}
	}
	return n
}

// West's ordinary night: touched and mailed at 22:58, powered off before the
// alert ended, so no all-clear was ever handed over. The touch of the next
// morning is another one.
func TestATouchAfterANightOffIsMailed(t *testing.T) {
	m, f, c := newDigestTest(t, 6, "DecoyBaitTaken")
	c.t = time.Date(2026, 10, 19, 22, 58, 0, 0, chicago)
	if err := page(m, touched("firing", "DecoyBaitTaken", c.t)); err != nil {
		t.Fatal(err)
	}
	c.t = time.Date(2026, 10, 20, 9, 35, 0, 0, chicago)
	if err := page(m, touched("firing", "DecoyBaitTaken", c.t.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	if n := mailsAbout(f, "DecoyBaitTaken"); n != 2 {
		t.Fatalf("%d pages for two touches a night apart, want 2", n)
	}
	// Alertmanager says the same alert again: no news.
	c.t = c.t.Add(20 * time.Minute)
	if err := page(m, touched("firing", "DecoyBaitTaken", time.Date(2026, 10, 20, 9, 34, 0, 0, chicago))); err != nil {
		t.Fatal(err)
	}
	if n := mailsAbout(f, "DecoyBaitTaken"); n != 2 {
		t.Fatalf("%d pages, want no mail for an alert said again", n)
	}
}

// An all-clear that a cap held back, or the relay refused, was told to no
// one; the next touch is news all the same.
func TestATouchAfterAnAllClearNobodyGotIsMailed(t *testing.T) {
	for name, block := range map[string]func(*Mailer, *fakeSender) func(){
		"capped":  func(m *Mailer, _ *fakeSender) func() { m.cfg.MaxPerHour = 1; return func() { m.cfg.MaxPerHour = 0 } },
		"refused": func(_ *Mailer, f *fakeSender) func() { f.err = errors.New("451"); return func() { f.err = nil } },
	} {
		t.Run(name, func(t *testing.T) {
			m, f, c := newDigestTest(t, 9, "DecoyBaitTaken")
			c.t = time.Date(2026, 10, 20, 10, 5, 0, 0, chicago)
			first := c.t
			if err := page(m, touched("firing", "DecoyBaitTaken", first)); err != nil {
				t.Fatal(err)
			}
			unblock := block(m, f)
			c.t = c.t.Add(3 * time.Minute)
			_ = page(m, touched("resolved", "DecoyBaitTaken", first))
			unblock()
			c.t = time.Date(2026, 10, 20, 12, 0, 0, 0, chicago)
			if err := page(m, touched("firing", "DecoyBaitTaken", c.t.Add(-time.Minute))); err != nil {
				t.Fatal(err)
			}
			if n := mailsAbout(f, "DecoyBaitTaken"); n != 2 {
				t.Fatalf("%d pages for two touches two hours apart, want 2", n)
			}
		})
	}
}

// A second tier that joins a burn already told of began after the mail, and
// is no news: the burn is the same one.
func TestASecondTierIsStillNoNews(t *testing.T) {
	m, f, c, _ := newTest(t, "send", 9)
	slow := alert("firing", "wotan", "slow")
	slow.StartsAt = c.t.Add(-time.Minute)
	if err := page(m, slow); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(10 * time.Minute)
	fast := alert("firing", "wotan", "fast")
	fast.StartsAt = c.t.Add(-time.Minute)
	if err := page(m, slow, fast); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 {
		t.Fatalf("%d mails for one burn in two tiers, want 1", len(f.sent))
	}
}

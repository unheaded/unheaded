// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// What the review of Phase 5 found (review-mailer.md, 2026-12-25): each test
// here was red on the tree the review read.

// H3. A page that goes at once and that the relay refused is owed: the mailer
// keeps it, says to its warden that it cannot send and since when, tries
// again by itself, and sends it once.
func TestARefusedAtOncePageStaysOwed(t *testing.T) {
	m, f, c := newDigestTest(t, 6, "DecoyBaitTaken")
	_ = m.PipelineSeen()
	f.err = errors.New("relay refuses")
	refused := c.t
	if err := page(m, promoted("firing", "DecoyBaitTaken")); err == nil {
		t.Fatal("the relay refused and the webhook was answered as taken")
	}
	a := m.beatAnswer()
	if a.Path.State != expectations.PathNoRelay || a.Path.Since != refused.Unix() || a.Path.Owed != 1 {
		t.Fatalf("the mailer tells its warden %+v; want no-relay since %d with one mail owed", a.Path, refused.Unix())
	}
	if err := a.Validate(); err != nil {
		t.Fatalf("the answer does not hold: %v", err)
	}
	// Nobody hands it over again: the mailer tries by itself.
	for range 10 {
		c.t = c.t.Add(time.Minute)
		_ = m.PipelineSeen()
		_ = m.Tick()
	}
	if len(f.sent) != 0 {
		t.Fatalf("%d mails through a relay that refuses", len(f.sent))
	}
	f.err = nil
	c.t = c.t.Add(time.Minute)
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 || !strings.Contains(f.sent[0].Subject, "DecoyBaitTaken") {
		t.Fatalf("the owed page did not go when the relay took mail again: %q", subjects(f))
	}
	if a := m.beatAnswer(); a.Path.State == expectations.PathNoRelay || a.Path.Owed != 0 || a.Path.Since != 0 {
		t.Errorf("after the mail went the mailer still tells its warden %+v", a.Path)
	}
	// Alertmanager hands it over again, and the next ticks pass: once.
	for range 5 {
		_ = page(m, promoted("firing", "DecoyBaitTaken"))
		c.t = c.t.Add(time.Minute)
		_ = m.Tick()
	}
	if len(f.sent) != 1 {
		t.Fatalf("the page went %d times", len(f.sent))
	}
	// It was mailed: the day's digest has nothing to add.
	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if len(f.sent) != 1 {
		t.Errorf("the digest repeats a page that was mailed: %q", subjects(f))
	}
}

// H3. While it is owed the day is not quiet: the digest leads with it. One
// that was never mailed and has ended is named in the next digest.
func TestAnOwedPageIsNamedInTheDigest(t *testing.T) {
	m, f, c := newDigestTest(t, 6, "DecoyBaitTaken")
	_ = m.PipelineSeen()
	f.err = errors.New("relay refuses")
	_ = page(m, promoted("firing", "DecoyBaitTaken"))
	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	if err := m.Tick(); err == nil {
		t.Fatal("an at-once page is owed and the mailer called the day quiet")
	}
	if m.Status(false).LastDigest == "2026-10-20" {
		t.Fatal("the day is dealt with while a mail is owed and none went")
	}
	// The relay takes mail again: the page goes first, at once, and the
	// digest has nothing left to say of it.
	f.err = nil
	c.t = c.t.Add(time.Minute)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if got := subjects(f); len(got) != 1 || !strings.HasPrefix(got[0], "[page] DecoyBaitTaken") {
		t.Fatalf("mails when the relay came back: %q", got)
	}

	// Never mailed, and over: an intrusion goes all the same, when it can
	// (the second review's H2); any other page is a line in the next digest.
	m3, f3, c3, _ := newTest(t, "send", 6)
	f3.err = errors.New("relay refuses")
	_ = page(m3, alert("firing", "wotan", "fast"))
	_ = page(m3, alert("resolved", "wotan", "fast"))
	f3.err = nil
	c3.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	_ = m3.Tick()
	if len(f3.sent) != 1 || !strings.HasPrefix(f3.sent[0].Subject, "[digest]") || !strings.Contains(f3.sent[0].Body, "wotan: fired Oct 20 02:00 and has ended; the page for it was never mailed (the relay refused it)") {
		t.Fatalf("a page that could never go is not named in the digest: %+v", f3.sent)
	}

	m2, f2, c2 := newDigestTest(t, 6, "DecoyBaitTaken")
	_ = m2.PipelineSeen()
	f2.err = errors.New("relay refuses")
	_ = page(m2, promoted("firing", "DecoyBaitTaken"))
	c2.t = c2.t.Add(10 * time.Minute)
	_ = page(m2, promoted("resolved", "DecoyBaitTaken"))
	f2.err = nil
	c2.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	_ = m2.PipelineSeen()
	_ = m2.Tick()
	if got := subjects(f2); len(got) != 1 || !strings.HasPrefix(got[0], "[page] DecoyBaitTaken: fired") || !strings.HasSuffix(got[0], "has ended") {
		t.Fatalf("an intrusion whose alert ended before its page could go: %q", got)
	}
	if a := m2.beatAnswer(); a.Path.State == expectations.PathNoRelay {
		t.Errorf("nothing is owed any more and the mailer still says %+v", a.Path)
	}
}

// policyMailer is a mailer from a policy as a host writes one, so that the
// policy's defaults are the mailer's.
func policyMailer(t *testing.T, mailer, rest string) (*Mailer, *fakeSender, *clock) {
	t.Helper()
	h := newHostEnv(t)
	h.policy(t, "  immediate: [HoneypotTouched]\n  immediate_key_labels: [host, decoy, service]\n"+mailer, rest)
	cfg, err := loadSettings(h.env["ALERT_MAILER_POLICY"])
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{time.Date(2026, 12, 25, 10, 0, 0, 0, chicago)}
	f := &fakeSender{}
	m, err := NewMailer(cfg, f, t.TempDir(), c.now)
	if err != nil {
		t.Fatal(err)
	}
	return m, f, c
}

func decoyAlert(key string) Alert {
	return Alert{Status: "firing", Fingerprint: key, Labels: map[string]string{"alertname": "HoneypotTouched", "host": "east", "decoy": key, "urgency": "page"},
		Annotations: map[string]string{"summary": "decoy " + key + " touched"}, StartsAt: time.Date(2026, 12, 25, 9, 55, 0, 0, chicago)}
}

// M1. An intrusion page never waits behind a cap spent by other mails: it
// has a small allowance of its own (mailer.immediate_past_cap, 4), which a
// flood of ordinary mail cannot spend and which is itself bounded. Past it
// the page is owed, written down once, and goes when the cap is fresh.
func TestAnIntrusionPageHasAnAllowanceOfItsOwn(t *testing.T) {
	m, f, c := policyMailer(t, "", "")
	_ = m.PipelineSeen()
	m.st.LastDigest = m.today() // the day's digest is done: what is held below is the pages
	// The day's cap of 6 and the hour's of 3 are spent by other mail.
	m.st.Day, m.st.Sent, m.st.Hour, m.st.HourSent = m.today(), 6, c.t.In(chicago).Format("2006-01-02T15"), 3
	for i, key := range []string{"web", "bastion", "router", "db"} {
		if err := page(m, decoyAlert(key)); err != nil {
			t.Fatal(err)
		}
		if len(f.sent) != i+1 || !strings.Contains(f.sent[i].Body, "past the cap") {
			t.Fatalf("intrusion page %d under a spent cap: %d mails sent", i+1, len(f.sent))
		}
	}
	// A page that is no intrusion is held as ever, and spends none of it.
	held := m.Status(false).HeldToday
	if _, err := m.deliver(Message{Urgency: "ticket", Subject: "[digest] x", Body: "y"}); err != nil || len(f.sent) != 4 {
		t.Fatalf("an ordinary mail went past the spent cap: %d mails, %v", len(f.sent), err)
	}
	if m.Status(false).HeldToday != held+1 {
		t.Error("the ordinary mail was not counted as held")
	}
	// The fifth: the allowance is spent too, and one mail an hour is left,
	// the first of them at once. The sixth is owed, counted as held once
	// however often Alertmanager and the ticks come back to it.
	_ = page(m, decoyAlert("hourly"))
	if len(f.sent) != 5 || !strings.Contains(f.sent[4].Body, "one mail every 1h0m0s names everything since the last") {
		t.Fatalf("the hourly mail: %q", subjects(f))
	}
	for range 12 {
		_ = page(m, decoyAlert("fifth"))
		c.t = c.t.Add(time.Minute)
		_ = m.PipelineSeen()
		_ = m.Tick()
	}
	if len(f.sent) != 5 {
		t.Fatalf("a sixth intrusion page went inside the hour: %q", subjects(f))
	}
	if got := m.Status(false).HeldToday; got != held+2 {
		t.Errorf("held today = %d, want %d: the owed page is counted once, not at every try", got, held+2)
	}
	if g := m.Gauges(); g.OwedAtOnce != 1 {
		t.Errorf("owed pages = %d, want the sixth", g.OwedAtOnce)
	}
	// The hour is over: it goes, by itself.
	c.t = c.t.Add(49 * time.Minute)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if len(f.sent) != 6 || !strings.Contains(f.sent[5].Subject, "fifth") {
		t.Fatalf("the owed page did not go when the hour was over: %q", subjects(f))
	}
	// The allowance is a setting; nothing makes it one.
	for _, tc := range []struct{ line, wantErr string }{
		{"  immediate_past_cap: 0", ""}, {"  immediate_past_cap: 10", ""}, {"  immediate_past_cap: -1", "mailer.immediate_past_cap"}, {"  immediate_past_cap: 11", "mailer.immediate_past_cap"},
	} {
		h := newHostEnv(t)
		h.policy(t, tc.line, "")
		_, err := loadSettings(h.env["ALERT_MAILER_POLICY"])
		if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%q: %v", tc.line, err)
		}
	}
	m0, f0, _ := policyMailer(t, "  immediate_past_cap: 0", "")
	m0.st.Day, m0.st.Sent = m0.today(), 6
	_ = page(m0, decoyAlert("web"))
	_ = page(m0, decoyAlert("web"), decoyAlert("db"))
	if len(f0.sent) != 1 {
		t.Errorf("with an allowance of 0 the hourly mail alone is left: %q", subjects(f0))
	}
}

// M3. Q1 for one mailer whose stack is dead: with beat.immediate the mailer
// that still stands mails "no heartbeat from Alertmanager" at once, once an
// outage; the all-clear is a line in the digest. Without the key it is the
// digest's first line, as ruled on 2026-11-17 (TestDigestDeliveryPipelineSilentIsADigestLine).
func TestTheStackGoneIsMailedAtOnceByTheMailerThatStands(t *testing.T) {
	m, f, c := policyMailer(t, "", "beat:\n  immediate: true\n")
	_ = m.PipelineSeen()
	last := c.t
	for range 19 {
		c.t = c.t.Add(time.Minute)
		_ = m.Tick()
	}
	if len(f.sent) != 0 {
		t.Fatalf("mailed inside the window: %q", subjects(f))
	}
	for range 180 {
		c.t = c.t.Add(time.Minute)
		_ = m.Tick()
	}
	if len(f.sent) != 1 || f.sent[0].Subject != "[page] alert pipeline silent" || f.sent[0].Urgency != "page" ||
		!strings.Contains(f.sent[0].Body, "no heartbeat from Alertmanager since "+last.In(chicago).Format("Jan 2 15:04 MST")) {
		t.Fatalf("three hours of a dead stack: %+v; want the one mail at once", f.sent)
	}
	// Back: no mail; the next digest says it once.
	_ = m.PipelineSeen()
	c.t = c.t.Add(time.Minute)
	_ = m.Tick()
	if len(f.sent) != 1 {
		t.Fatalf("the all-clear was a mail of its own: %q", subjects(f))
	}
	c.t = time.Date(2026, 12, 26, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	if len(f.sent) != 2 || !strings.Contains(f.sent[1].Body, "alert pipeline silent, receipts back at") {
		t.Fatalf("the digest does not carry the all-clear: %q", subjects(f))
	}
	// A second outage is a second mail; a relay that refuses it owes it.
	f.err = errors.New("relay refuses")
	for range 30 {
		c.t = c.t.Add(time.Minute)
		_ = m.Tick()
	}
	if a := m.beatAnswer(); a.Path.State != expectations.PathNoRelay {
		t.Errorf("the mail that says the alert path is gone was refused, and the mailer tells its warden %+v", a.Path)
	}
	f.err = nil
	c.t = c.t.Add(time.Minute)
	_ = m.Tick()
	c.t = c.t.Add(time.Minute)
	_ = m.Tick()
	if len(f.sent) != 3 || f.sent[2].Subject != "[page] alert pipeline silent" {
		t.Fatalf("the second outage: %q", subjects(f))
	}
}

// M2. A mailer that names another and would refuse its own warden's beats
// does not start: the other mailer reads "my mailer does not answer" as the
// primary's word that it sent nothing, and sends a second digest every day.
func TestAMailerThatWouldRefuseItsOwnWardenDoesNotStart(t *testing.T) {
	for name, tc := range map[string]struct {
		host, role, peer, hosts, allow string
		want                           string
	}{
		"west as Step 242 wrote it": {"west", "primary", "east", "east", "warden-east", "BEAT_HOSTS=west,east"},
		"east as Step 239 wrote it": {"east", "standby", "west", "west", "warden-west", "BEAT_HOSTS=west,east"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostEnv(t)
			h.beats(t, tc.host, tc.role, tc.peer)
			h.env["BEAT_HOSTS"], h.env["AUTH_ALLOW_CALLERS"] = tc.hosts, tc.allow
			cfg, code, _, errOut := h.load(t)
			if cfg != nil || code != exitConfig || !strings.Contains(errOut, tc.want) || !strings.Contains(errOut, tc.host) {
				t.Fatalf("exit %d, %q; want 2 and a line that says to set %s", code, errOut, tc.want)
			}
			var out, errBuf strings.Builder
			if code := run([]string{"--check-config"}, h.get, &out, &errBuf); code != exitConfig {
				t.Errorf("--check-config: exit %d", code)
			}
		})
	}
	// A certificate that has ended, or is not yet valid, is a listener no
	// warden will speak to.
	h := newHostEnv(t)
	h.beats(t, "west", "primary", "east")
	expired(t, h)
	if cfg, code, _, errOut := h.load(t); cfg != nil || code != exitConfig || !strings.Contains(errOut, "BEAT_TLS_CERT") || !strings.Contains(errOut, "ended") {
		t.Errorf("a certificate that ended: exit %d, %q", code, errOut)
	}
}

// L2. With another mailer named, the standby's time must begin and its
// silence window end before midnight: later, the day has turned and nobody
// sends.
func TestADigestLateInTheEveningIsRefusedWithTwoMailers(t *testing.T) {
	late := strings.Replace(unitPolicy, `digest_at: "09:00"`, `digest_at: "23:45"`, 1)
	h := newHostEnv(t)
	h.beats(t, "west", "primary", "east")
	if err := os.WriteFile(h.env["ALERT_MAILER_POLICY"], []byte(strings.NewReplacer("%MAILER%", "", "%REST%", "").Replace(late)), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg, code, _, errOut := h.load(t); cfg != nil || code != exitConfig || !strings.Contains(errOut, "midnight") {
		t.Errorf("digest_at 23:45 with a standby: exit %d, %q", code, errOut)
	}
	// Alone, any hour is right.
	delete(h.env, "ALERT_MAILER_PEER")
	if cfg, code, _, errOut := h.load(t); cfg == nil {
		t.Errorf("digest_at 23:45 alone: exit %d, %q", code, errOut)
	}
}

// L3. A mailer that stops between the relay's yes and the write sends the
// digest again at its next start, uncounted. Once is the price of not
// knowing; the unit's thirty starts must not be thirty digests.
func TestACrashAfterTheRelaysYesIsTwoDigestsAtMost(t *testing.T) {
	dir := t.TempDir()
	c := &clock{time.Date(2026, 12, 25, 8, 0, 0, 0, chicago)}
	f := &fakeSender{}
	cfg := Settings{Mode: "send", Delivery: "digest", MaxPerDay: 6, MaxPerHour: 3, Reminder: 12 * time.Hour, DigestH: 9, Loc: chicago}
	m, err := NewMailer(cfg, f, dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Ticket(Webhook{Alerts: []Alert{alert("firing", "overlay", "slow")}}); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		c.t = time.Date(2026, 12, 25, 9, i, 0, 0, chicago)
		// The relay takes the mail and the process dies before it can write
		// that it did: what is on the disk is what was there when the send
		// began.
		crash := &crashingSender{fakeSender: f}
		m, err = NewMailer(cfg, crash, dir, c.now)
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() { _ = recover() }()
			_ = m.Tick()
		}()
	}
	if len(f.sent) > 2 {
		t.Fatalf("twelve starts that each died after the relay's yes: %d digests, want 2 at most", len(f.sent))
	}
	if len(f.sent) == 0 {
		t.Fatal("no digest at all")
	}
	// The day after is a day like any other.
	c.t = time.Date(2026, 12, 26, 9, 0, 0, 0, chicago)
	m, err = NewMailer(cfg, f, dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	n := len(f.sent)
	if err := m.Tick(); err != nil || len(f.sent) != n+1 {
		t.Fatalf("the next day's digest: %d new mails, %v", len(f.sent)-n, err)
	}
}

// crashingSender takes the mail and then stops the process: the state on the
// disk is put back to what it was when the send began, and the tick panics.
type crashingSender struct{ *fakeSender }

func (c *crashingSender) Send(m Message) error {
	_ = c.fakeSender.Send(m)
	panic("the process died after the relay's yes")
}

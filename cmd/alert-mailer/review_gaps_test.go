// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/expectations"
	"unheaded/pkg/metrics"
	"unheaded/pkg/testport"
	pqtls "unheaded/pkg/tls"
)

// The gaps the review of Phase 5 names (2026-12-25), and the roads to the
// same mail twice that were found after it.

// neverAnswers is a relay that takes the whole mail and says nothing.
func neverAnswers(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = c.Write([]byte("220 relay\r\n"))
				r, data := bufio.NewReader(c), false
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch {
					case data:
					case strings.HasPrefix(l, "DATA"):
						data = true
						_, _ = c.Write([]byte("354 go on\r\n"))
					default:
						_, _ = c.Write([]byte("250 ok\r\n"))
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// A relay that has the whole mail and does not answer has not refused it;
// one that answers 451 has.
func TestNoAnswerIsNotARefusal(t *testing.T) {
	send := func(addr string) error {
		s := &smtpSender{addr: addr, host: "127.0.0.1", from: "a@example.org", to: []string{"b@example.org"}, timeout: 300 * time.Millisecond}
		return s.Send(Message{Urgency: "page", Subject: "x", Body: "y"})
	}
	if err := send(neverAnswers(t)); !errors.Is(err, errUnconfirmed) {
		t.Errorf("a relay that never answers: %v, want errUnconfirmed", err)
	}
	refuses, _ := quitDrops(t, true)
	if err := send(refuses); err == nil || errors.Is(err, errUnconfirmed) {
		t.Errorf("a relay that answers 451: %v, want a refusal", err)
	}
	if err := send(testport.Unheard(t)); err == nil || errors.Is(err, errUnconfirmed) {
		t.Errorf("no relay at all: %v, want an error that is not errUnconfirmed", err)
	}
}

// Under such a relay a page is two copies at most and a digest one, each
// counted against the caps; what the digest told is told again the next day.
func TestAnUnansweredMailIsNotSentForEver(t *testing.T) {
	m, f, c := newDigestTest(t, 6, "DecoyBaitTaken")
	_ = m.PipelineSeen()
	f.mute = true
	_ = page(m, promoted("firing", "DecoyBaitTaken"))
	for range 30 {
		c.t = c.t.Add(time.Minute)
		_ = m.PipelineSeen()
		_ = page(m, promoted("firing", "DecoyBaitTaken"))
		_ = m.Tick()
	}
	if len(f.sent) != unansweredMax {
		t.Fatalf("%d copies in half an hour of a page the relay did not answer, want %d", len(f.sent), unansweredMax)
	}
	if got := m.Status(false).SentToday; got != unansweredMax {
		t.Errorf("%d counted against the cap, want %d", got, unansweredMax)
	}
	if a := m.beatAnswer(); a.Path.State == expectations.PathOK {
		t.Error("no mail was ever accepted and the mailer says ok")
	}
	if err := m.Ticket(Webhook{Alerts: []Alert{alert("firing", "overlay", "slow")}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Ticket(Webhook{Alerts: []Alert{alert("firing", "gone", "slow")}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Ticket(Webhook{Alerts: []Alert{alert("resolved", "gone", "slow")}}); err != nil {
		t.Fatal(err)
	}
	c.t = time.Date(2026, 10, 20, 9, 0, 0, 0, chicago)
	for range 60 {
		_ = m.PipelineSeen()
		_ = m.Tick()
		c.t = c.t.Add(time.Minute)
	}
	digests, pages := 0, 0
	for _, s := range subjects(f) {
		if strings.HasPrefix(s, "[digest]") {
			digests++
		} else {
			pages++
		}
	}
	// The page is still owed: an hour later, and then ever rarer.
	if digests != 1 || pages != unansweredMax+1 {
		t.Fatalf("%d digests and %d copies of the page to a relay that does not answer, want 1 and %d", digests, pages, unansweredMax+1)
	}
	sent := len(f.sent)
	f.mute = false
	c.t = time.Date(2026, 10, 21, 9, 0, 0, 0, chicago)
	_ = m.PipelineSeen()
	_ = m.Tick()
	last := f.sent[len(f.sent)-1]
	if len(f.sent) != sent+2 || !strings.Contains(last.Body, "SLO overlay") || !strings.Contains(last.Body, "gone") {
		t.Fatalf("the next day's digest does not repeat what the relay may not have taken: %q\n%s", subjects(f), last.Body)
	}
}

// A process that ends after the relay's yes and before the write finds the
// mail counted at its next start: whatever mail it is, starts are not mails
// past the caps.
func TestACrashAfterTheRelaysYesIsBoundedByTheCaps(t *testing.T) {
	m, f, c := policyMailer(t, "", "")
	dir := filepath.Dir(m.statePath)
	for range 20 {
		again, err := NewMailer(m.cfg, &crashingSender{fakeSender: f}, dir, c.now)
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() { _ = recover() }()
			_ = page(again, decoyAlert("web"))
		}()
		c.t = c.t.Add(20 * time.Second)
	}
	// Each start finds the page owed and the try written down: two, and then
	// one an hour, inside the caps.
	if len(f.sent) != unansweredMax {
		t.Fatalf("twenty starts in seven minutes that each died after the relay's yes: %d mails, want %d", len(f.sent), unansweredMax)
	}
	if again, err := NewMailer(m.cfg, f, dir, c.now); err != nil || again.st.Sent != unansweredMax || len(again.st.OwedPages) != 1 {
		t.Errorf("next start: %d counted, %d owed, %v", again.st.Sent, len(again.st.OwedPages), err)
	}
	// A refused mail is not counted: it is taken back.
	m2, f2, _ := policyMailer(t, "", "")
	f2.err = errors.New("relay refuses")
	for range 5 {
		_ = page(m2, decoyAlert("web"))
	}
	if m2.st.Sent != 0 || m2.st.HourSent != 0 || m2.st.ImmediateOverCap != 0 {
		t.Errorf("refused mail is counted: %d today, %d this hour, %d past the cap", m2.st.Sent, m2.st.HourSent, m2.st.ImmediateOverCap)
	}
	m2.st.Sent = m2.cfg.MaxPerDay
	_ = page(m2, decoyAlert("web"))
	if m2.st.ImmediateOverCap != 0 {
		t.Errorf("a refused mail past the cap spent the allowance: %d", m2.st.ImmediateOverCap)
	}
}

// A primary that died inside its digest's send does not give the day to the
// standby: the relay may have taken it.
func TestADigestWithNoOutcomeIsNotTheStandbys(t *testing.T) {
	w := newWorld(t)
	w.start(w.west)
	w.start(w.east)
	w.on(at(8, 30), func() { ticket(w.west, "overlay") })
	w.on(at(9, 0), func() {
		m := w.west.m
		m.send = &crashingSender{fakeSender: w.west.mail}
		func() {
			defer func() { _ = recover() }()
			_ = m.Tick()
		}()
		w.stop(w.west)
	})
	w.on(at(9, 20), func() { w.start(w.west) })
	w.run(at(18, 0), orders()[0])
	if west, east := len(w.west.mails("ticket")), len(w.east.mails("ticket")); west != 1 || east != 0 {
		t.Fatalf("west %d, east %d digests; want the one the relay took: %q %q", west, east, subjects(w.west.mail), subjects(w.east.mail))
	}
	if w.west.outbox("unknown") != 1 {
		t.Error("the try with no outcome is not written down")
	}
}

// A goodbye: away and not silent, until beat.planned_max; never for the
// mailer's own host; and the mail that waits on a host being shut down is
// still said.
func TestAGoodbyeIsNotASilence(t *testing.T) {
	now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	win := beatWindows{silentAfter: 10 * time.Minute, plannedMax: 24 * time.Hour}
	for _, tc := range []struct {
		name  string
		h     hostBeat
		start time.Duration // this mailer started so long ago
		own   bool
		want  string
	}{
		{"shut down an hour ago", hostBeat{LastSeen: now.Add(-time.Hour), Leaving: true}, 48 * time.Hour, false, beatAway},
		{"silent an hour, no goodbye", hostBeat{LastSeen: now.Add(-time.Hour)}, 48 * time.Hour, false, beatSilent},
		{"shut down an hour ago, this mailer started since", hostBeat{LastSeen: now.Add(-time.Hour), Leaving: true}, 30 * time.Minute, false, beatAway},
		{"shut down 24 hours ago", hostBeat{LastSeen: now.Add(-24 * time.Hour), Leaving: true}, 48 * time.Hour, false, beatAway},
		{"shut down longer ago than beat.planned_max", hostBeat{LastSeen: now.Add(-24*time.Hour - time.Second), Leaving: true}, 48 * time.Hour, false, beatSilent},
		{"its own host is not away while this mailer runs", hostBeat{LastSeen: now.Add(-time.Hour), Leaving: true}, 48 * time.Hour, true, beatSilent},
		{"shut down with an intrusion mail waiting", hostBeat{LastSeen: now.Add(-time.Minute), Leaving: true, Path: expectations.PathNoRelay, Owed: 1}, 48 * time.Hour, false, beatPathDown},
		{"shut down while its relay refused the digest", hostBeat{LastSeen: now.Add(-time.Minute), Leaving: true, Path: expectations.PathNoRelay}, 48 * time.Hour, false, beatAway},
		{"shut down after its own mailer had stopped", hostBeat{LastSeen: now.Add(-time.Minute), Leaving: true, Path: expectations.PathNoAnswer}, 48 * time.Hour, false, beatAway},
	} {
		if got := tc.h.state(now, now.Add(-tc.start), win, !tc.own); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// The goodbye by the wire: taken out of turn, once; the state is "away" on
// /metrics and in /v1/status, and the next boot's first beat ends it.
func TestAGoodbyeIsTakenOutOfTurn(t *testing.T) {
	b, _, _, c := beatHandlerForTest(t)
	take := func(beat expectations.Beat) string {
		t.Helper()
		_, reason := b.take("east", bytes.NewReader(encode(t, beat)))
		return reason
	}
	if r := take(beatOf("east", beatBootA, 1)); r != "" {
		t.Fatal(r)
	}
	c.t = c.t.Add(3 * time.Second)
	if r := take(beatOf("east", beatBootA, 2)); r != refRate {
		t.Fatalf("a beat three seconds after the last: %q, want %s", r, refRate)
	}
	bye := beatOf("east", beatBootA, 3)
	bye.Leaving = true
	if r := take(bye); r != "" {
		t.Fatalf("a goodbye three seconds after the last beat was refused: %s", r)
	}
	if got := b.of("east", c.t).State; got != beatAway {
		t.Fatalf("after its goodbye east is %s", got)
	}
	bye.Sequence = 4
	if r := take(bye); r != refRate {
		t.Fatalf("a second goodbye at once: %q, want %s", r, refRate)
	}
	reg := metrics.NewRegistry()
	for _, col := range b.collectors() {
		reg.MustRegister(col)
	}
	c.t = c.t.Add(8 * time.Hour)
	if v := b.of("east", c.t); v.State != beatAway || !v.Leaving {
		t.Fatalf("eight hours later: %+v", v)
	}
	var buf strings.Builder
	for _, col := range b.collectors() {
		_ = col.Write(&buf)
	}
	if !strings.Contains(buf.String(), `unheaded_beat_state{host="east",state="away"} 1`) {
		t.Error("/metrics does not say that east is away")
	}
	// Remembered across a restart of this mailer.
	again := newBeats(b.cfg, b.win, filepath.Dir(b.file), c.now)
	if got := again.of("east", c.t).State; got != beatAway {
		t.Errorf("after a restart east is %s", got)
	}
	if r := take(beatOf("east", beatBootB, 1)); r != "" {
		t.Fatal(r)
	}
	if got := b.of("east", c.t).State; got != beatOK {
		t.Errorf("up again: %s", got)
	}
}

// What the mails say about a planned night: nothing at once; a digest that
// goes anyway has a line; not back in beat.planned_max is one mail, which
// says when it was shut down.
func TestWhatIsSaidOfAShutDownHost(t *testing.T) {
	w := newWorld(t)
	both(w)
	w.start(w.west)
	w.start(w.east)
	w.on(at(10, 0), w.shutdown(w.east))
	w.on(at(11, 0), func() { ticket(w.west, "overlay") })
	w.on(at(34, 0), w.shutdown(w.west))
	w.run(at(33, 30), orders()[0])
	d := w.west.mails("ticket")
	if len(d) != 1 || strings.Contains(d[0].Subject, "east") || !strings.Contains(d[0].Body, "east was shut down at Dec 25 10:00 CST; its warden said so") {
		t.Fatalf("the digest of a day with east shut down: %+v", d)
	}

	w2 := newWorld(t)
	both(w2)
	w2.start(w2.west)
	w2.start(w2.east)
	w2.on(at(23, 10), w2.shutdown(w2.west))
	w2.run(at(47, 5), orders()[0])
	if len(w2.east.mail.sent) != 0 {
		t.Fatalf("a day after a shutdown in order: %q", subjects(w2.east.mail))
	}
	w2.run(at(72, 0), orders()[0])
	p := w2.east.mails("page")
	if len(p) != 1 || p[0].Subject != "[page] west silent" || !strings.Contains(p[0].Body, "when it was shut down (its warden said so); it has not come back in over 24h0m0s") {
		t.Fatalf("west did not come back: %+v", p)
	}
	if went := w2.east.sentAt[0]; went.Before(at(47, 10)) || went.After(at(47, 12)) {
		t.Errorf("said at %s, want just past beat.planned_max", went.Format("Jan 2 15:04"))
	}
}

// The mail for a death says what follows from it: no digest comes from that
// host, and none from here. West is dead from 03:00 for two days.
func TestTheMailForADeadHostSaysNoDigestComes(t *testing.T) {
	w := newWorld(t)
	both(w)
	w.start(w.west)
	w.start(w.east)
	w.on(at(8, 30), func() { ticket(w.west, "overlay") })
	w.on(at(27, 0), hostDown(w, w.west))
	w.run(at(75, 0), orders()[0])
	if len(w.west.mail.sent) != 1 || len(w.east.mail.sent) != 1 {
		t.Fatalf("west %q, east %q: want the first day's digest and the one mail at once", subjects(w.west.mail), subjects(w.east.mail))
	}
	m, went := w.east.mail.sent[0], w.east.sentAt[0]
	if m.Subject != "[page] west silent" || !strings.Contains(m.Body, "no digest comes from west while this lasts") || !strings.Contains(m.Body, "None comes from here") {
		t.Errorf("the mail at once:\n%s\n%s", m.Subject, m.Body)
	}
	if went.Before(at(27, 9)) || went.After(at(27, 12)) {
		t.Errorf("it went at %s, want beat.silent_after past 03:00", went.Format("Jan 2 15:04"))
	}
}

// A planned night on the mailer's own host: west's stack does not start at
// boot, so the unit's mailer, which does, has no heartbeat until a person
// starts it. After a shutdown in order that is the digest's to say; after a
// boot nobody planned, or with no word of the boot, it is mailed at once.
func TestAStackNotStartedSinceAPlannedBootIsNoMailAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name, previous string
		noFile         bool
		seen           bool // the stack ran after this boot, and stopped
		pages          int
	}{
		{name: "after a planned stop", previous: "planned"},
		{name: "after a clean shutdown", previous: "clean"},
		{name: "after a power loss", previous: "unclean", pages: 1},
		{name: "nobody knows how the last boot ended", previous: "unknown", pages: 1},
		{name: "no record of the boot", noFile: true, pages: 1},
		{name: "started since the boot and gone again", previous: "clean", seen: true, pages: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, f, c := policyMailer(t, "", "beat:\n  immediate: true\n")
			m.st.PipelineLast = c.t.Add(-9 * time.Hour) // the evening before
			m.st.LastDigest = m.today()
			m.cfg.BootEventsFile = filepath.Join(t.TempDir(), "boots.jsonl")
			if !tc.noFile {
				writeBoot(t, m.cfg.BootEventsFile, 1, c.t.Add(-time.Minute), tc.previous)
			}
			if tc.seen {
				_ = m.PipelineSeen()
			}
			for range 120 {
				c.t = c.t.Add(time.Minute)
				_ = m.Tick()
			}
			if len(f.sent) != tc.pages {
				t.Fatalf("two hours: %q, want %d", subjects(f), tc.pages)
			}
			c.t = time.Date(2026, 12, 26, 9, 0, 0, 0, chicago)
			_ = m.Tick()
			if d := f.sent[len(f.sent)-1]; len(f.sent) != tc.pages+1 || !strings.Contains(d.Subject, "alert pipeline silent") {
				t.Fatalf("the digest does not lead with it: %q", subjects(f))
			}
		})
	}
}

// writeBoot appends one boot to boots.jsonl, as boot-event.sh writes it.
func writeBoot(t *testing.T, path string, n int, at time.Time, previous string) {
	t.Helper()
	line, err := json.Marshal(BootEvent{BootID: fmt.Sprintf("%08x%s", n, beatBootA[8:]), BootedAt: at.Unix(), Host: "west", Previous: previous, Stack: "down",
		StackProjects: []string{"unheaded-dev"}})
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(old, append(line, '\n')...), 0o644); err != nil {
		t.Fatal(err)
	}
}

// L11. The standby mails at once about the primary's host and no other: its
// own warden's silence is a line, not a mail.
func TestTheStandbyDoesNotPageForItsOwnWarden(t *testing.T) {
	w := newWorld(t)
	both(w)
	w.start(w.west)
	w.start(w.east)
	w.on(at(10, 0), func() { w.east.wardenUp = false })
	w.run(at(18, 0), orders()[0])
	if len(w.east.mail.sent) != 0 {
		t.Fatalf("the standby mailed for its own warden: %q", subjects(w.east.mail))
	}
	if f := w.east.m.st.BeatOpen["east"]; f.Kind != beatSilent || f.Owed {
		t.Errorf("the standby holds its own host as %+v, want silent with nothing owed", f)
	}
}

// M1. An outage that ended before its mail could go is named in the next
// digest with the reason; a decoy touched again inside its window likewise.
func TestAMailThatNeverCouldGoIsNamedInTheDigest(t *testing.T) {
	w := newWorld(t)
	both(w)
	w.now = at(10, 0)
	w.start(w.west)
	w.start(w.east)
	refuse(w.east, true)
	w.on(at(10, 20), hostDown(w, w.west))
	w.on(at(10, 40), w.boot(w.west))
	w.run(at(10, 50), orders()[0])
	if r := strings.Join(w.east.m.st.Resolved, "\n"); !strings.Contains(r, "west: silent since") || !strings.Contains(r, "the mail at once for it never went (the relay refused it)") {
		t.Errorf("what the standby keeps for a digest: %q", r)
	}

	m, f, c := policyMailer(t, "", "")
	began := c.t
	touch := func(status string) {
		a := decoyAlert("web")
		a.Status, a.StartsAt = status, began
		_ = page(m, a)
	}
	step := func(d time.Duration) {
		for end := c.t.Add(d); c.t.Before(end); {
			c.t = c.t.Add(time.Minute)
			_ = m.PipelineSeen()
			_ = m.Tick()
		}
	}
	m.st.LastDigest = m.today()
	touch("firing")
	touch("resolved")
	step(10 * time.Minute)
	began = c.t
	touch("firing") // inside the hour: owed, not mailed
	step(10 * time.Minute)
	touch("firing") // Alertmanager again: said once
	if len(f.sent) != 1 {
		t.Fatalf("mails inside the window: %q", subjects(f))
	}
	if n := len(m.st.OwedPages); n != 1 {
		t.Fatalf("%d owed, want the second touch", n)
	}
	unchanged := 0
	for _, e := range m.Status(true).Outbox {
		if e.Outcome == "unchanged" {
			unchanged++
		}
	}
	if unchanged != 1 {
		t.Errorf("the wait is written down %d times, want once", unchanged)
	}
	touch("resolved")
	// The window is over: the second touch is mailed though its alert ended.
	step(41 * time.Minute)
	if got := subjects(f); len(got) != 2 || !strings.HasPrefix(got[1], "[page] ") || !strings.Contains(f.sent[1].Body, "Not mailed before: the last one for it was under 1h0m0s old") {
		t.Fatalf("after the window: %q", got)
	}
}

// L1. A host whose beats are refused at the door may be alive: the mail that
// says it is silent says so.
func TestASilenceNamesTheBeatsThatWereRefused(t *testing.T) {
	w := newWorld(t)
	both(w)
	w.east.skew = 20 * time.Minute
	w.start(w.west)
	w.start(w.east)
	w.run(at(9, 0), orders()[0])
	p := w.east.mails("page")
	if len(p) != 1 || !strings.Contains(p[0].Body, "The beats' listener here has refused") || !strings.Contains(p[0].Body, "west may be alive and its beats not taken (its clock,") {
		t.Fatalf("pages: %+v", p)
	}
	w2 := newWorld(t)
	both(w2)
	w2.start(w2.west)
	w2.start(w2.east)
	w2.on(at(8, 30), hostDown(w2, w2.west))
	w2.run(at(9, 0), orders()[0])
	if p := w2.east.mails("page"); len(p) != 1 || strings.Contains(p[0].Body, "has refused") {
		t.Fatalf("a host that is gone: %+v", p)
	}
}

// L8. A mailer that names no other while the other host's says it is a
// standby says so in its digest.
func TestAnUnnamedStandbyIsSaidInTheDigest(t *testing.T) {
	w := newWorld(t)
	w.west.peer = ""
	w.start(w.west)
	w.start(w.east)
	w.on(at(8, 30), func() { ticket(w.west, "overlay") })
	w.run(at(9, 5), orders()[0])
	if d := w.west.mails("ticket"); len(d) != 1 || !strings.Contains(d[0].Body, "Set ALERT_MAILER_PEER=east here") {
		t.Fatalf("west's digest: %+v", d)
	}
}

// M2. Its own warden's key is asked for by name: without it every beat of
// that warden is a 401.
func TestAMailerWithoutItsOwnWardensKeyDoesNotStart(t *testing.T) {
	h := newHostEnv(t)
	f, _ := h.beats(t, "west", "primary", "east")
	keys, err := filepath.Glob(filepath.Join(f.Trust, "warden-west*"))
	if err != nil || len(keys) != 1 {
		t.Fatalf("%v, %v", keys, err)
	}
	if err := os.Remove(keys[0]); err != nil {
		t.Fatal(err)
	}
	if cfg, code, _, errOut := h.load(t); cfg != nil || code != exitConfig || !strings.Contains(errOut, "Put warden-west.pub there") {
		t.Errorf("exit %d, %q", code, errOut)
	}
}

// beat.planned_max: a default, and bounds.
func TestLoadSettingsPlannedMax(t *testing.T) {
	for _, tc := range []struct {
		line string
		want time.Duration
	}{
		{"", 24 * time.Hour}, {"  planned_max: 14h", 14 * time.Hour}, {"  planned_max: 7d", 7 * 24 * time.Hour},
		{"  planned_max: 0s", 0}, {"  planned_max: 59m", 0}, {"  planned_max: 8d", 0}, {"  planned_max: often", 0},
	} {
		h := newHostEnv(t)
		h.policy(t, "", "beat:\n  silent_after: 10m\n"+tc.line+"\n")
		s, err := loadSettings(h.env["ALERT_MAILER_POLICY"])
		if (err == nil) != (tc.want != 0) || (err == nil && s.beatWindows().plannedMax != tc.want) || (err != nil && !strings.Contains(err.Error(), "beat.planned_max")) {
			t.Errorf("%q: %s, %v; want %s", tc.line, s.BeatPlannedMax, err, tc.want)
		}
	}
}

// A started mailer asks its Alertmanager what fires, so that a ticket whose
// alert ended unseen is closed; a standby has none to ask.
func TestAStartedMailerLooksAtAlertmanager(t *testing.T) {
	for _, role := range []string{expectations.RolePrimary, expectations.RoleStandby} {
		var asked atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			_, _ = w.Write([]byte("[]"))
		}))
		h := newHostEnv(t)
		h.beats(t, "east", role, "west")
		h.env["ALERT_MAILER_BEAT_ADDR"], h.env["ALERTMANAGER_URL"] = freeAddr(t), srv.URL
		cfg, code, _, errOut := h.load(t, "--addr", freeAddr(t))
		if cfg == nil {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		ctx, cancel := context.WithCancel(context.Background())
		a, err := newApp(ctx, cfg, h.get, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		a.lookEvery = 10 * time.Millisecond
		if err := a.start(ctx, h.get); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end) && asked.Load() == 0 && role == expectations.RolePrimary; {
			time.Sleep(5 * time.Millisecond)
		}
		if role == expectations.RoleStandby {
			time.Sleep(100 * time.Millisecond)
		}
		if got := asked.Load() > 0; got != (role == expectations.RolePrimary) {
			t.Errorf("a started %s asked its Alertmanager: %t", role, got)
		}
		cancel()
		a.ls.shutdown(time.Second)
		srv.Close()
	}
}

// startBeatApp is the whole mailer on west with its real beats' listener.
func startBeatApp(t *testing.T, env map[string]string) (*app, *hostEnv, *authtest.Fixture, *tls.Config, string) {
	t.Helper()
	h := newHostEnv(t)
	f, ca := h.beats(t, "west", "primary", "")
	addr := freeAddr(t)
	h.env["ALERT_MAILER_BEAT_ADDR"] = addr
	for k, v := range env {
		h.env[k] = v
	}
	cfg, code, _, errOut := h.load(t, "--addr", freeAddr(t))
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a, err := newApp(ctx, cfg, h.get, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ls.start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.ls.shutdown(time.Second) })
	return a, h, f, pqtls.ApplyStrict(&tls.Config{RootCAs: ca.CertPool(), Certificates: []tls.Certificate{wardenCert(t, ca)}, MinVersion: tls.VersionTLS13}), addr
}

// closedBy reports whether the other end closes c within d.
func closedBy(c net.Conn, d time.Duration) bool {
	_ = c.SetReadDeadline(time.Now().Add(d))
	_, err := c.Read(make([]byte, 1))
	var ne net.Error
	timedOut := errors.As(err, &ne) && ne.Timeout()
	return err != nil && !timedOut
}

// L7, L11. The bounds are on the listener the mailer serves, not only on the
// type: one address holds BEAT_MAX_CONNS_PER_SOURCE connections and the next
// is closed unread and counted; the whole holds BEAT_MAX_CONNS.
func TestTheBeatsListenerIsBounded(t *testing.T) {
	a, _, _, _, addr := startBeatApp(t, map[string]string{"BEAT_MAX_CONNS": "3", "BEAT_MAX_CONNS_PER_SOURCE": "2"})
	dial := func(from string) net.Conn {
		t.Helper()
		d := net.Dialer{Timeout: 20 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}
		c, err := d.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	first, second := dial("127.0.0.1"), dial("127.0.0.1")
	if closedBy(first, 100*time.Millisecond) || closedBy(second, 100*time.Millisecond) {
		t.Fatal("a connection inside the bound was closed")
	}
	if !closedBy(dial("127.0.0.1"), 20*time.Second) {
		t.Error("a third connection of one address is held: BEAT_MAX_CONNS_PER_SOURCE is not on the listener")
	}
	if n := a.m.beats.turnedAway.Value(); n != 1 {
		t.Errorf("%v connections counted as turned away, want 1", n)
	}
	// Another address still gets in, and fills the door.
	_ = dial("127.0.0.2")
	time.Sleep(100 * time.Millisecond)
	waits := dial("127.0.0.3")
	if _, err := waits.Write([]byte("GET / HTTP/1.1\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	// Plain text to a TLS listener is answered with an alert or a closed line,
	// so anything at all says that the connection was taken.
	taken := func(d time.Duration) bool {
		_ = waits.SetReadDeadline(time.Now().Add(d))
		n, err := waits.Read(make([]byte, 16))
		var ne net.Error
		timedOut := errors.As(err, &ne) && ne.Timeout()
		return n > 0 || (err != nil && !timedOut)
	}
	if taken(300 * time.Millisecond) {
		t.Error("a fourth connection is served while three are held: BEAT_MAX_CONNS is not on the listener")
	}
	_ = first.Close()
	if !taken(20 * time.Second) {
		t.Error("the connection that waited was not taken when one was closed")
	}
}

// L11. One beat is one connection: the listener keeps none open after its
// answer, or the bound above would be a flood's to hold.
func TestTheBeatsListenerKeepsNoConnection(t *testing.T) {
	_, _, _, conf, addr := startBeatApp(t, nil)
	c, err := tls.Dial("tcp", addr, conf)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, "POST /v1/beat/west HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := r.ReadByte(); !errors.Is(err, io.EOF) {
		t.Errorf("after its answer the listener keeps the connection: %v", err)
	}
}

// L11. A failed write of beats.json is /ready's "beats", through the wiring
// main makes; the next one that holds clears it.
func TestReadySaysTheBeatsAreNotWritten(t *testing.T) {
	a, _, _, _, _ := startBeatApp(t, nil)
	has := func() bool { return strings.Contains(strings.Join(a.ready.failed(), ","), readyBeats) }
	take := func(seq uint64) {
		t.Helper()
		a.m.beats.mu.Lock()
		a.m.beats.hosts["east"].LastSeen = time.Time{} // its turn has come
		a.m.beats.mu.Unlock()
		if _, reason := a.m.beats.take("east", bytes.NewReader(encode(t, beatOf("east", beatBootA, seq)))); reason != "" {
			t.Fatal(reason)
		}
	}
	take(1)
	if has() {
		t.Fatal("beats.json was written and /ready says it was not")
	}
	block := a.m.beats.file + ".tmp"
	if err := os.Mkdir(block, 0o700); err != nil {
		t.Fatal(err)
	}
	take(2)
	if !has() {
		t.Error("beats.json could not be written and /ready does not say so")
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	take(3)
	if has() {
		t.Error("beats.json is written again and /ready still says it is not")
	}
}

// L11. A canary key shown at the beats' door is seen there as at any other.
func TestTheCanaryIsKnownAtTheBeatsDoor(t *testing.T) {
	b, _, _, _ := beatHandlerForTest(t)
	key := "uhk_" + strings.Repeat("c4n4ry", 8)[:43] // a key is 43 characters after its prefix
	b.cfg.canary = filepath.Join(t.TempDir(), "canary")
	auditLog := filepath.Join(t.TempDir(), "audit.log")
	t.Setenv("AUTH_AUDIT_LOG", auditLog)
	if err := os.WriteFile(b.cfg.canary, []byte(fmt.Sprintf("%x\n", sha256.Sum256([]byte(key)))), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := b.handler(func() expectations.BeatAnswer { return expectations.BeatAnswer{} })
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&logged)
	defer func() { log.Logger = old }()
	req, _ := http.NewRequest(http.MethodPost, "https://x/v1/beat/west", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+key)
	req.RemoteAddr = "192.0.2.7:4000"
	rec := &nullWriter{h: http.Header{}}
	h.ServeHTTP(rec, req)
	audit, _ := os.ReadFile(auditLog)
	if rec.status/100 == 2 || !strings.Contains(strings.ToLower(string(audit)), "canary") {
		t.Errorf("status %d; the canary key shown at the beats' door left no word: %s%s", rec.status, logged.String(), audit)
	}
}

type nullWriter struct {
	h      http.Header
	status int
}

func (n *nullWriter) Header() http.Header         { return n.h }
func (n *nullWriter) Write(p []byte) (int, error) { return len(p), nil }
func (n *nullWriter) WriteHeader(code int)        { n.status = code }

// L6. A handshake that fails is counted, and at most one line a minute of
// them reaches the journal, short and on one line.
func TestFailedHandshakesDoNotFillTheJournal(t *testing.T) {
	var logged bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&logged)
	defer func() { log.Logger = old }()
	c := &clock{time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
	n := 0
	e := &errorLog{now: c.now, count: func() { n++ }, every: time.Minute}
	for range 500 {
		_, _ = e.Write([]byte("http: TLS handshake error from 192.0.2.7:1: " + strings.Repeat("x", 4000) + "\n"))
	}
	if n != 500 || strings.Count(logged.String(), "\n") != 1 || logged.Len() > 600 {
		t.Errorf("%d counted, %d lines, %d bytes; want 500, 1 and a short line", n, strings.Count(logged.String(), "\n"), logged.Len())
	}
	c.t = c.t.Add(time.Minute)
	_, _ = e.Write([]byte("again"))
	if !strings.Contains(logged.String(), `"not_written_since_last":499`) {
		t.Errorf("the next line does not say how many were not written: %s", logged.String())
	}
	// And it is what the server writes to.
	b, h, _, _ := beatHandlerForTest(t)
	b.cfg.certPEM, b.cfg.keyPEM = nil, nil
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "alert-mailer", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	b.cfg.certPEM, b.cfg.keyPEM = sc.CertPEM, sc.KeyPEM
	srv, err := b.server(h)
	if err != nil {
		t.Fatal(err)
	}
	srv.ErrorLog.Print("http: TLS handshake error")
	if got := b.serverErrors.Value(); got != 1 {
		t.Errorf("the server's own errors are counted %v times, want 1", got)
	}
}

// L4. A main loop that stopped fails /ready's tick, on /metrics as a time
// that ages, and one that runs again clears it; a certificate that ends
// while the mailer runs fails "certificate".
func TestReadySaysTheMainLoopStoppedAndTheCertificateEnded(t *testing.T) {
	c := &clock{time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
	m, err := NewMailer(Settings{Mode: "dry-run", MaxPerDay: 3, DigestH: 9, Loc: chicago}, nil, t.TempDir(), c.now)
	if err != nil {
		t.Fatal(err)
	}
	h := newHostEnv(t)
	m.ready = newReadyChecks([]string{readyTick, readyCert}, readyCert)
	p := &prober{ready: m.ready, stateDir: t.TempDir(), policyPath: h.env["ALERT_MAILER_POLICY"], now: c.now, lastTick: m.LastTick,
		tickStale: tickStaleTicks * tickInterval, certFrom: c.t.Add(-time.Hour), certUntil: c.t.Add(24 * time.Hour)}
	failed := func() string { p.local(); return strings.Join(m.ready.failed(), ",") }
	if got := failed(); got != "tick" {
		t.Fatalf("before the first tick: %q", got)
	}
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(5 * time.Minute)
	if got := failed(); got != "" {
		t.Fatalf("five minutes after a tick: %q", got)
	}
	c.t = c.t.Add(time.Second)
	if got := failed(); got != "tick" {
		t.Fatalf("the main loop stopped: %q, want tick", got)
	}
	reg := metrics.NewRegistry()
	registerMailerGauges(reg, m)
	if m.LastTick().Unix() != c.t.Add(-5*time.Minute-time.Second).Unix() {
		t.Errorf("last tick %s", m.LastTick())
	}
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if got := failed(); got != "" {
		t.Fatalf("the main loop runs again: %q", got)
	}
	c.t = c.t.Add(25 * time.Hour)
	_ = m.Tick()
	if got := failed(); got != "certificate" {
		t.Fatalf("the certificate ended: %q", got)
	}
}

// What is owed and since when the relay refuses are on /metrics.
func TestOwedAndRefusedAreSeries(t *testing.T) {
	m, f, c := policyMailer(t, "", "")
	reg := metrics.NewRegistry()
	registerMailerGauges(reg, m)
	show := func() string {
		rec := &bodyWriter{nullWriter: nullWriter{h: http.Header{}}}
		reg.Handler().ServeHTTP(rec, mustGet(t))
		return rec.b.String()
	}
	f.err = errors.New("relay refuses")
	_ = page(m, decoyAlert("web"))
	text := show()
	if !strings.Contains(text, "unheaded_alert_mailer_owed_pages 1") || regexp.MustCompile(`(?m)^unheaded_alert_mailer_relay_refused_since_timestamp_seconds 0$`).MatchString(text) {
		t.Errorf("a refused page is not on /metrics:\n%s", text)
	}
	f.err = nil
	c.t = c.t.Add(time.Minute)
	_ = m.Tick()
	text = show()
	if !strings.Contains(text, "unheaded_alert_mailer_owed_pages 0") || !strings.Contains(text, "unheaded_alert_mailer_relay_refused_since_timestamp_seconds 0") {
		t.Errorf("after the page went:\n%s", text)
	}
}

type bodyWriter struct {
	nullWriter
	b bytes.Buffer
}

func (w *bodyWriter) Write(p []byte) (int, error) { return w.b.Write(p) }

func mustGet(t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://x/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// L11. Every credential a setting of the unit names is one the same file
// loads: a unit without it starts and fails at its first mail.
func TestEveryCredentialAUnitNamesIsLoaded(t *testing.T) {
	named := regexp.MustCompile(`%d/([A-Za-z0-9._-]+)`)
	for _, file := range []string{"", "west.conf", "west-beats.conf", "east.conf"} {
		loaded := map[string]bool{}
		for _, v := range unitValues(readUnit(t, file), "LoadCredential") {
			name, path, _ := strings.Cut(v, ":")
			loaded[name] = strings.HasPrefix(path, "/etc/unheaded/")
		}
		used := 0
		for _, v := range unitValues(readUnit(t, file), "Environment") {
			// A private key by a credential is refused on a host whose credentials
			// lie on a tmpfs with ACLs: its copy shows 0440.
			if strings.Contains(v, "KEY_FILE=%d/") {
				t.Errorf("%q: %s: a private key goes by its path", file, v)
			}
			for _, n := range named.FindAllStringSubmatch(v, -1) {
				used++
				if !loaded[n[1]] {
					t.Errorf("%q: %s names a credential the file does not load", file, v)
				}
				delete(loaded, n[1])
			}
		}
		if used == 0 && (file == "" || file == "west.conf") {
			t.Errorf("%q names no credential: this test reads nothing", file)
		}
		for n := range loaded {
			t.Errorf("%q loads %s and no setting names it", file, n)
		}
	}
}

// L11. The overlay means what it is for: no mailer in the stack without its
// profile, Alertmanager not waiting for one, and the mailer's name at the
// gateway address for the two that use it.
func TestTheOverlayHandsTheMailerOver(t *testing.T) {
	raw, err := os.ReadFile("../../monitoring/compose.mailer-host.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]struct {
			Profiles   []string `yaml:"profiles"`
			ExtraHosts []string `yaml:"extra_hosts"`
			DependsOn  map[string]struct {
				Required *bool `yaml:"required"`
			} `yaml:"depends_on"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Services["alert-mailer"].Profiles) == 0 {
		t.Error("the compose mailer has no profile: both mailers would be wanted at once")
	}
	for _, s := range []string{"alertmanager", "prometheus"} {
		if !contains(doc.Services[s].ExtraHosts, "alert-mailer:host-gateway") {
			t.Errorf("%s does not find alert-mailer at the gateway address", s)
		}
	}
	if d, ok := doc.Services["alertmanager"].DependsOn["alert-mailer"]; !ok || d.Required == nil || *d.Required {
		t.Error("Alertmanager waits for a mailer the stack does not start")
	}
	// A rule the comments name is one that exists.
	rules, err := filepath.Glob("../../monitoring/prometheus/rules/*.yml")
	if err != nil || len(rules) == 0 {
		t.Fatalf("no rules: %v", err)
	}
	var all bytes.Buffer
	for _, f := range rules {
		b, _ := os.ReadFile(f)
		all.Write(b)
	}
	for _, n := range regexp.MustCompile(`\b[A-Z][a-z]+(?:[A-Z][a-z]+)+\b`).FindAllString(string(raw), -1) {
		if !bytes.Contains(all.Bytes(), []byte("alert: "+n+"\n")) {
			t.Errorf("the overlay names %s, and no rule is called that", n)
		}
	}
}

// The state on the disk holds what is owed across a restart.
func TestWhatIsOwedSurvivesARestart(t *testing.T) {
	m, f, c := policyMailer(t, "", "")
	_ = m.PipelineSeen()
	f.err = errors.New("relay refuses")
	_ = page(m, decoyAlert("web"))
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		t.Fatal(err)
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil || len(st.OwedPages) != 1 || st.RefusedSince.IsZero() {
		t.Fatalf("state.json: %d owed, refused since %s, %v", len(st.OwedPages), st.RefusedSince, err)
	}
	f.err = nil
	again, err := NewMailer(m.cfg, f, filepath.Dir(m.statePath), c.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := again.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 {
		t.Fatalf("%d mails after a restart, want the one that was owed", len(f.sent))
	}
}

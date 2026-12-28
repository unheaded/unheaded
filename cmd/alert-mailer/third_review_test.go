// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// The gaps the third review names (review-mailer-3.md, 2026-12-26); its
// simulation is alertmanager_log_test.go.

func TestTheDigestIsAtNoon(t *testing.T) {
	s, err := loadSettings("../../observability/alerting/policy.yaml")
	if err != nil || s.DigestH != 12 || s.DigestM != 0 || s.Loc.String() != "America/Chicago" {
		t.Errorf("digest at %02d:%02d %s, %v; want 12:00 America/Chicago (Stevie, 2026-12-26)", s.DigestH, s.DigestM, s.Loc, err)
	}
	for _, l := range []string{"host", "decoy", "service", "class", "bait", "method"} {
		if !contains(s.ImmediateKeyLabels, l) {
			t.Errorf("mailer.immediate_key_labels lacks %s: two kinds would share one name", l)
		}
	}
}

func TestATouchAfterTheEndIsNotOver(t *testing.T) {
	x := newStory(t)
	x.f.err = errors.New("relay refuses")
	x.touch(onDay(25, 10, 5), "web")
	x.to(onDay(25, 10, 20))
	_ = x.fires("web")
	x.f.err = nil
	x.to(onDay(25, 10, 21))
	if m := x.wantTold("web", onDay(25, 10, 5), 17*time.Minute); strings.Contains(m.Subject+m.Body, "has ended") || !strings.Contains(m.Subject, ": firing") {
		t.Errorf("it fires again and the page says it is over:\n%s\n%s", m.Subject, m.Body)
	}
}

func TestADigestThatNamesAnOwedPageHasToldIt(t *testing.T) {
	x := newStory(t)
	x.touch(onDay(25, 11, 30), "web")
	x.touch(onDay(25, 11, 50), "web") // owed: inside its key's hour
	x.m.st.LastDigest = ""
	x.to(onDay(25, 14, 0))
	digests, pages := 0, 0
	for i, m := range x.f.sent {
		if strings.HasPrefix(m.Subject, "[digest]") {
			digests++
			if !strings.Contains(m.Body, "Fired Dec 25 11:50 CST, has ended") {
				t.Errorf("the digest at %s does not name the second touch:\n%s", x.at[i].Format("15:04"), m.Body)
			}
		} else {
			pages++
		}
	}
	if digests != 1 || pages != 1 {
		t.Errorf("%q: want one page and the digest that tells the rest", subjects(x.f))
	}
}

func TestAMailNobodyAnswersForIsNotSentEveryMinute(t *testing.T) {
	x := newStory(t)
	_ = x.m.PipelineSeen()
	x.f.err = errUnconfirmed
	sends := 0
	x.m.count = func(_, o string) {
		if o == "unconfirmed" {
			sends++
		}
	}
	for range 55 { // twenty minutes of silence, and thirty-five after
		x.c.t = x.c.t.Add(time.Minute)
		_ = x.m.Tick()
	}
	if sends != unansweredMax {
		t.Errorf("the pipeline's mail was handed over %d times in half an hour, want %d", sends, unansweredMax)
	}
	w := newWorld(t)
	both(w)
	w.east.mail.err = errUnconfirmed
	w.start(w.west)
	w.start(w.east)
	w.on(at(9, 0), hostDown(w, w.west))
	w.run(at(9, 50), orders()[0])
	if n := w.east.outbox("unconfirmed"); n != unansweredMax {
		t.Errorf("a beat's mail was handed over %d times in 40 minutes, want %d", n, unansweredMax)
	}
	// One more mail that waits on the other host is news, and does not wait
	// for the tries of the one before.
	w = newWorld(t)
	both(w)
	refuse(w.west, true)
	w.east.mail.err = errUnconfirmed
	w.start(w.west)
	w.start(w.east)
	w.intrude(w.west, at(10, 0), "bastion")
	w.intrude(w.west, at(10, 20), "router")
	w.run(at(10, 40), orders()[0])
	if n := w.east.outbox("unconfirmed"); n != 2*unansweredMax {
		t.Errorf("two touches: handed over %d times, want %d", n, 2*unansweredMax)
	}
}

func TestAQuietTickDoesNotMendARelay(t *testing.T) {
	m, f, c, _ := newTest(t, "send", 6)
	_ = page(m, alert("firing", "wotan", "fast"))
	f.err = errUnconfirmed
	c.t = c.t.Add(13 * time.Hour)
	_ = page(m, alert("firing", "wotan", "fast")) // the reminder: not owed when it is lost
	m.st.LastDigest = m.today()
	for range 3 {
		c.t = c.t.Add(time.Minute)
		_ = m.Tick()
	}
	if a := m.beatAnswer(); a.Path.State != expectations.PathNoRelay {
		t.Errorf("nobody answered for the last mail and the warden is told %+v", a.Path)
	}
}

func TestARefusedHourlyMailDoesNotCostTheHour(t *testing.T) {
	x := newStory(t)
	x.m.rollDay()
	x.m.st.Sent, x.m.st.ImmediateOverCap = x.m.cfg.MaxPerDay, x.m.cfg.ImmediatePastCap
	x.f.err = errors.New("relay refuses")
	_ = x.fires("web")
	x.f.err = nil
	x.to(onDay(25, 10, 2))
	x.wantTold("web", onDay(25, 10, 0), 2*time.Minute)
}

func TestAnEarlierBootsStackIsNotThisOnes(t *testing.T) {
	x := newStory(t)
	x.c.t = onDay(26, 8, 0)
	x.m.started, x.m.st.PipelineLast = x.c.t, x.c.t.Add(-9*time.Hour)
	x.m.st.StackSeen = x.c.t.Add(-20 * time.Hour)
	x.m.cfg.BootEventsFile = filepath.Join(t.TempDir(), "boots.jsonl")
	writeBoot(t, x.m.cfg.BootEventsFile, 1, x.c.t.Add(-time.Minute), "clean")
	for range 90 {
		x.c.t = x.c.t.Add(time.Minute)
		_ = x.m.Tick()
	}
	if len(x.f.sent) != 0 {
		t.Errorf("nobody has started the stack since this boot: %q", subjects(x.f))
	}
}

func TestANewBootsGoodbyeIsItsOwn(t *testing.T) {
	b, _, _, c := beatHandlerForTest(t)
	bye := func(boot string) {
		t.Helper()
		v := beatOf("east", boot, 1)
		v.Leaving = true
		if _, r := b.take("east", strings.NewReader(string(encode(t, v)))); r != "" {
			t.Fatal(r)
		}
	}
	bye(beatBootA)
	c.t = c.t.Add(20 * time.Hour)
	bye(beatBootB) // up again and down again, with no other beat between
	c.t = c.t.Add(10 * time.Hour)
	if got := b.of("east", c.t).State; got != beatAway {
		t.Errorf("ten hours after the second boot's goodbye: %s, want away", got)
	}
}

func TestStillDownIsSaidOnce(t *testing.T) {
	x := newStory(t)
	x.m.st.LastDigest = ""
	x.m.st.StillDown = []string{"west: alert path down"}
	x.to(onDay(27, 12, 5))
	n := 0
	for _, m := range x.f.sent {
		n += strings.Count(m.Body, "west: alert path down")
	}
	if n != 1 {
		t.Errorf("said in %d digests, want 1: %q", n, subjects(x.f))
	}
}

func TestTheReasonAPageWaitedIsItsOwn(t *testing.T) {
	x := newStory(t)
	x.touch(onDay(25, 10, 5), "web")
	x.touch(onDay(25, 10, 10), "web") // inside its hour
	x.m.st.Sent, x.m.st.ImmediateOverCap, x.m.st.ImmediateHourly = x.m.cfg.MaxPerDay, x.m.cfg.ImmediatePastCap, x.c.t
	x.touch(onDay(25, 10, 15), "db") // held by the caps
	why := map[string]string{}
	for _, o := range x.m.st.OwedPages {
		why[o.Alert.Labels["decoy"]] = o.Why
	}
	if why["web"] != "window" || why["db"] != "capped" {
		t.Errorf("why each waits: %v", why)
	}
}

func TestAReminderWaitsForTheCapsAndIsNotCounted(t *testing.T) {
	m, f, c, _ := newTest(t, "send", 6)
	_ = page(m, alert("firing", "wotan", "fast"))
	c.t = c.t.Add(13 * time.Hour)
	m.rollDay()
	m.st.Sent = 6
	for range 4 {
		_ = page(m, alert("firing", "wotan", "fast"))
	}
	if len(f.sent) != 1 || m.st.Held != 0 {
		t.Errorf("%q, %d counted as held", subjects(f), m.st.Held)
	}
	m.st.Sent = 5
	_ = page(m, alert("firing", "wotan", "fast"))
	if got := subjects(f); len(got) != 2 || !strings.HasPrefix(got[1], "[still burning]") {
		t.Errorf("with room again: %q", got)
	}
}

func TestAStopWritesTheState(t *testing.T) {
	x := newStory(t)
	x.m.st.Resolved = append(x.m.st.Resolved, "not written yet")
	x.m.settle()
	x.restart(x.m.cfg, filepath.Dir(x.m.statePath))
	if len(x.m.st.Resolved) != 1 {
		t.Error("the stop did not write the state")
	}
}

// L4. The subject of a flood names every kind of alert once.
func TestAFloodsSubjectNamesEveryKind(t *testing.T) {
	x := newStory(t)
	x.m.cfg.Immediate["CanaryKeyUsed"] = true
	key := x.alert("firing", "", x.c.t)
	key.Labels = map[string]string{"alertname": "CanaryKeyUsed", "host": "west", "service": "kanban-app"}
	key.Fingerprint = "canary"
	as := []Alert{key}
	for i := range 6 {
		as = append(as, x.alert("firing", fmt.Sprintf("d%d", i), x.c.t.Add(time.Duration(i+1)*time.Second)))
	}
	if err := x.m.Page(Webhook{Alerts: as}); err != nil {
		t.Fatal(err)
	}
	if s := x.f.sent[0].Subject; !strings.Contains(s, "decoy=d5} and 6 more places touched (CanaryKeyUsed too)") {
		t.Errorf("%q", s)
	}
}

// L3. What Alertmanager cut from a hand-over is said; the generated receiver
// asks for no cut.
func TestAlertsThatWereCutAreSaid(t *testing.T) {
	x := newStory(t)
	x.m.st.LastDigest = ""
	// Handed over again and again, the last time with nothing in it that goes
	// at once.
	for _, a := range []Alert{x.alert("firing", "web", x.c.t), x.alert("firing", "web", x.c.t), promoted("firing", "HostDown")} {
		if err := x.m.Page(Webhook{Alerts: []Alert{a}, Truncated: 20}); err != nil {
			t.Fatal(err)
		}
	}
	x.to(onDay(25, 12, 1))
	if last := x.f.sent[len(x.f.sent)-1]; strings.Count(last.Body, "Alertmanager cut pages: 20 left out") != 1 {
		t.Errorf("%q does not say once that twenty were cut:\n%s", last.Subject, last.Body)
	}
	y := newStory(t)
	y.m.st.LastDigest = ""
	if err := y.m.Page(Webhook{Alerts: []Alert{promoted("firing", "HostDown")}, Truncated: 7}); err != nil {
		t.Fatal(err)
	}
	y.to(onDay(25, 12, 1))
	if last := y.f.sent[len(y.f.sent)-1]; !strings.Contains(last.Body, "Alertmanager cut pages: 7 left out") {
		t.Errorf("a hand-over with no intrusion in it was cut, and %q does not say so:\n%s", last.Subject, last.Body)
	}
}

// The record of what was told does not grow for ever, and outlives
// Alertmanager's own log.
func TestWhatWasToldIsForgottenAfterAWeek(t *testing.T) {
	x := newStory(t)
	began := onDay(25, 10, 5)
	x.touch(began, "web")
	x.touch(onDay(30, 10, 0), "router") // another mail in between tidies the record
	x.to(onDay(31, 10, 0))              // six days: Alertmanager may still say that it ended
	n := len(x.f.sent)
	_ = x.m.Page(Webhook{Alerts: []Alert{x.alert("resolved", "web", began)}})
	if len(x.f.sent) != n {
		t.Errorf("an end already told of was mailed: %q", x.f.sent[n].Subject)
	}
	x.c.t = onDay(30, 10, 5).Add(8 * 24 * time.Hour)
	_ = x.fires("db")
	if len(x.m.st.Told) != 1 {
		t.Errorf("%d records nine days on, want the new one", len(x.m.st.Told))
	}
}

// L1. A clock that ran ahead when the last hourly mail went, and was set back.
func TestAClockThatRanAheadHoldsNoMail(t *testing.T) {
	x := newStory(t)
	x.m.rollDay()
	x.m.st.Sent, x.m.st.ImmediateOverCap, x.m.st.ImmediateHourly = x.m.cfg.MaxPerDay, x.m.cfg.ImmediatePastCap, x.c.t.Add(18*time.Hour)
	_ = x.fires("web")
	x.wantTold("web", onDay(25, 10, 0), 0)
}

// L2. Any mail the relay accepts ends the waits after unanswered ones.
func TestAnAnswerEndsTheWaits(t *testing.T) {
	x := newStory(t)
	later := x.c.t.Add(4 * time.Hour)
	x.m.st.PipelineTries.Next = later
	x.m.st.BeatOpen = map[string]beatFinding{"west": {Tries: tries{N: 3, Next: later}}}
	x.m.st.OwedPages = map[string]owedPage{"k": {Tries: tries{N: 3, Next: later}}}
	if _, err := x.m.deliver(Message{Urgency: "ticket", Subject: "s", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	now := x.c.t
	if !x.m.st.PipelineTries.may(now) || !x.m.st.BeatOpen["west"].Tries.may(now) || !x.m.st.OwedPages["k"].Tries.may(now) {
		t.Error("a mail was accepted and something still waits for the relay")
	}
}

// A new touch of a place whose last page nobody answered for does not wait
// for those tries.
func TestANewTouchIsTriedAtOnce(t *testing.T) {
	x := newStory(t)
	x.f.err = errUnconfirmed
	x.touch(onDay(25, 10, 5), "web")
	x.to(onDay(25, 13, 0))
	x.f.err = nil
	x.touch(onDay(25, 13, 10), "web")
	x.wantTold("web", onDay(25, 13, 10), time.Minute)
}

// An intrusion that is not in a hand-over has not ended: another group's end
// is no all-clear for it, by mail or in the digest.
func TestAHandOverOfAnotherGroupEndsNothing(t *testing.T) {
	x := newStory(t)
	_ = x.fires("web")
	_ = x.fires("db")
	n := len(x.f.sent)
	if err := x.m.Page(Webhook{Alerts: []Alert{x.alert("resolved", "db", x.live["db"])}}); err != nil {
		t.Fatal(err)
	}
	if len(x.f.sent) != n {
		t.Errorf("mailed: %q", x.f.sent[n].Subject)
	}
	if got := x.m.knownFiring(); len(got) != 1 || !strings.Contains(got[0], "web") {
		t.Errorf("known to fire: %q, want web alone", got)
	}
}

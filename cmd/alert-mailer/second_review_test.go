// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// What the second review of Phase 5 found (review-mailer-2.md, 2026-12-26),
// each on the repository's own policy and with alerts that end two minutes
// after the touch, as the rules make them.

// story is a mailer on the repository's policy, a clock and an Alertmanager
// with one group: what fires in it, each with when it began.
type story struct {
	t    *testing.T
	m    *Mailer
	f    *fakeSender
	c    *clock
	live map[string]time.Time
	at   []time.Time // when each mail of f.sent went
}

func newStory(t *testing.T) *story {
	t.Helper()
	cfg, err := loadSettings("../../observability/alerting/policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// These stories count mails: no digest but the one something is in.
	cfg.DailyLine, cfg.Canary = lineWhenOpen, ""
	x := &story{t: t, f: &fakeSender{}, c: &clock{time.Date(2026, 12, 25, 10, 0, 0, 0, chicago)}, live: map[string]time.Time{}}
	x.restart(cfg, t.TempDir())
	x.m.st.LastDigest = x.m.today()
	return x
}

func (x *story) restart(cfg Settings, dir string) {
	x.t.Helper()
	m, err := NewMailer(cfg, x.f, dir, x.c.now)
	if err != nil {
		x.t.Fatal(err)
	}
	m.noSync = true
	x.m = m
}

// knownFiring is the page keys a person was told of and that still fire.
func (m *Mailer) knownFiring() []string {
	var out []string
	for _, t := range m.st.Told {
		if t.Fires && !contains(out, t.Key) {
			out = append(out, t.Key)
		}
	}
	sort.Strings(out)
	return out
}

func (x *story) note() {
	for len(x.at) < len(x.f.sent) {
		x.at = append(x.at, x.c.t)
	}
}

func onDay(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, chicago)
}

// to runs the mailer minute by minute, with its stack in order.
func (x *story) to(end time.Time) {
	for x.c.t.Before(end) {
		x.c.t = x.c.t.Add(time.Minute)
		_ = x.m.PipelineSeen()
		_ = x.m.Tick()
		x.note()
	}
}

func (x *story) alert(status, key string, began time.Time) Alert {
	a := decoyAlert(key)
	a.Status, a.StartsAt = status, began
	return a
}

// tell hands over the one group: what fires and what has just ended.
func (x *story) tell(ended ...string) error {
	var as []Alert
	for k, began := range x.live {
		as = append(as, x.alert("firing", k, began))
	}
	for _, k := range ended {
		as = append(as, x.alert("resolved", k, x.c.t.Add(-3*time.Minute)))
	}
	if len(as) == 0 {
		return nil
	}
	err := x.m.Page(Webhook{Version: "4", Alerts: as})
	x.note()
	return err
}

func (x *story) fires(key string) error { x.live[key] = x.c.t; return x.tell() }
func (x *story) ends(key string) error  { delete(x.live, key); return x.tell(key) }

// touch is a touch as the rules make it: an alert of two minutes.
func (x *story) touch(when time.Time, key string) {
	x.t.Helper()
	x.to(when)
	_ = x.fires(key)
	x.to(when.Add(3 * time.Minute))
	_ = x.ends(key)
}

// told is when the first page at or after from went that names key.
func (x *story) told(key string, from time.Time) (when time.Time, m Message) {
	for i, m := range x.f.sent {
		if m.Urgency == "page" && !strings.HasPrefix(m.Subject, "[resolved]") && !x.at[i].Before(from) && strings.Contains(m.Subject+m.Body, "decoy "+key+" touched") {
			return x.at[i], m
		}
	}
	return time.Time{}, Message{}
}

func (x *story) wantTold(key string, touched time.Time, within time.Duration) Message {
	x.t.Helper()
	when, m := x.told(key, touched)
	if when.IsZero() || when.Sub(touched) > within {
		x.t.Fatalf("%s touched %s: told %s, want within %s\n%q", key, touched.Format("Jan 2 15:04"), when.Format("Jan 2 15:04"), within, subjects(x.f))
	}
	return m
}

// H1, the reviewer's four.
func TestTheEndOfATouchIsADigestLine(t *testing.T) {
	x := newStory(t)
	x.touch(onDay(25, 10, 5), "web")
	x.touch(onDay(25, 10, 20), "bastion")
	if len(x.f.sent) != 2 {
		t.Errorf("two touches and their ends: %q, want two mails", subjects(x.f))
	}
	if len(x.m.knownFiring()) != 0 {
		t.Errorf("nothing fires and %q is still told as firing", x.m.knownFiring())
	}
	if r := strings.Join(x.m.st.Resolved, "\n"); !strings.Contains(r, "bastion") {
		t.Errorf("the end is in no digest: %q", r)
	}
	x.touch(onDay(25, 12, 0), "bastion")
	x.wantTold("bastion", onDay(25, 12, 0), time.Minute)
}

func TestATouchAfterANightWithoutAnAllClear(t *testing.T) {
	x := newStory(t)
	x.to(onDay(25, 22, 58))
	_ = x.fires("web")
	x.live = map[string]time.Time{}
	x.c.t = onDay(26, 8, 30) // off for the night; the stack is up again
	x.restart(x.m.cfg, filepath.Dir(x.m.statePath))
	for range 13 {
		x.to(x.c.t.Add(reconcileEvery))
		_ = x.m.Reconcile(map[string]bool{})
	}
	if len(x.m.knownFiring()) != 0 {
		t.Errorf("Alertmanager has had no such alert for an hour and %q is told as firing", x.m.knownFiring())
	}
	x.touch(onDay(26, 9, 45), "web")
	x.wantTold("web", onDay(26, 9, 45), time.Minute)
}

func TestATouchAfterAnEndTheRelayWasDownFor(t *testing.T) {
	x := newStory(t)
	x.to(onDay(25, 12, 0))
	_ = x.fires("bastion")
	x.f.err = errors.New("relay refuses")
	x.to(onDay(25, 12, 3))
	if err := x.ends("bastion"); err != nil || len(x.f.sent) != 1 {
		t.Errorf("the end of an intrusion is no mail: %v, %q", err, subjects(x.f))
	}
	x.touch(onDay(25, 13, 10), "bastion")
	if a := x.m.beatAnswer(); a.Path.State != expectations.PathNoRelay || a.Path.Owed != 1 {
		t.Fatalf("touched again with a relay that refuses: %+v, want no-relay and one owed", a.Path)
	}
	x.to(onDay(25, 13, 30))
	x.f.err = nil
	x.to(onDay(25, 13, 31))
	x.wantTold("bastion", onDay(25, 13, 10), 21*time.Minute)
}

func TestANameThatEndedIsNotKeptByTheRetry(t *testing.T) {
	x := newStory(t)
	_ = x.fires("web")
	delete(x.live, "web")
	x.f.err = errors.New("relay refuses")
	x.live["db"] = x.c.t
	_ = x.tell("web") // db refused, web over in the same notification
	x.f.err = nil
	x.to(onDay(25, 10, 2)) // db goes by the mailer's own try
	if got := strings.Join(x.m.knownFiring(), ","); strings.Contains(got, "web") || !strings.Contains(got, "db") {
		t.Errorf("told as firing: %q, want db and not web", got)
	}
	// And the other way round: what was told and still fires stays told when
	// the mailer's own try tells of another (the reviewer's N04).
	y := newStory(t)
	_ = y.fires("web")
	y.f.err = errors.New("relay refuses")
	_ = y.fires("db")
	y.f.err = nil
	y.to(onDay(25, 10, 2))
	if got := strings.Join(y.m.knownFiring(), ","); !strings.Contains(got, "web") || !strings.Contains(got, "db") {
		t.Errorf("told as firing after the mailer's own try: %q, want both", got)
	}
	n := len(y.f.sent)
	y.c.t = y.c.t.Add(5 * time.Minute)
	_ = y.tell()
	if len(y.f.sent) != n {
		t.Errorf("said again: %q", subjects(y.f))
	}
}

// A touch that began just before a mail about another place went, and was
// handed over just after it, was in no mail: it is news.
func TestATouchInTheSecondsBeforeAnotherMailIsNews(t *testing.T) {
	x := newStory(t)
	x.touch(onDay(25, 10, 5), "web")
	x.to(onDay(25, 13, 0))
	x.live["web"] = x.c.t // began 13:00:00, waits for its group
	x.c.t = x.c.t.Add(5 * time.Second)
	held := x.live["web"]
	delete(x.live, "web")
	_ = x.fires("bastion")
	x.live["web"] = held
	x.c.t = x.c.t.Add(10 * time.Second)
	_ = x.tell()
	x.wantTold("web", onDay(25, 13, 0), time.Minute)
}

// H2. The alert is over in two minutes; the page is owed until it has gone.
func TestAnOwedPageOutlivesItsAlert(t *testing.T) {
	x := newStory(t)
	x.to(onDay(25, 10, 4))
	x.f.err = errors.New("relay refuses")
	x.touch(onDay(25, 10, 5), "web")
	x.to(onDay(25, 10, 14))
	if n := x.m.Gauges().OwedAtOnce; n != 1 {
		t.Fatalf("%d owed six minutes after the alert ended, want 1", n)
	}
	x.f.err = nil
	x.to(onDay(25, 10, 16))
	m := x.wantTold("web", onDay(25, 10, 5), 10*time.Minute)
	if !strings.Contains(m.Subject, "fired 10:05, has ended") || !strings.Contains(m.Body, "Fired Dec 25 10:05 CST, has ended") {
		t.Errorf("the page does not say that it is over:\n%s\n%s", m.Subject, m.Body)
	}
	n := len(x.f.sent)
	x.to(onDay(26, 12, 5))
	if len(x.f.sent) != n {
		t.Errorf("told twice: %q", subjects(x.f))
	}
}

// Touched again while it is owed: one page, which says how often.
func TestAnOwedPageCountsItsTouches(t *testing.T) {
	x := newStory(t)
	x.f.err = errors.New("relay refuses")
	x.touch(onDay(25, 10, 5), "web")
	x.touch(onDay(25, 10, 20), "web")
	x.touch(onDay(25, 10, 40), "web")
	x.to(onDay(25, 11, 0))
	since := x.m.st.OwedPages
	for _, o := range since {
		if !o.First.Equal(onDay(25, 10, 5)) || !o.Since.Equal(onDay(25, 10, 5)) || o.Touches != 3 {
			t.Errorf("owed since %s, first %s, %d touches; want 10:05 twice and 3", o.Since, o.First, o.Touches)
		}
	}
	x.f.err = nil
	x.to(onDay(25, 11, 2))
	if m := x.wantTold("web", onDay(25, 10, 5), time.Hour); !strings.Contains(m.Body, "3 times") {
		t.Errorf("the page does not say that it was touched three times:\n%s", m.Body)
	}
}

// The numbers. Twelve false touches in an hour and a true one behind them:
// the hour's cap, the allowance, then one mail an hour that names every place
// touched since the last. Nobody waits for the morning.
func TestATrueTouchBehindAFloodIsTold(t *testing.T) {
	x := newStory(t)
	for i := range 12 {
		x.touch(onDay(25, 11, 4*i), fmt.Sprintf("false%02d", i))
	}
	x.touch(onDay(25, 11, 50), "true-one")
	x.touch(onDay(25, 13, 30), "second-true-one")
	x.to(onDay(26, 12, 5))
	for i := range 12 {
		x.wantTold(fmt.Sprintf("false%02d", i), onDay(25, 11, 4*i), 61*time.Minute)
	}
	x.wantTold("true-one", onDay(25, 11, 50), 61*time.Minute)
	x.wantTold("second-true-one", onDay(25, 13, 30), time.Minute)
	pages := 0
	named := false
	for i, m := range x.f.sent {
		if m.Urgency == "page" && x.at[i].Before(onDay(26, 0, 0)) {
			pages++
			named = named || strings.Contains(m.Subject, "more places touched")
		}
	}
	if limit := x.m.cfg.MaxPerDay + x.m.cfg.ImmediatePastCap + 3; pages > limit {
		t.Errorf("%d pages on the day, want %d at most: %q", pages, limit, subjects(x.f))
	}
	if !named {
		t.Errorf("no mail names the places the bound held: %q", subjects(x.f))
	}
	if n := len(x.m.st.OwedPages); n != 0 {
		t.Errorf("%d still owed the next morning", n)
	}
}

// The same with nothing of the caps left: the hourly mail alone, at once.
func TestTheHourlyMailIsAtOnceWhenNoneWentInTheHour(t *testing.T) {
	x := newStory(t)
	x.m.rollDay()
	x.m.st.Sent, x.m.st.ImmediateOverCap = x.m.cfg.MaxPerDay, x.m.cfg.ImmediatePastCap
	x.touch(onDay(25, 14, 0), "web")
	x.wantTold("web", onDay(25, 14, 0), 0)
	x.touch(onDay(25, 14, 10), "db")
	x.touch(onDay(25, 14, 30), "router")
	x.to(onDay(25, 14, 59))
	if when, _ := x.told("db", onDay(25, 14, 10)); !when.IsZero() {
		t.Fatalf("a second mail inside the hour: %q", subjects(x.f))
	}
	x.to(onDay(25, 15, 1))
	x.wantTold("db", onDay(25, 14, 10), 51*time.Minute)
	x.wantTold("router", onDay(25, 14, 30), 31*time.Minute)
	if len(x.f.sent) != 2 {
		t.Errorf("%q, want the two hourly mails", subjects(x.f))
	}
}

// The allowance is a day's: fresh at midnight (N16). An ordinary page has
// none of it (N15), and its last mail says that it is the last (L7).
func TestTheAllowanceIsFreshAtMidnight(t *testing.T) {
	x := newStory(t)
	x.m.rollDay()
	x.m.st.Sent = x.m.cfg.MaxPerDay
	for i := range x.m.cfg.ImmediatePastCap {
		x.touch(onDay(25, 14, 4*i), fmt.Sprintf("d%d", i))
	}
	if x.m.st.ImmediateOverCap != x.m.cfg.ImmediatePastCap {
		t.Fatalf("%d of the allowance used", x.m.st.ImmediateOverCap)
	}
	last := x.f.sent[len(x.f.sent)-1]
	if !strings.Contains(last.Body, "the last one past the cap") || strings.Contains(x.f.sent[0].Body, "the last one past the cap") {
		t.Errorf("only the last mail of the allowance should say so:\n%s", last.Body)
	}
	x.to(onDay(26, 0, 1))
	x.m.publish()
	if x.m.st.ImmediateOverCap != 0 {
		t.Fatalf("the allowance is not fresh after midnight: %d used", x.m.st.ImmediateOverCap)
	}
	y := newStory(t)
	y.m.cfg.Delivery = "immediate"
	y.m.rollDay()
	y.m.st.Sent = y.m.cfg.MaxPerDay
	if err := page(y.m, alert("firing", "wotan", "fast")); err != nil || len(y.f.sent) != 0 || y.m.st.ImmediateOverCap != 0 {
		t.Errorf("an SLO's page went by the intrusions' allowance: %q, %d used, %v", subjects(y.f), y.m.st.ImmediateOverCap, err)
	}
}

// M1. What is owed is on the disk before the send: a process that ends
// inside it, before the relay took anything, sends at its next start.
func TestAMailTheProcessDiedInIsOwed(t *testing.T) {
	x := newStory(t)
	_ = x.m.PipelineSeen()
	x.m.send = diesFirst{}
	func() { defer func() { _ = recover() }(); _ = x.fires("web") }()
	x.live = map[string]time.Time{}
	x.restart(x.m.cfg, filepath.Dir(x.m.statePath))
	if n := x.m.Gauges().OwedAtOnce; n != 1 {
		t.Fatalf("next start: %d owed, want the page", n)
	}
	x.to(onDay(25, 10, 2))
	x.wantTold("web", onDay(25, 10, 0), 2*time.Minute)

	// The pipeline's mail.
	y := newStory(t)
	_ = y.m.PipelineSeen()
	y.m.send = diesFirst{}
	func() {
		defer func() { _ = recover() }()
		for range 30 {
			y.c.t = y.c.t.Add(time.Minute)
			_ = y.m.Tick()
		}
	}()
	y.restart(y.m.cfg, filepath.Dir(y.m.statePath))
	y.c.t = y.c.t.Add(time.Minute)
	_ = y.m.Tick()
	if got := subjects(y.f); len(got) != 1 || got[0] != "[page] alert pipeline silent" {
		t.Fatalf("next start: %q, want the mail the process died in", got)
	}

	// A beat's mail.
	w := newWorld(t)
	both(w)
	w.start(w.west)
	w.start(w.east)
	w.on(at(9, 0), hostDown(w, w.west))
	w.on(at(9, 5), func() { w.east.m.send = diesFirst{} })
	func() { defer func() { _ = recover() }(); w.run(at(9, 30), orders()[0]) }()
	if len(w.east.mail.sent) != 0 {
		t.Fatal("the process did not die")
	}
	w.stop(w.east)
	w.events = map[time.Time][]func(){}
	w.start(w.east)
	if f := w.east.m.st.BeatOpen["west"]; !f.Owed {
		t.Errorf("next start: the finding is %+v, want it owed", f)
	}
}

// diesFirst is a send the process does not outlive, before the relay took
// anything.
type diesFirst struct{}

func (diesFirst) Send(Message) error { panic("the process ended inside the send") }

// A process told to stop starts no further mail; what was owed stays owed,
// and it waits for the one in flight.
func TestAStoppingMailerStartsNoMail(t *testing.T) {
	x := newStory(t)
	x.m.stop()
	if err := x.fires("web"); err == nil || len(x.f.sent) != 0 {
		t.Fatalf("a stopping mailer: %v, %q", err, subjects(x.f))
	}
	if x.m.st.Sent != 0 || x.m.Gauges().OwedAtOnce != 1 || x.m.beatAnswer().Path.State == expectations.PathNoRelay {
		t.Errorf("counted %d, owed %d, %+v: want 0, 1 and no word of a relay that refuses", x.m.st.Sent, x.m.Gauges().OwedAtOnce, x.m.beatAnswer().Path)
	}
	x.restart(x.m.cfg, filepath.Dir(x.m.statePath))
	x.to(onDay(25, 10, 1))
	x.wantTold("web", onDay(25, 10, 0), time.Minute)

	slow := &slowSender{started: make(chan struct{}), release: make(chan struct{})}
	x.m.send = slow
	go func() { _ = page(x.m, decoyAlert("db")) }()
	<-slow.started
	done := make(chan struct{})
	go func() { x.m.settle(); close(done) }()
	select {
	case <-done:
		t.Fatal("the mailer did not wait for the mail in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(slow.release)
	<-done
}

type slowSender struct{ started, release chan struct{} }

func (s *slowSender) Send(Message) error { close(s.started); <-s.release; return nil }

// The unit gives a stop longer than the longest send takes.
func TestTheUnitWaitsForAMailInFlight(t *testing.T) {
	h := newHostEnv(t)
	cfg, code, _, errOut := h.load(t)
	if cfg == nil {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	v := unitValues(readUnit(t, ""), "TimeoutStopSec")
	d, err := time.ParseDuration(strings.Join(v, ""))
	if err != nil || d < longestSend(cfg.sender.timeout)+10*time.Second {
		t.Errorf("TimeoutStopSec=%v (%v), and a send may take %s", v, err, longestSend(cfg.sender.timeout))
	}
}

// M2. A relay that takes every mail and answers none is a broken relay.
func TestARelayThatNeverAnswersIsSaidAsBroken(t *testing.T) {
	x := newStory(t)
	x.m.ready = newReadyChecks([]string{readySend, readyAnswer}, readySend, readyAnswer)
	x.f.err = errUnconfirmed // nothing arrives
	x.touch(onDay(25, 10, 1), "web")
	x.to(onDay(25, 10, 5))
	a := x.m.beatAnswer()
	if a.Path.State != expectations.PathRelaySilent || a.Path.Owed != 1 || a.Path.Since == 0 {
		t.Fatalf("after two unanswered mails the warden is told %+v", a.Path)
	}
	if got := strings.Join(x.m.ready.failed(), ","); got != "answer,send" {
		t.Errorf("/ready names %q, want answer and send", got)
	}
	// Not once a minute: an hour later, then twice as long each time.
	x.to(onDay(25, 18, 0))
	tried := 0
	for _, e := range x.m.st.Outbox {
		if e.Outcome == "unconfirmed" {
			tried += max(1, e.Times)
		}
	}
	if tried < 4 || tried > 6 {
		t.Errorf("%d tries in eight hours, want two at once and then ever rarer", tried)
	}
	x.f.err = nil
	x.to(onDay(26, 8, 0))
	x.wantTold("web", onDay(25, 10, 1), 22*time.Hour)
	if got := strings.Join(x.m.ready.failed(), ","); got != "" {
		t.Errorf("a mail was accepted and /ready still names %q", got)
	}
}

// And the standby says so at once, and writes the digest on every second
// day of it: never two on one day.
func TestTheStandbySpeaksForARelayThatNeverAnswers(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	both(w)
	w.west.mail.err = errUnconfirmed
	w.start(w.west)
	w.start(w.east)
	w.on(at(8, 30), func() { ticket(w.west, "overlay") })
	in := w.intrude(w.west, at(10, 1), "bastion")
	w.run(at(24*6, 0), orders()[0])
	if in.told.IsZero() || in.told.Sub(in.fired) > 5*time.Minute {
		t.Errorf("the touch was told %s", in.told)
	}
	if n := len(w.east.mails("ticket")); n < 2 || n > 3 {
		t.Errorf("%d digests from the standby in six days of a lost relay, want every second day: %q", n, subjects(w.east.mail))
	}
	p := w.east.mails("page")
	if len(p) == 0 || !strings.Contains(p[0].Body, "takes its mail and does not answer") {
		t.Errorf("the standby's mail does not say what is wrong: %+v", p)
	}
}

// M3. The planned night excuses the time until the stack is started.
func TestAStackStartedAndBrokenIsMailedAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name       string
		alertStack bool // Alertmanager's project runs, and not only the main stack
		some       int  // of ten containers of the main stack, how many run
		mailed     bool
	}{
		{"the alert stack is started and does not reach the mailer", true, 0, true},
		{"the main stack is started and the alert stack is not", false, 10, true},
		{"what starts by itself at boot is no started stack", false, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newStory(t)
			x.c.t = onDay(26, 8, 0)
			x.m.started, x.m.st.PipelineLast = x.c.t, x.c.t.Add(-9*time.Hour)
			dir := t.TempDir()
			x.m.cfg.BootEventsFile, x.m.cfg.HostStateFile = filepath.Join(dir, "boots.jsonl"), filepath.Join(dir, "host_state.prom")
			x.m.cfg.HostStateUID = uint32(os.Getuid())
			writeBoot(t, x.m.cfg.BootEventsFile, 1, onDay(25, 7, 0), "unclean") // an older boot is not the one asked about (N20)
			writeBoot(t, x.m.cfg.BootEventsFile, 2, x.c.t.Add(-time.Minute), "clean")
			up := onDay(26, 8, 30)
			for x.c.t.Before(onDay(26, 20, 0)) {
				x.c.t = x.c.t.Add(time.Minute)
				writeHostState(t, x.m.cfg.HostStateFile, x.c.t, up, tc.alertStack, tc.some)
				_ = x.m.Tick()
				x.note()
			}
			var pages []time.Time
			for i, m := range x.f.sent {
				if m.Urgency == "page" {
					pages = append(pages, x.at[i])
				}
			}
			switch {
			case !tc.mailed && len(pages) != 0:
				t.Fatalf("mailed at once: %q", subjects(x.f))
			case tc.mailed && (len(pages) != 1 || pages[0].Before(up.Add(20*time.Minute)) || pages[0].After(up.Add(23*time.Minute))):
				t.Fatalf("pages at %v, want one, a window after 08:30: %q", pages, subjects(x.f))
			}
		})
	}
	// No receipt ever is no planned night (N21).
	x := newStory(t)
	x.m.st.PipelineLast = time.Time{}
	x.m.cfg.BootEventsFile = filepath.Join(t.TempDir(), "boots.jsonl")
	writeBoot(t, x.m.cfg.BootEventsFile, 1, x.c.t.Add(-time.Minute), "clean")
	for range 25 {
		x.c.t = x.c.t.Add(time.Minute)
		_ = x.m.Tick()
	}
	if len(x.f.sent) != 1 {
		t.Errorf("no receipt since this mailer is on the host: %q, want the mail at once", subjects(x.f))
	}
}

// writeHostState is host_state.prom at now: a main stack of ten containers of
// which some run since up, and Alertmanager's project when asked for.
func writeHostState(t *testing.T, path string, now, up time.Time, alertStack bool, some int) {
	t.Helper()
	var b strings.Builder
	line := func(name, project string, runs bool) {
		r := 0
		if runs && !now.Before(up) {
			r = 1
			fmt.Fprintf(&b, "unheaded_container_started_timestamp_seconds{name=%q} %d\n", name, up.Unix())
		}
		fmt.Fprintf(&b, "unheaded_container_running{name=%q,project=%q,service=%q} %d\n", name, project, name, r)
	}
	for i := range 10 {
		line(fmt.Sprintf("svc%d", i), "unheaded-dev", i < some)
	}
	line("alertmanager", "monitoring", alertStack)
	line("alert-mailer", "monitoring", true) // itself is no sign
	fmt.Fprintf(&b, "unheaded_host_state_last_run_timestamp_seconds %d\nunheaded_host_state_docker_ok 1\n", now.Unix())
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Reconcile and what is owed: the alert is gone from Alertmanager, the page
// still goes.
func TestReconcileLeavesAnOwedPage(t *testing.T) {
	x := newStory(t)
	x.f.err = errors.New("relay refuses")
	_ = x.fires("web")
	x.live = map[string]time.Time{}
	for range 13 {
		x.to(x.c.t.Add(reconcileEvery))
		_ = x.m.Reconcile(map[string]bool{})
	}
	if n := x.m.Gauges().OwedAtOnce; n != 1 || len(x.m.st.Resolved) != 0 {
		t.Fatalf("%d owed, resolved %q", n, x.m.st.Resolved)
	}
	x.f.err = nil
	x.to(x.c.t.Add(time.Minute))
	if m := x.wantTold("web", onDay(25, 10, 0), 70*time.Minute); !strings.Contains(m.Subject, "has ended") {
		t.Errorf("Alertmanager no longer has it and the page says %q", m.Subject)
	}
}

// The lows.

func TestAMailAboutTheOldIsNotSaidToBeOwed(t *testing.T) { // L2
	x := newStory(t)
	_ = x.fires("web")
	x.f.err = errors.New("relay refuses")
	_ = x.fires("db")
	if n := len(x.m.st.OwedPages); n != 1 {
		t.Errorf("%d owed, want db alone: web was mailed", n)
	}
	_ = x.ends("web")
	if r := strings.Join(x.m.st.Resolved, "\n"); strings.Contains(r, "never") {
		t.Errorf("web was mailed, and the digest will say %q", r)
	}
}

func TestAPipelineMailTheCapsHeldIsOwed(t *testing.T) { // L3
	x := newStory(t)
	_ = x.m.PipelineSeen()
	x.m.rollDay()
	x.m.st.Sent, x.m.st.PipelineOverCap = x.m.cfg.MaxPerDay, pipelineOverCapPerDay
	for x.c.t.Before(onDay(25, 23, 59)) {
		x.c.t = x.c.t.Add(time.Minute)
		_ = x.m.Tick()
	}
	if len(x.f.sent) != 0 || x.m.Gauges().OwedAtOnce != 1 || x.m.Status(false).HeldToday != 1 {
		t.Fatalf("%q, %d owed, %d held: want it owed and counted once", subjects(x.f), x.m.Gauges().OwedAtOnce, x.m.Status(false).HeldToday)
	}
	for range 3 {
		x.c.t = x.c.t.Add(time.Minute)
		_ = x.m.Tick()
	}
	if got := subjects(x.f); len(got) != 1 || got[0] != "[page] alert pipeline silent" {
		t.Fatalf("past midnight: %q", got)
	}
	// Back again: nothing is owed for it, and one line says so once (N18).
	for range 4 {
		x.c.t = x.c.t.Add(5 * time.Minute)
		_ = x.m.PipelineSeen()
	}
	if n := len(x.m.st.Resolved); n != 1 || x.m.Gauges().OwedAtOnce != 0 {
		t.Errorf("%d lines, %d owed after four receipts: %q", n, x.m.Gauges().OwedAtOnce, x.m.st.Resolved)
	}
	// And back while it is owed.
	y := newStory(t)
	_ = y.m.PipelineSeen()
	y.f.err = errors.New("relay refuses")
	for range 25 {
		y.c.t = y.c.t.Add(time.Minute)
		_ = y.m.Tick()
	}
	for range 4 {
		y.c.t = y.c.t.Add(5 * time.Minute)
		_ = y.m.PipelineSeen()
	}
	if n := len(y.m.st.Resolved); n != 1 || y.m.Gauges().OwedAtOnce != 0 || !strings.Contains(y.m.st.Resolved[0], "never sent") {
		t.Errorf("%d lines, %d owed: %q", n, y.m.Gauges().OwedAtOnce, y.m.st.Resolved)
	}
}

func TestAGoodbyeIsCountedFromTheFirst(t *testing.T) { // L4
	b, _, _, c := beatHandlerForTest(t)
	seq := uint64(0)
	bye := func(path string) {
		t.Helper()
		seq++
		v := beatOf("east", beatBootA, seq)
		v.Leaving, v.Path.State = true, path
		if _, r := b.take("east", strings.NewReader(string(encode(t, v)))); r != "" {
			t.Fatal(r)
		}
	}
	// One goodbye every 23 hours: away for a day, then silent.
	bye(expectations.PathUnknown)
	c.t = c.t.Add(23 * time.Hour)
	bye(expectations.PathUnknown)
	c.t = c.t.Add(2 * time.Hour)
	if got := b.of("east", c.t).State; got != beatSilent {
		t.Errorf("25 hours after the first goodbye: %s, want silent", got)
	}
	// A host that beats on with its goodbye is up: its path is judged.
	b2, _, _, c2 := beatHandlerForTest(t)
	b, c, seq = b2, c2, 0
	for range 7 {
		bye(expectations.PathNoAnswer)
		c.t = c.t.Add(2 * time.Minute)
	}
	if got := b.of("east", c.t).State; got != beatPathDown {
		t.Errorf("a quarter of an hour of goodbyes: %s, want its path judged", got)
	}
}

func TestAShutDownHostsLostPathIsNotResolved(t *testing.T) { // L5
	w := newWorld(t)
	both(w)
	w.west.pipeline = 20 * time.Minute
	w.start(w.west)
	w.start(w.east)
	w.stack(w.west, at(8, 0), at(10, 0))
	w.on(at(8, 30), func() { ticket(w.west, "overlay"); ticket(w.west, "well") })
	w.on(at(23, 0), w.shutdown(w.west))
	w.on(at(34, 0), w.boot(w.west))
	w.run(at(42, 0), orders()[0])
	d := w.east.mails("ticket")
	if len(d) != 1 {
		t.Fatalf("the standby's digests: %q", subjects(w.east.mail))
	}
	if strings.Contains(d[0].Body, "Resolved since") || !strings.Contains(d[0].Body, "and was still down when") {
		t.Errorf("the lost path is told as resolved:\n%s", d[0].Body)
	}
	if !strings.Contains(d[0].Body, "west's mailer holds 2 alerts open") {
		t.Errorf("the digest does not say how many alerts west holds:\n%s", d[0].Body)
	}
}

func TestAnOwedPageThatLeftTheListIsNotOwedForEver(t *testing.T) { // L6
	x := newStory(t)
	x.f.err = errors.New("relay refuses")
	_ = x.fires("web")
	x.f.err = nil
	x.m.cfg.Immediate = map[string]bool{}
	_ = x.tell()
	x.to(onDay(25, 10, 30))
	if n := x.m.Gauges().OwedAtOnce; n != 0 || x.m.beatAnswer().Path.Owed != 0 {
		t.Errorf("%d owed, %+v", n, x.m.beatAnswer().Path)
	}
	if n := x.m.Status(false).OpenTickets; n != 1 {
		t.Errorf("%d open, want it kept for the digest", n)
	}
	if len(x.f.sent) != 0 {
		t.Errorf("an alert that is no longer on the list was mailed at once: %q", subjects(x.f))
	}
}

func TestARefusedMailIsOneEntryAnOutage(t *testing.T) { // L10
	x := newStory(t)
	x.m.record(Message{Urgency: "page", Subject: "an earlier held one"}, "capped")
	x.f.err = errors.New("relay refuses")
	counted := 0
	x.m.count = func(_, o string) {
		if o == "failed" {
			counted++
		}
	}
	_ = x.fires("web")
	x.to(onDay(25, 12, 0))
	var failed []OutboxEntry
	first := false
	for _, e := range x.m.Status(true).Outbox {
		first = first || e.Subject == "an earlier held one"
		if e.Outcome == "failed" {
			failed = append(failed, e)
		}
	}
	if len(failed) != 1 || failed[0].Times < 100 || !first {
		t.Errorf("%d entries for two hours of refusal, the earlier one kept: %t; %+v", len(failed), first, failed)
	}
	if counted < 100 {
		t.Errorf("the refusals are counted %d times on the series, want each", counted)
	}
}

func TestPolicyKeysNobodyReadsAreSaid(t *testing.T) { // L1, L9
	h := newHostEnv(t)
	h.policy(t, "", "beat:\n  plannedmax: 1h\n")
	cfg, code, _, errOut := h.load(t)
	if cfg == nil {
		t.Fatalf("a key nobody reads stopped the mailer (exit %d): an older mailer under a newer policy sends nothing: %s", code, errOut)
	}
	var out, errBuf strings.Builder
	if code := run([]string{"--check-config"}, h.get, &out, &errBuf); code != exitConfig || !strings.Contains(errBuf.String(), "plannedmax") {
		t.Errorf("--check-config: exit %d, %q", code, errBuf.String())
	}
	if _, err := loadSettings("../../observability/alerting/policy.yaml"); err != nil {
		t.Fatal(err)
	}
	for block, want := range map[string]string{
		"beat:\n  silent_after: 12h\n  planned_max: 1h\n": "beat.planned_max",
		"beat:\n  planned_max: 2w\n":                      "beat.planned_max",
	} {
		h.policy(t, "", block)
		if _, err := loadSettings(h.env["ALERT_MAILER_POLICY"]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", block, err)
		}
	}
	h.policy(t, "", "beat:\n  planned_max: 1w\n")
	if s, err := loadSettings(h.env["ALERT_MAILER_POLICY"]); err != nil || s.BeatPlannedMax != 7*24*time.Hour {
		t.Errorf("1w, which the generator takes: %s, %v", s.BeatPlannedMax, err)
	}
	h.policy(t, "  immediate_past_cap: 2.5", "")
	if _, err := loadSettings(h.env["ALERT_MAILER_POLICY"]); err == nil {
		t.Error("immediate_past_cap: 2.5 was taken")
	}
}

// The reviewer's faults that no test saw.

func TestASecondIntrusionAfterTheFirstWentIsSaid(t *testing.T) { // N31, N32
	w := newWorld(t)
	both(w)
	w.start(w.west)
	w.start(w.east)
	w.on(at(9, 59), func() { refuse(w.west, true) })
	w.on(at(10, 10), func() { refuse(w.west, false) })
	w.on(at(10, 14), func() { refuse(w.west, true) })
	a := w.intrude(w.west, at(10, 0), "bastion")
	b := w.intrude(w.west, at(10, 15), "router") // one owed again, inside the window of east's first mail
	w.run(at(12, 0), orders()[0])
	for _, in := range []*intrusion{a, b} {
		if in.told.IsZero() || in.told.Sub(in.fired) > 5*time.Minute {
			t.Errorf("%s touched %s, told %s", in.name, in.fired.Format("15:04"), in.told.Format("15:04"))
		}
	}
}

func TestAMailThatIsNoLongerOwedDoesNotHideTheNext(t *testing.T) { // N32
	w := newWorld(t)
	both(w)
	w.west.pipeline = 20 * time.Minute
	w.start(w.west)
	w.start(w.east)
	w.stack(w.west, at(8, 0), at(10, 0))
	w.on(at(10, 0), func() { refuse(w.west, true) }) // for good: the pipeline's mail waits there, and east says so
	w.stack(w.west, at(11, 0), at(14, 0))            // back: nothing waits, and the relay still refuses
	in := w.intrude(w.west, at(12, 0), "bastion")
	w.run(at(13, 0), orders()[0])
	if in.told.IsZero() || in.told.Sub(in.fired) > 5*time.Minute || len(w.east.mails("page")) != 2 {
		t.Errorf("the touch after a mail that was owed and is not any more: told %s, %q", in.told.Format("15:04"), subjects(w.east.mail))
	}
}

func TestTheRelayIsNotSaidToRefuseAfterAMailItTook(t *testing.T) { // N06
	x := newStory(t)
	ticketAlert := alert("firing", "overlay", "slow")
	_ = x.m.Ticket(Webhook{Alerts: []Alert{ticketAlert}}) // something is open, so the tick's own rule cannot clear it
	x.f.err = errors.New("relay refuses")
	_ = x.fires("web")
	x.f.err = nil
	x.to(onDay(25, 10, 1))
	if a := x.m.beatAnswer(); a.Path.State != expectations.PathOK {
		t.Errorf("a mail was accepted and the warden is told %+v", a.Path)
	}
}

func TestAFailedMailDoesNotStopTheDigestsRules(t *testing.T) { // N10
	w := newWorld(t)
	both(w)
	refuse(w.west, true)
	w.start(w.west)
	w.start(w.east)
	w.on(at(8, 30), func() { ticket(w.west, "overlay") })
	in := w.intrude(w.west, at(8, 40), "bastion")
	w.run(at(12, 0), orders()[0])
	if in.told.IsZero() || w.west.outbox("yielded") != 1 || len(w.east.mails("ticket")) != 1 {
		t.Errorf("a page the relay refuses all morning: yielded %d, the standby's digests %q", w.west.outbox("yielded"), subjects(w.east.mail))
	}
}

func TestTriesAreOneMailsOwn(t *testing.T) { // N11, N13
	x := newStory(t)
	x.f.err = errUnconfirmed
	_ = x.fires("web")
	x.c.t = x.c.t.Add(20 * time.Second)
	_ = x.fires("db") // its first
	x.f.err = nil
	x.to(onDay(25, 10, 2))
	x.wantTold("db", onDay(25, 10, 0), 2*time.Minute)

	y := newStory(t)
	y.m.st.LastDigest = ""
	_ = y.m.Ticket(Webhook{Alerts: []Alert{alert("firing", "overlay", "slow")}})
	y.f.err = errUnconfirmed
	y.to(onDay(25, 12, 5))
	if a := y.m.beatAnswer(); a.Path.State != expectations.PathNoRelay || a.Path.Owed != 0 {
		t.Errorf("a digest nobody answered for: %+v, want the relay not said to be in order", a.Path)
	}
}

func TestAHeldMailWhoseWriteFailsIsStillHeld(t *testing.T) { // N44
	m, f, _, _ := newTest(t, "send", 1)
	m.rollDay()
	m.st.Sent = 1
	_ = blockState(t, m)
	if o, err := m.deliver(Message{Urgency: "ticket", Subject: "s", Body: "b"}); err != nil || !held(o) || len(f.sent) != 0 {
		t.Errorf("%q, %v", o, err)
	}
}

func TestSmallBoundsOfTheBeats(t *testing.T) {
	// N27: a certificate that is not valid yet.
	h := newHostEnv(t)
	h.beats(t, "west", "primary", "east")
	notYet(t, h)
	if cfg, code, _, errOut := h.load(t); cfg != nil || code != exitConfig || !strings.Contains(errOut, "not valid before") {
		t.Errorf("a certificate of tomorrow: exit %d, %q", code, errOut)
	}
	// N29: "refused since" ahead of this mailer's clock.
	b, _, _, c := beatHandlerForTest(t)
	v := beatOf("east", beatBootA, 1)
	v.Path = expectations.AlertPath{State: expectations.PathNoRelay, Role: expectations.RolePrimary, Since: c.t.Add(time.Hour).Unix()}
	if _, r := b.take("east", strings.NewReader(string(encode(t, v)))); r != refFuture {
		t.Errorf("a refusal that begins in an hour: %q, want %s", r, refFuture)
	}
	// N30: refusals from before the silence are not its explanation.
	b.noteRefusal(refAuth)
	c.t = c.t.Add(time.Hour)
	if n, _ := b.refusedSince(c.t.Add(-time.Minute)); n != 0 {
		t.Errorf("%d refusals since a minute ago, want none", n)
	}
	// N45: the wait for the primary's word is inside the day too.
	bc := &beatConfig{interval: 2 * time.Minute, skew: 5 * time.Minute}
	s := Settings{DigestH: 23, DigestM: 0, StandbyDelay: 30 * time.Minute, BeatSilentAfter: 40 * time.Minute}
	if err := bc.checkWindows(s, "east"); err == nil {
		t.Error("23:00, 30m and 40m end past midnight and were taken")
	}
	// N33: under delivery: immediate a primary with a standby leaves its own
	// host's silence to the standby.
	m := &Mailer{cfg: Settings{Delivery: "immediate", BeatImmediate: true}, role: roleConfig{role: expectations.RolePrimary, host: "west", peer: "east"}}
	if atOnce, _ := m.beatAtOnce(beatView{Host: "west", State: beatSilent}); atOnce {
		t.Error("the primary mails its own host's silence too")
	}
	if atOnce, _ := m.beatAtOnce(beatView{Host: "east", State: beatSilent}); !atOnce {
		t.Error("under delivery: immediate the other host's silence is a page")
	}
}

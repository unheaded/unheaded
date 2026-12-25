// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
	"unheaded/pkg/metrics"
)

// Two mailers, one digest a day (S-MONITOR-MONITORS Step 121, D15), with a
// clock the test owns. The world below is two hosts, each with a mailer and
// a warden, and the link between them. A warden beats as Phase 6's will:
// every two minutes one beat to its own host's mailer, whose answer it
// carries in its next beat, and the same beat to the other host's mailer
// while the link holds.

var day1 = time.Date(2026, 12, 25, 0, 0, 0, 0, chicago)

func at(hour, minute int) time.Time {
	return day1.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

// side is one host.
type side struct {
	host, role, peer string
	skew             time.Duration // this host's clock ahead of the world's
	immediate        bool
	silentAfter      time.Duration // beat.silent_after; 10m when unset
	dir              string

	m     *Mailer // nil: the mailer does not run
	beats *Beats
	mail  *fakeSender

	wardenUp bool
	wordless bool // the warden beats and never carries what its mailer told it
	seq      uint64
	asked    bool // the warden has posted to its own mailer at least once
	answered bool // and the last post was answered
	last     expectations.BeatAnswer
}

type world struct {
	t          *testing.T
	now        time.Time
	west, east *side
	link       bool
	events     map[time.Time][]func()
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, now: at(8, 0), link: true, events: map[time.Time][]func(){}}
	w.west = &side{host: "west", role: expectations.RolePrimary, peer: "east", dir: t.TempDir(), mail: &fakeSender{}, wardenUp: true}
	w.east = &side{host: "east", role: expectations.RoleStandby, peer: "west", dir: t.TempDir(), mail: &fakeSender{}, wardenUp: true}
	return w
}

func (w *world) other(s *side) *side {
	if s == w.west {
		return w.east
	}
	return w.west
}

// start runs the mailer of a side from now on, with the state it left.
func (w *world) start(s *side) {
	w.t.Helper()
	clk := func() time.Time { return w.now.Add(s.skew) }
	if s.silentAfter == 0 {
		s.silentAfter = 10 * time.Minute
	}
	cfg := Settings{Mode: "send", Delivery: "digest", MaxPerDay: 6, MaxPerHour: 6, Reminder: 12 * time.Hour, DigestH: 9, Loc: chicago,
		BeatSilentAfter: s.silentAfter, StandbyDelay: 30 * time.Minute, BeatImmediate: s.immediate, ImmediateKeyWindow: time.Hour}
	m, err := NewMailer(cfg, s.mail, s.dir, clk)
	if err != nil {
		w.t.Fatal(err)
	}
	s.m = m
	m.role = roleConfig{role: s.role, host: s.host, peer: s.peer}
	s.beats = newBeats(&beatConfig{hosts: map[string]string{"west": "warden-west", "east": "warden-east"}, order: []string{"east", "west"}, self: s.host,
		skew: 5 * time.Minute, minInterval: 10 * time.Second, interval: 2 * time.Minute, maxConns: 16}, cfg.BeatSilentAfter, s.dir, clk)
	m.beats = s.beats
}

func (w *world) stop(s *side) { s.m, s.beats = nil, nil }

func (w *world) on(when time.Time, f func()) { w.events[when] = append(w.events[when], f) }

// beat is one cycle of a side's warden.
func (w *world) beat(s *side) {
	w.t.Helper()
	if !s.wardenUp {
		return
	}
	s.seq++
	b := expectations.Beat{Host: s.host, BootID: beatBootA, Sequence: s.seq, Checked: 100, Path: expectations.AlertPath{State: expectations.PathUnknown}}
	if s.asked && !s.wordless {
		// What its mailer last told it; when the mailer gave no answer the
		// warden says so and keeps the role and the day it last heard.
		b.Path, b.DigestDay = s.last.Path, s.last.DigestDay
		if !s.answered {
			b.Path.State, b.Path.LastReceipt = expectations.PathNoAnswer, 0
		}
	}
	raw, err := b.Encode()
	if err != nil {
		w.t.Fatal(err)
	}
	s.asked, s.answered = true, false
	if s.m != nil {
		if status, reason := s.beats.take(s.host, strings.NewReader(string(raw))); reason != "" {
			w.t.Fatalf("%s's own mailer refused its warden: %d %s", s.host, status, reason)
		}
		s.last, s.answered = s.m.beatAnswer(), true
	}
	if o := w.other(s); w.link && o.m != nil {
		if status, reason := o.beats.take(s.host, strings.NewReader(string(raw))); reason != "" {
			w.t.Fatalf("%s's mailer refused %s's warden: %d %s", o.host, s.host, status, reason)
		}
	}
}

// The four things that happen in a minute, in every order they can.
const (
	actTickWest = iota
	actTickEast
	actBeatWest
	actBeatEast
)

func orders() [][]int {
	var out [][]int
	var rec func(done, rest []int)
	rec = func(done, rest []int) {
		if len(rest) == 0 {
			out = append(out, append([]int(nil), done...))
			return
		}
		for i := range rest {
			next := append(append([]int(nil), rest[:i]...), rest[i+1:]...)
			rec(append(done, rest[i]), next)
		}
	}
	rec(nil, []int{actTickWest, actTickEast, actBeatWest, actBeatEast})
	return out
}

// run moves the world a minute at a time until end. Each minute the events
// of that minute happen first, then the mailers tick and the wardens beat
// (every second minute) in the given order.
func (w *world) run(end time.Time, order []int) {
	w.t.Helper()
	for ; !w.now.After(end); w.now = w.now.Add(time.Minute) {
		for _, f := range w.events[w.now] {
			f()
		}
		for _, act := range order {
			switch act {
			case actTickWest:
				if w.west.m != nil {
					_ = w.west.m.Tick() // a relay that refuses is an event of the scenario
				}
			case actTickEast:
				if w.east.m != nil {
					_ = w.east.m.Tick()
				}
			case actBeatWest:
				if w.now.Minute()%2 == 0 {
					w.beat(w.west)
				}
			case actBeatEast:
				if w.now.Minute()%2 == 1 {
					w.beat(w.east)
				}
			}
		}
	}
}

// mails is a side's mails of one urgency.
func (s *side) mails(urgency string) []Message {
	s.mail.mu.Lock()
	defer s.mail.mu.Unlock()
	var out []Message
	for _, m := range s.mail.sent {
		if m.Urgency == urgency {
			out = append(out, m)
		}
	}
	return out
}

func (s *side) outbox(outcome string) (n int) {
	if s.m == nil {
		return 0
	}
	for _, e := range s.m.Status(true).Outbox {
		if e.Outcome == outcome {
			n++
		}
	}
	return n
}

func ticket(s *side, name string) {
	a := alert("firing", name, "slow")
	a.Labels["urgency"] = "ticket"
	if err := s.m.Ticket(Webhook{Version: "4", Alerts: []Alert{a}}); err != nil {
		panic(err)
	}
}

// refuse makes a side's relay refuse every mail, or take them again.
func refuse(s *side, on bool) {
	s.mail.mu.Lock()
	defer s.mail.mu.Unlock()
	s.mail.err = nil
	if on {
		s.mail.err = errors.New("relay refuses")
	}
}

// One digest between the two mailers, whatever happens to one of them, in
// both orders of start and every order of what happens within a minute.
func TestOneDigestADayBetweenTwoMailers(t *testing.T) {
	type want struct {
		west, east int    // digests on the day
		eastSays   string // in the standby's digest, when it sends one
		yielded    int    // the primary's outbox
		held       int    // the standby's outbox
		eastPages  int
	}
	scenarios := []struct {
		name  string
		setup func(w *world)
		want  want
	}{
		{"all in order, a ticket open on the primary", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		}, want{west: 1}},
		{"a quiet day: nothing to say, and the standby does not read that as a failure", func(w *world) {}, want{}},
		{"the primary's relay refuses until ten past: it sends inside its own time", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
			w.on(at(9, 10), func() { refuse(w.west, false) })
		}, want{west: 1}},
		{"the primary's relay refuses until twenty past: the day is the standby's, and the primary does not send after it", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
			w.on(at(9, 20), func() { refuse(w.west, false) })
		}, want{east: 1, eastSays: "west has not sent today's", yielded: 1}},
		{"the primary's relay refuses all day", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		}, want{east: 1, eastSays: "from the standby mailer on east", yielded: 1}},
		{"the primary's mailer stops before the digest, its warden beats on", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(8, 50), func() { w.stop(w.west) })
		}, want{east: 1, eastSays: "west's mailer does not answer its own warden"}},
		{"the primary sends, then its mailer stops and its warden forgets what it was told: the day stays dealt with", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(9, 10), func() {
				w.stop(w.west)
				w.west.last, w.west.asked, w.west.answered = expectations.BeatAnswer{}, false, false
			})
		}, want{west: 1}},
		{"the primary's warden stops inside the primary's time, then the primary sends: a beat from before the standby's time is no word", func(w *world) {
			// A long silence window, so that the last beat still counts as
			// beating when the standby's time begins.
			w.east.silentAfter = 45 * time.Minute
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
			w.on(at(9, 10), func() { w.west.wardenUp = false })
			w.on(at(9, 12), func() { refuse(w.west, false) })
		}, want{west: 1, held: 1}},
		{"the primary's warden beats and never carries its mailer's word, and the primary's relay refuses: a word that does not come is no word", func(w *world) {
			w.west.wordless = true
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		}, want{yielded: 1, held: 1}},
		{"the primary's whole host stops before the digest: the standby cannot tell, and holds", func(w *world) {
			w.on(at(8, 50), func() { w.stop(w.west); w.west.wardenUp = false })
		}, want{held: 1}},
		{"the same, and an alert path gone is mailed at once: one page, no digest", func(w *world) {
			w.east.immediate = true
			w.on(at(8, 50), func() { w.stop(w.west); w.west.wardenUp = false })
		}, want{held: 1, eastPages: 1}},
		{"a split from before the digest, both alive: each sees the other silent, the primary sends, the standby holds", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(8, 40), func() { w.link = false })
		}, want{west: 1, held: 1}},
		{"the same split, mended in the afternoon: the standby learns the primary sent", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(8, 40), func() { w.link = false })
			w.on(at(14, 0), func() { w.link = true })
		}, want{west: 1, held: 1}},
		{"a split that is mended before the standby's time", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(8, 40), func() { w.link = false })
			w.on(at(9, 10), func() { w.link = true })
		}, want{west: 1}},
		{"a split in which the primary's relay refuses too: nobody can tell, nobody doubles", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
			w.on(at(8, 40), func() { w.link = false })
			w.on(at(12, 0), func() { refuse(w.west, false) })
		}, want{yielded: 1, held: 1}},
		{"the standby's clock four minutes ahead", func(w *world) {
			w.east.skew = 4 * time.Minute
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
			w.on(at(9, 13), func() { refuse(w.west, false) })
		}, want{west: 1}},
		{"the standby's clock four minutes behind, the primary's relay down", func(w *world) {
			w.east.skew = -4 * time.Minute
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		}, want{east: 1, yielded: 1}},
		{"both set standby: neither takes an alert; the host whose name sorts first says so, once a day", func(w *world) {
			w.west.role, w.east.role = expectations.RoleStandby, expectations.RoleStandby
		}, want{east: 1, eastSays: "Both mailers are set standby (ALERT_MAILER_ROLE on east and on west)"}},
		{"the standby is restarted at ten, after the primary sent", func(w *world) {
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(9, 40), func() { w.stop(w.east) })
			w.on(at(10, 0), func() { w.start(w.east) })
		}, want{west: 1}},
		{"the primary is restarted at ten on a quiet day: no day is given up for nothing", func(w *world) {
			w.on(at(8, 50), func() { w.stop(w.west) })
			w.on(at(10, 0), func() { w.start(w.west) })
		}, want{east: 1, eastSays: "does not answer its own warden"}},
	}
	for _, sc := range scenarios {
		for _, first := range []string{"west", "east"} {
			for i, order := range orders() {
				// Which host starts first matters in the first five minutes
				// only: every order for one, a sample of them for the other.
				if first == "east" && i%7 != 0 {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s starts first/order %d", sc.name, first, i), func(t *testing.T) {
					t.Parallel() // each world is its own: clock, state directories, relays
					w := newWorld(t)
					sc.setup(w)
					a, b := w.west, w.east
					if first == "east" {
						a, b = b, a
					}
					// The second host comes up whole, mailer and warden, five
					// minutes after the first: inside the window in which the
					// first holds it as not yet known.
					w.start(a)
					b.wardenUp = false
					w.on(at(8, 5), func() { w.start(b); b.wardenUp = true })
					w.run(at(18, 0), order)
					got := want{west: len(w.west.mails("ticket")), east: len(w.east.mails("ticket")), yielded: w.west.outbox("yielded"), held: w.east.outbox("standby-held"),
						eastPages: len(w.east.mails("page")), eastSays: sc.want.eastSays}
					if got != sc.want {
						t.Fatalf("got %+v, want %+v\nwest: %q\neast: %q", got, sc.want, subjects(w.west.mail), subjects(w.east.mail))
					}
					if got.west+got.east > 1 {
						t.Fatalf("%d digests in one day", got.west+got.east)
					}
					if len(w.west.mails("page")) != 0 {
						t.Errorf("the primary mailed at once: %q", subjects(w.west.mail))
					}
					if sc.want.eastSays != "" {
						d := w.east.mails("ticket")[0]
						named := strings.Contains(d.Subject, "from the standby on east") || strings.Contains(d.Subject, "both mailers set standby")
						if !named || !strings.Contains(d.Body, sc.want.eastSays) {
							t.Errorf("the standby's digest does not say why it writes (%q):\n%s\n%s", sc.want.eastSays, d.Subject, d.Body)
						}
					}
				})
			}
		}
	}
}

// What the primary held open on a day it gave up leads its next digest, and
// the standby says nothing more.
func TestTheDayAfterAYieldedDigest(t *testing.T) {
	w := newWorld(t)
	w.start(w.west)
	w.start(w.east)
	w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
	w.on(at(13, 0), func() { refuse(w.west, false) })
	w.run(at(33, 30), orders()[0]) // to half past nine the next morning
	west, east := w.west.mails("ticket"), w.east.mails("ticket")
	if len(east) != 1 || len(west) != 1 {
		t.Fatalf("west %q, east %q: want the standby's digest on the first day and the primary's on the second", subjects(w.west.mail), subjects(w.east.mail))
	}
	if !strings.Contains(west[0].Body, "SLO overlay") {
		t.Errorf("the primary's next digest lost the ticket it held:\n%s", west[0].Body)
	}
	if got := w.west.outbox("yielded"); got != 1 {
		t.Errorf("yielded %d times, want once", got)
	}
}

// The whole host of the primary is gone for two days: no digest from the
// standby on either, one page for the one outage, and "held" once a day.
func TestASilentPrimaryIsOnePageAndNoDigest(t *testing.T) {
	w := newWorld(t)
	w.east.immediate = true
	w.start(w.west)
	w.start(w.east)
	w.on(at(8, 50), func() { w.stop(w.west); w.west.wardenUp = false })
	w.run(at(47, 0), orders()[5])
	pages := w.east.mails("page")
	if len(pages) != 1 || pages[0].Subject != "[page] west silent" || !strings.Contains(pages[0].Body, "no alert of west's can reach you") ||
		!strings.Contains(pages[0].Body, "from the mailer on east, once for this outage") {
		t.Fatalf("pages: %+v", pages)
	}
	if d := w.east.mails("ticket"); len(d) != 0 {
		t.Fatalf("the standby sent a digest it could not know was the only one: %q", subjects(w.east.mail))
	}
	if got := w.east.outbox("standby-held"); got != 2 {
		t.Errorf("held %d times in two days, want once a day", got)
	}
}

// One mail per outage and per immediate_key_window: a host that comes back
// and goes again inside the hour is not mailed twice; past the hour a new
// outage is news. Coming back is never a mail.
func TestTheMailAtOnceIsOncePerWindow(t *testing.T) {
	w := newWorld(t)
	w.east.immediate = true
	w.now = at(10, 0)
	w.start(w.west)
	w.start(w.east)
	down := func() { w.stop(w.west); w.west.wardenUp = false }
	up := func() { w.start(w.west); w.west.wardenUp = true }
	w.on(at(10, 20), down) // silent, and mailed, about 10:31
	w.on(at(10, 40), up)
	w.on(at(10, 50), down) // silent again about 11:01: inside the hour
	w.run(at(11, 25), orders()[5])
	if n := len(w.east.mails("page")); n != 1 {
		t.Fatalf("%d pages for two outages inside the hour, want 1: %q", n, subjects(w.east.mail))
	}
	if got := w.east.outbox("unchanged"); got != 1 {
		t.Errorf("the second outage was not written down as not mailed: %d", got)
	}
	w.on(at(11, 30), up)
	w.on(at(12, 0), down) // silent about 12:11: past the hour
	w.run(at(12, 30), orders()[5])
	pages := w.east.mails("page")
	if len(pages) != 2 {
		t.Fatalf("%d pages after an outage past the window, want 2: %q", len(pages), subjects(w.east.mail))
	}
	for _, p := range pages {
		if p.Subject != "[page] west silent" {
			t.Errorf("a mail at once that is no outage: %q", p.Subject)
		}
	}
}

// The one mail at once is under the caps, and a relay that refuses it does
// not lose it: the next tick tries again, and it goes out once.
func TestTheMailAtOnceIsRetriedAndCapped(t *testing.T) {
	w := newWorld(t)
	w.east.immediate = true
	w.now = at(10, 0)
	w.start(w.west)
	w.start(w.east)
	w.on(at(10, 20), func() { w.stop(w.west); w.west.wardenUp = false; refuse(w.east, true) })
	w.on(at(10, 40), func() { refuse(w.east, false) })
	w.run(at(12, 0), orders()[0])
	if n := len(w.east.mails("page")); n != 1 {
		t.Fatalf("%d pages after the relay took mail again; want the one that was owed: %q", n, subjects(w.east.mail))
	}
	// A cap that is spent holds it back, counted, and it is not tried again.
	w2 := newWorld(t)
	w2.east.immediate = true
	w2.now = at(10, 0)
	w2.start(w2.west)
	w2.start(w2.east)
	w2.east.m.st.Day, w2.east.m.st.Sent = w2.east.m.today(), 6
	w2.on(at(10, 20), func() { w2.stop(w2.west); w2.west.wardenUp = false })
	w2.run(at(12, 0), orders()[0])
	if n := len(w2.east.mails("page")); n != 0 {
		t.Fatalf("a page went past a spent cap: %q", subjects(w2.east.mail))
	}
	if got := w2.east.m.Status(false).HeldToday; got != 1 {
		t.Errorf("held today = %d, want the one page, once", got)
	}
}

// Only the standby mails at once, and only about the primary's host: the
// primary's alert path is not gone when the standby's host is silent, and
// a mailer's own warden going silent is a line in its digest.
func TestOnlyTheAlertPathGoneIsMailedAtOnce(t *testing.T) {
	w := newWorld(t)
	w.west.immediate, w.east.immediate = true, true
	w.now = at(10, 0)
	w.start(w.west)
	w.start(w.east)
	w.on(at(10, 20), func() { w.stop(w.east); w.east.wardenUp = false; w.west.wardenUp = false })
	w.run(at(33, 5), orders()[0])
	if p := w.west.mails("page"); len(p) != 0 {
		t.Fatalf("the primary mailed at once about hosts whose silence leaves its own alert path whole: %q", subjects(w.west.mail))
	}
	d := w.west.mails("ticket")
	if len(d) != 1 || !strings.Contains(d[0].Subject, ", east silent, west silent") || !strings.Contains(d[0].Body, "Urgent, by the hosts' beats") {
		t.Fatalf("the primary's digest does not lead with the two silent hosts: %q", subjects(w.west.mail))
	}
	// Without the key, the standby's finding is a line and no mail.
	w2 := newWorld(t)
	w2.now = at(10, 0)
	w2.start(w2.west)
	w2.start(w2.east)
	w2.on(at(10, 20), func() { w2.stop(w2.west); w2.west.wardenUp = false })
	w2.run(at(23, 0), orders()[0])
	if n := len(w2.east.mail.sent); n != 0 {
		t.Fatalf("beat.immediate is off and the standby mailed: %q", subjects(w2.east.mail))
	}
	if got := w2.east.m.st.BeatOpen["west"].Kind; got != beatSilent {
		t.Errorf("the standby holds west as %q, want silent", got)
	}
}

// "West up, alert path down": the primary's stack is gone and its mailer
// says so; the standby mails it at once, once, and still sends no digest
// while the primary's mailer deals with its own day.
func TestAlertPathDownIsMailedAtOnceByTheStandby(t *testing.T) {
	w := newWorld(t)
	w.east.immediate = true
	w.now = at(10, 0)
	w.start(w.west)
	w.start(w.east)
	// West's mailer expects a pipeline receipt and gets none after 10:10.
	w.west.m.cfg.PipelineSilentAfter = 20 * time.Minute
	w.on(at(10, 10), func() { _ = w.west.m.PipelineSeen() })
	w.run(at(12, 0), orders()[0])
	pages := w.east.mails("page")
	if len(pages) != 1 || pages[0].Subject != "[page] west up, alert path down" || !strings.Contains(pages[0].Body, "its mailer has had no receipt from Alertmanager since Dec 25 10:10 CST") {
		t.Fatalf("pages: %+v", pages)
	}
	if n := len(w.east.mails("ticket")); n != 0 {
		t.Errorf("the standby sent a digest: %q", subjects(w.east.mail))
	}
}

// Roles (rule 6): each mailer's own setting, unless the other says the same.
func TestActingRole(t *testing.T) {
	for _, tc := range []struct {
		host, role, peer, peerSays string
		want                       string
		conflict                   bool
	}{
		{"west", "primary", "east", "standby", "primary", false},
		{"east", "standby", "west", "primary", "standby", false},
		{"west", "primary", "east", "", "primary", false},
		{"east", "standby", "west", "", "standby", false},
		// A primary is a primary whatever the other says.
		{"west", "primary", "east", "primary", "primary", true},
		{"east", "primary", "west", "primary", "primary", true},
		// Of two standbys the one whose name sorts first sends the digest.
		{"west", "standby", "east", "standby", "standby", true},
		{"east", "standby", "west", "standby", "primary", true},
		{"west", "primary", "", "primary", "primary", false},
	} {
		m := &Mailer{role: roleConfig{role: tc.role, host: tc.host, peer: tc.peer}}
		got, conflict := m.actingRole(beatView{Role: tc.peerSays})
		if got != tc.want || conflict != tc.conflict {
			t.Errorf("%s set %s, %s says %q: acting %s (conflict %t), want %s (%t)", tc.host, tc.role, tc.peer, tc.peerSays, got, conflict, tc.want, tc.conflict)
		}
	}
}

// Two mailers set primary (rule 6): each goes on as a primary, and each says
// in the first line of its digest that the settings are wrong. Neither is
// made to stop by what the other says.
func TestTwoPrimariesBothSayso(t *testing.T) {
	w := newWorld(t)
	w.west.role, w.east.role = expectations.RolePrimary, expectations.RolePrimary
	w.start(w.west)
	w.start(w.east)
	w.on(at(8, 30), func() { ticket(w.west, "overlay") })
	w.run(at(12, 0), orders()[0])
	west, east := w.west.mails("ticket"), w.east.mails("ticket")
	if len(west) != 1 || len(east) != 1 {
		t.Fatalf("west %q, east %q: want one digest each", subjects(w.west.mail), subjects(w.east.mail))
	}
	for host, d := range map[string]Message{"west": west[0], "east": east[0]} {
		if !strings.Contains(d.Subject, ", both mailers set primary") || !strings.HasPrefix(d.Body, "Both mailers are set primary (ALERT_MAILER_ROLE on "+host) {
			t.Errorf("%s's digest does not lead with the fault:\n%s\n%s", host, d.Subject, d.Body)
		}
	}
	if !strings.Contains(west[0].Body, "SLO overlay") {
		t.Error("the primary's own ticket is not in its digest")
	}
	for _, s := range []*side{w.west, w.east} {
		if acting, conflict := s.m.roleGauges(); acting != expectations.RolePrimary || !conflict {
			t.Errorf("%s: acting %s, conflict %t", s.host, acting, conflict)
		}
	}
}

// The other host's word never silences a primary. East's warden (or whoever
// holds its key) says east's mailer is the primary and has dealt with today
// and with tomorrow: west's mailer sends its digest in its own time all the
// same, and says that the other claims its role.
func TestNoBeatSilencesThePrimary(t *testing.T) {
	w := newWorld(t)
	w.east.wardenUp = false // the beats of east are written by the test
	w.start(w.west)
	w.on(at(8, 30), func() { ticket(w.west, "overlay") })
	seq := uint64(0)
	lie := func() {
		seq++
		b := expectations.Beat{Host: "east", BootID: beatBootB, Sequence: seq, Checked: 100,
			Path:      expectations.AlertPath{State: expectations.PathOK, LastReceipt: w.now.Unix() - 60, Role: expectations.RolePrimary},
			DigestDay: w.now.Add(24 * time.Hour).Format(time.DateOnly)}
		raw, err := b.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if status, reason := w.west.beats.take("east", strings.NewReader(string(raw))); reason != "" {
			t.Fatalf("the lie was refused before it could be tried: %d %s", status, reason)
		}
	}
	for m := 0; m < 120; m += 2 {
		w.on(at(8, 1+m), lie)
	}
	w.run(at(10, 0), orders()[0])
	d := w.west.mails("ticket")
	if len(d) != 1 || !strings.Contains(d[0].Body, "SLO overlay") {
		t.Fatalf("a beat silenced the primary's digest: %q", subjects(w.west.mail))
	}
	if !strings.Contains(d[0].Subject, ", both mailers set primary") {
		t.Errorf("the digest does not say that the other mailer claims the same role: %q", d[0].Subject)
	}
	if w.west.outbox("yielded") != 0 {
		t.Error("the primary gave its day up on the other host's word")
	}
}

// With no other mailer named nothing of this applies: the mailer keeps
// trying the day's digest all day, as before.
func TestAMailerAloneKeepsItsWholeDay(t *testing.T) {
	w := newWorld(t)
	w.west.peer = ""
	w.start(w.west)
	w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
	w.on(at(15, 0), func() { refuse(w.west, false) })
	w.run(at(16, 0), orders()[0])
	if d := w.west.mails("ticket"); len(d) != 1 {
		t.Fatalf("a mailer with no standby gave its day up: %q", subjects(w.west.mail))
	}
	if w.west.outbox("yielded") != 0 {
		t.Error("yielded with nobody to yield to")
	}
}

// With ALERT_MAILER_ROLE=standby the mailer takes no webhook: Alertmanager is
// told so with a status it counts as a failure, nothing is kept, and the
// routes that only read still answer.
func TestAStandbyTakesNoAlert(t *testing.T) {
	w := newWorld(t)
	w.west.wardenUp = false
	w.start(w.east)
	var refused []string
	w.east.m.count = func(u, o string) { refused = append(refused, u+"/"+o) }
	h := handler(w.east.m, metrics.NewRegistry(), nil, nil, nil)
	body := `{"version":"4","status":"firing","alerts":[{"status":"firing","fingerprint":"f1","labels":{"alertname":"HostDown","urgency":"page"},"annotations":{"summary":"x"}}]}`
	for _, path := range []string{"/v1/alerts/page", "/v1/alerts/ticket", "/v1/alerts/pipeline"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "standby") {
			t.Errorf("POST %s to a standby: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if g := w.east.m.Gauges(); g.OpenTickets != 0 || !g.PipelineLast.IsZero() || len(w.east.mail.sent) != 0 {
		t.Errorf("a standby kept something of a webhook: %+v", g)
	}
	if len(refused) != 3 || refused[0] != "alert/standby-refused" {
		t.Errorf("the refusals were not counted: %v", refused)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"role":"standby"`) || !strings.Contains(rec.Body.String(), `"hosts":{"east":"unknown","west":"unknown"}`) {
		t.Errorf("GET /v1/status on a standby: %d %s", rec.Code, rec.Body.String())
	}
	// And it never says its pipeline is silent: it has none.
	w.east.m.cfg.PipelineSilentAfter = 20 * time.Minute
	w.run(at(12, 0), orders()[0])
	if w.east.m.st.PipelineAlerted || len(w.east.mail.sent) != 0 {
		t.Errorf("a standby reported an alert pipeline it does not have: %q", subjects(w.east.mail))
	}
	if a := w.east.m.beatAnswer(); a.Path.State != expectations.PathUnknown || a.Path.Role != expectations.RoleStandby {
		t.Errorf("a standby's answer to its warden: %+v", a)
	}
}

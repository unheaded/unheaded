// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
	"unheaded/pkg/metrics"
	"unheaded/pkg/wardenbeat"
)

// Two mailers, one digest a day (S-MONITOR-MONITORS Step 121, D15), with a
// clock the test owns. The world below is two hosts, each with a mailer and
// a warden, and the link between them. The warden's beats are made by the
// sender the warden runs (pkg/wardenbeat): every two minutes one to its own
// host's mailer, and what that one answered in one to the other host's mailer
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
	daily            string        // mailer.daily_line; when-open when unset
	silentAfter      time.Duration // beat.silent_after; 10m when unset
	dir              string

	m     *Mailer // nil: the mailer does not run
	beats *Beats
	mail  *fakeSender

	wardenUp bool
	wordless bool               // the warden beats and never carries what its mailer told it
	leaving  bool               // the host is being shut down in order: the warden's next beat is its goodbye
	doorShut bool               // the mailer runs and its beats' listener refuses its own warden (a certificate that ended)
	sender   *wardenbeat.Sender // the warden's, of this run of it
	mem      wardenbeat.Memory  // its beat.json, which outlives a boot
	boots    int
	ended    string    // how the boot before ended: "clean" after a shutdown in order
	minted   time.Time // when the warden's token was minted, by its own clock

	finds func(*expectations.Beat) // what the warden finds, beside a hundred signals present

	outcomes  map[string]int // every outcome the mailer counted, by its word
	sentAt    []time.Time    // the world's minute in which each mail of mail.sent went
	configure func(*Mailer)  // applied at each start, after the settings

	alone    bool          // the only mailer: it names no other and watches its own host alone
	pipeline time.Duration // pipeline.silent_after; 0: the mailer expects no receipt
}

type world struct {
	t          *testing.T
	now        time.Time
	west, east *side
	link       bool
	events     map[time.Time][]func()
	intrusions []*intrusion
	over       []*intrusion // ended since the last notification
	eastByWest bool
}

// intrusion is one alert of the immediate list on a host, handed to that
// host's mailer every five minutes from when it fires, as Alertmanager does.
type intrusion struct {
	name  string
	on    *side
	fired time.Time
	until time.Time // zero: it fires to the end
	told  time.Time // the minute a mail that says it, from either mailer, went out; zero: never
}

const intrusionAlert = "HoneypotTouched"

// intrude fires an intrusion alert on a side's host at when, for two minutes,
// as the rules make it: each asks over [2m] and has no keep_firing_for.
func (w *world) intrude(s *side, when time.Time, key string) *intrusion {
	in := &intrusion{name: key, on: s, fired: when, until: when.Add(2 * time.Minute)}
	w.intrusions = append(w.intrusions, in)
	w.on(in.until, func() { w.over = append(w.over, in) })
	return in
}

// notify hands a side's mailer the intrusions that fire on its host, all in
// one notification as Alertmanager's one group is: when one starts, and
// every five minutes while any fires. A mailer that does not run gets none;
// Alertmanager tries again.
func (w *world) notify(s *side) {
	var firing []Alert
	news := false
	for _, in := range w.intrusions {
		if in.on != s || w.now.Before(in.fired) || (!in.until.IsZero() && !w.now.Before(in.until)) {
			continue
		}
		news = news || w.now.Equal(in.fired)
		firing = append(firing, in.alert("firing"))
	}
	if s.m == nil {
		return
	}
	var left []*intrusion
	for _, in := range w.over {
		if in.on == s {
			firing = append(firing, in.alert("resolved"))
			news = true
		} else {
			left = append(left, in)
		}
	}
	if due := news || w.now.Minute()%5 == 0; len(firing) == 0 || !due {
		return
	}
	w.over = left
	_ = s.m.Page(Webhook{Version: "4", Alerts: firing})
}

func (in *intrusion) alert(status string) Alert {
	return Alert{Status: status, Fingerprint: in.name, Labels: map[string]string{"alertname": intrusionAlert, "host": in.on.host, "decoy": in.name, "urgency": "page"},
		Annotations: map[string]string{"summary": "decoy " + in.name + " touched"}, StartsAt: in.fired}
}

// stack hands a side's mailer Alertmanager's receipt every minute from one
// time to another: a stack that runs.
func (w *world) stack(s *side, from, until time.Time) {
	for t := from; t.Before(until); t = t.Add(time.Minute) {
		w.on(t, func() {
			if s.m != nil {
				_ = s.m.PipelineSeen()
			}
		})
	}
}

// note writes down, after each minute, when each new mail went, and which
// intrusion it tells of: the host's own page names the decoy; the other
// mailer's says that mail which goes at once is owed there.
func (w *world) note() {
	for _, s := range []*side{w.west, w.east} {
		s.mail.mu.Lock()
		for i := len(s.sentAt); i < len(s.mail.sent); i++ {
			s.sentAt = append(s.sentAt, w.now)
			m := s.mail.sent[i]
			for _, in := range w.intrusions {
				if !in.told.IsZero() || w.now.Before(in.fired) {
					continue
				}
				own := in.on == s && strings.Contains(m.Subject+m.Body, in.name)
				other := in.on != s && strings.Contains(m.Body, "goes at once") && strings.Contains(m.Body, in.on.host)
				if own || other {
					in.told = w.now
				}
			}
		}
		s.mail.mu.Unlock()
	}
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
	cfg := Settings{Mode: "send", Delivery: "digest", MaxPerDay: 6, MaxPerHour: 3, Reminder: 12 * time.Hour, DigestH: 9, Loc: chicago,
		BeatSilentAfter: s.silentAfter, BeatPlannedMax: 24 * time.Hour, StandbyDelay: 30 * time.Minute, BeatImmediate: s.immediate, ImmediateKeyWindow: time.Hour,
		Immediate: map[string]bool{intrusionAlert: true}, ImmediateKeyLabels: []string{"host", "decoy", "service"},
		ImmediatePastCap: defaultImmediatePastCap, PipelineSilentAfter: s.pipeline, DailyLine: s.daily}
	if s.pipeline > 0 {
		cfg.BootEventsFile, cfg.HostStateFile = filepath.Join(s.dir, "boots.jsonl"), filepath.Join(s.dir, "host_state.prom")
		cfg.HostStateUID = uint32(os.Getuid())
		cfg.BootStateMaxAge, cfg.AlertStackProject = defaultBootStateMaxAge, defaultAlertStackProject
	}
	m, err := NewMailer(cfg, s.mail, s.dir, clk)
	if err != nil {
		w.t.Fatal(err)
	}
	s.m = m
	m.noSync = true // 560 worlds: the files are written, the disk is not waited for
	m.role = roleConfig{role: s.role, host: s.host, peer: s.peer}
	hosts, order := map[string]string{"west": "warden-west", "east": "warden-east"}, []string{"east", "west"}
	if s.alone {
		m.role.peer = ""
		hosts, order = map[string]string{s.host: "warden-" + s.host}, []string{s.host}
	}
	if s.outcomes == nil {
		s.outcomes = map[string]int{}
	}
	m.count = func(_, outcome string) { s.outcomes[outcome]++ }
	if s.configure != nil {
		s.configure(m)
	}
	s.beats = newBeats(&beatConfig{hosts: hosts, order: order, self: s.host,
		skew: 5 * time.Minute, minInterval: 10 * time.Second, interval: 2 * time.Minute, maxConns: 16}, cfg.beatWindows(), s.dir, clk)
	s.beats.noSync = true
	m.beats = s.beats
}

func (w *world) stop(s *side) { s.m, s.beats = nil, nil }

// relayThroughWest makes east's relay what it is until east has an uplink of
// its own (ADR-150): reached only while west's host is up. Applied each
// minute, before the mailers tick.
func (w *world) relayThroughWest() { w.eastByWest = true }

// shutdown is a host powered off or rebooted in order: its warden says
// goodbye, out of its turn, and then the whole host is gone.
func (w *world) shutdown(s *side) func() {
	return func() {
		s.leaving = true
		w.now = w.now.Add(30 * time.Second) // not in the second of its last beat
		w.beat(s)
		w.now = w.now.Add(-30 * time.Second)
		s.leaving = false
		w.stop(s)
		s.wardenUp = false
		s.ended = "clean"
	}
}

// boot is the host up again: a new boot of the machine for its warden.
func (w *world) boot(s *side) func() {
	return func() {
		s.boots++
		previous := s.ended
		if previous == "" {
			previous = "unclean"
		}
		s.ended = ""
		writeBoot(w.t, filepath.Join(s.dir, "boots.jsonl"), s.boots, w.now, previous)
		s.sender, s.minted = nil, time.Time{}
		w.start(s)
		s.wardenUp = true
	}
}

// tokenTaken is the service token's own clock rule (pkg/auth): a warden
// mints a token for five minutes and uses it until thirty seconds are left;
// the receiver refuses one issued more than five seconds ahead of its clock
// or ended more than five seconds ago. The worlds hand beats to the keeper
// directly, so the rule is applied here.
func (w *world) tokenTaken(from, to *side) bool {
	sender := w.now.Add(from.skew)
	if from.minted.IsZero() || !sender.Before(from.minted.Add(4*time.Minute+30*time.Second)) || sender.Before(from.minted) {
		from.minted = sender
	}
	receiver := w.now.Add(to.skew)
	return !from.minted.After(receiver.Add(5*time.Second)) && !receiver.After(from.minted.Add(5*time.Minute+5*time.Second))
}

func (w *world) on(when time.Time, f func()) { w.events[when] = append(w.events[when], f) }

// warden is the sender of a side's warden, over the world's link in place of
// TLS: what the mailers' doors answer is handed back as the client would.
func (w *world) warden(s *side) *wardenbeat.Sender {
	if s.sender != nil {
		return s.sender
	}
	own := wardenbeat.Target{Host: s.host}
	s.sender = &wardenbeat.Sender{Own: &own, Peers: []wardenbeat.Target{{Host: w.other(s).host}}, Mem: s.mem,
		Now:  func() time.Time { return w.now.Add(s.skew) },
		Wait: func(context.Context) {},
		Save: func(m wardenbeat.Memory) { s.mem = m },
		Receipt: func() string {
			raw, err := os.ReadFile(filepath.Join(s.dir, receiptsName))
			if err != nil {
				return ""
			}
			day := ""
			got, _ := expectations.ParseReceipts(raw)
			for _, r := range got {
				day = max(day, r.Day)
			}
			return day
		},
		Post: func(_ context.Context, to wardenbeat.Target, body []byte) wardenbeat.Reply {
			if to.Host != s.host {
				return w.toPeer(s, body)
			}
			if s.m == nil {
				return wardenbeat.Reply{Outcome: wardenbeat.Silent}
			}
			if s.doorShut {
				s.beats.noteRefusal(refAuth)
				return wardenbeat.Reply{Outcome: wardenbeat.Refused, Why: "status 401"}
			}
			if status, reason := s.beats.take(s.host, strings.NewReader(string(body))); reason != "" {
				w.t.Fatalf("%s's own mailer refused its warden: %d %s", s.host, status, reason)
			}
			if s.wordless {
				return wardenbeat.Reply{Outcome: wardenbeat.Refused, Why: "its answer is none"}
			}
			raw, err := s.m.beatAnswer().Encode()
			if err != nil {
				w.t.Fatal(err)
			}
			a, err := expectations.DecodeBeatAnswer(strings.NewReader(string(raw)))
			if err != nil {
				w.t.Fatal(err)
			}
			return wardenbeat.Reply{Outcome: wardenbeat.Taken, Answer: &a}
		}}
	return s.sender
}

func (w *world) toPeer(s *side, body []byte) wardenbeat.Reply {
	o := w.other(s)
	if !w.link || o.m == nil {
		return wardenbeat.Reply{Outcome: wardenbeat.Silent}
	}
	if !w.tokenTaken(s, o) {
		o.beats.noteRefusal(refAuth)
		return wardenbeat.Reply{Outcome: wardenbeat.Refused, Why: "status 401"}
	}
	if status, reason := o.beats.take(s.host, strings.NewReader(string(body))); reason != "" {
		w.t.Fatalf("%s's mailer refused %s's warden: %d %s", o.host, s.host, status, reason)
	}
	return wardenbeat.Reply{Outcome: wardenbeat.Taken}
}

// beat is one round of a side's warden.
func (w *world) beat(s *side) {
	w.t.Helper()
	if !s.wardenUp {
		return
	}
	b := expectations.Beat{Host: s.host, BootID: fmt.Sprintf("%08x%s", s.boots, beatBootA[8:]), Checked: 100}
	if s.finds != nil {
		s.finds(&b)
	}
	if _, err := w.warden(s).Round(w.t.Context(), b, s.leaving); err != nil {
		w.t.Fatal(err)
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
		if w.eastByWest {
			refuse(w.east, !w.west.wardenUp)
		}
		w.notify(w.west)
		w.notify(w.east)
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
		w.note()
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

// outbox is how often the side's mailer wrote an outcome down (counted as
// it happens: the outbox itself keeps the last fifty).
func (s *side) outbox(outcome string) int { return s.outcomes[outcome] }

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

// dayWant is what one day of a scenario comes to.
type dayWant struct {
	west, east int    // digests on the day
	eastSays   string // in the standby's digest, when it sends one
	yielded    int    // the primary's outbox
	held       int    // the standby's outbox
	eastPages  int
}

// dayScenarios are the states of one day between two mailers; the
// simulation's table (sim_test.go) reads them too.
var dayScenarios = []struct {
	name  string
	setup func(w *world)
	want  dayWant
}{
	{"all in order, a ticket open on the primary", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay") })
	}, dayWant{west: 1}},
	{"a quiet day: nothing to say, and the standby does not read that as a failure", func(w *world) {}, dayWant{}},
	{"the primary's relay refuses until ten past: it sends inside its own time", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		w.on(at(9, 10), func() { refuse(w.west, false) })
	}, dayWant{west: 1}},
	{"the primary's relay refuses until twenty past: the day is the standby's, and the primary does not send after it", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		w.on(at(9, 20), func() { refuse(w.west, false) })
	}, dayWant{east: 1, eastSays: "west has not sent today's", yielded: 1}},
	{"the primary's relay refuses all day", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
	}, dayWant{east: 1, eastSays: "from the standby mailer on east", yielded: 1}},
	{"the primary's mailer stops before the digest, its warden beats on", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		w.on(at(8, 50), func() { w.stop(w.west) })
	}, dayWant{east: 1, eastSays: "west's mailer does not answer its own warden"}},
	{"the primary sends, then its mailer stops and its warden forgets what it was told: the day stays dealt with", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		w.on(at(9, 10), func() {
			w.stop(w.west)
			w.west.sender, w.west.mem = nil, wardenbeat.Memory{}
			_ = os.Remove(filepath.Join(w.west.dir, receiptsName))
		})
	}, dayWant{west: 1}},
	{"the primary's warden stops inside the primary's time, then the primary sends: a beat from before the standby's time is no word", func(w *world) {
		// A long silence window, so that the last beat still counts as
		// beating when the standby's time begins.
		w.east.silentAfter = 45 * time.Minute
		w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		w.on(at(9, 10), func() { w.west.wardenUp = false })
		w.on(at(9, 12), func() { refuse(w.west, false) })
	}, dayWant{west: 1, held: 1}},
	{"the primary's warden beats and never carries its mailer's word, and the primary's relay refuses: a word that does not come is no word", func(w *world) {
		w.west.wordless = true
		w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
	}, dayWant{yielded: 1, held: 1}},
	{"the primary's whole host stops before the digest: the standby cannot tell, and holds", func(w *world) {
		w.on(at(8, 50), func() { w.stop(w.west); w.west.wardenUp = false })
	}, dayWant{held: 1}},
	{"the same, and an alert path gone is mailed at once: one page, no digest", func(w *world) {
		w.east.immediate = true
		w.on(at(8, 50), func() { w.stop(w.west); w.west.wardenUp = false })
	}, dayWant{held: 1, eastPages: 1}},
	{"a split from before the digest, both alive: each sees the other silent, the primary sends, the standby holds", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		w.on(at(8, 40), func() { w.link = false })
	}, dayWant{west: 1, held: 1}},
	{"the same split, mended in the afternoon: the standby learns the primary sent", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		w.on(at(8, 40), func() { w.link = false })
		w.on(at(14, 0), func() { w.link = true })
	}, dayWant{west: 1, held: 1}},
	{"a split that is mended before the standby's time", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		w.on(at(8, 40), func() { w.link = false })
		w.on(at(9, 10), func() { w.link = true })
	}, dayWant{west: 1}},
	{"a split in which the primary's relay refuses too: nobody can tell, nobody doubles", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		w.on(at(8, 40), func() { w.link = false })
		w.on(at(12, 0), func() { refuse(w.west, false) })
	}, dayWant{yielded: 1, held: 1}},
	{"the standby's clock four minutes ahead", func(w *world) {
		w.east.skew = 4 * time.Minute
		w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		w.on(at(9, 13), func() { refuse(w.west, false) })
	}, dayWant{west: 1}},
	{"the standby's clock four minutes behind, the primary's relay down", func(w *world) {
		w.east.skew = -4 * time.Minute
		w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
	}, dayWant{east: 1, yielded: 1}},
	{"both set standby: neither takes an alert; the host whose name sorts first says so, once a day", func(w *world) {
		w.west.role, w.east.role = expectations.RoleStandby, expectations.RoleStandby
	}, dayWant{east: 1, eastSays: "Both mailers are set standby (ALERT_MAILER_ROLE on east and on west)"}},
	{"the standby is restarted at ten, after the primary sent", func(w *world) {
		w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		w.on(at(9, 40), func() { w.stop(w.east) })
		w.on(at(10, 0), func() { w.start(w.east) })
	}, dayWant{west: 1}},
	{"the primary is restarted at ten on a quiet day: no day is given up for nothing", func(w *world) {
		w.on(at(8, 50), func() { w.stop(w.west) })
		w.on(at(10, 0), func() { w.start(w.west) })
	}, dayWant{east: 1, eastSays: "does not answer its own warden"}},
}

// One digest between the two mailers, whatever happens to one of them, in
// both orders of start and every order of what happens within a minute.
func TestOneDigestADayBetweenTwoMailers(t *testing.T) {
	for _, sc := range dayScenarios {
		for _, first := range []string{"west", "east"} {
			for i, order := range orders() {
				// Which host starts first matters in the first five minutes
				// only: every order for one, a sample of them for the other.
				if first == "east" && i%7 != 0 {
					continue
				}
				if raceDetector && i%12 != 0 {
					continue // all of them run without it (simulated)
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
					got := dayWant{west: len(w.west.mails("ticket")), east: len(w.east.mails("ticket")), yielded: w.west.outbox("yielded"), held: w.east.outbox("standby-held"),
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
// and goes again inside the hour is not mailed twice, if it is back before
// the hour is over; past the hour a new outage is news. Coming back is never
// a mail.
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
	w.on(at(11, 26), up)  // back before the window ended at about 11:31: the mail that waited is not owed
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

// M1. A second outage inside the window that does not end: the mail for it
// waits for the window and then goes. Four days with the primary's host
// gone are not one mail about an outage that was over.
func TestAnOutageInsideTheWindowIsMailedWhenTheWindowEnds(t *testing.T) {
	w := newWorld(t)
	w.east.immediate = true
	w.now = at(10, 0)
	w.start(w.west)
	w.start(w.east)
	down := func() { w.stop(w.west); w.west.wardenUp = false }
	up := func() { w.start(w.west); w.west.wardenUp = true }
	w.on(at(10, 20), down) // silent, and mailed, about 10:31
	w.on(at(10, 40), up)
	w.on(at(10, 50), down) // for good
	w.run(at(11, 25), orders()[5])
	if n := len(w.east.mails("page")); n != 1 {
		t.Fatalf("%d pages inside the window, want 1: %q", n, subjects(w.east.mail))
	}
	w.run(at(96, 0), orders()[5])
	pages := w.east.mails("page")
	if len(pages) != 2 {
		t.Fatalf("four days with west gone: %d pages, want the first outage's and this one's: %q", len(pages), subjects(w.east.mail))
	}
	if first, went := w.east.sentAt[0], w.east.sentAt[1]; went.Before(first.Add(time.Hour)) || went.After(first.Add(time.Hour+2*time.Minute)) {
		t.Errorf("the mail that waited for the window went at %s, want an hour after the first at %s", went.Format("15:04"), first.Format("15:04"))
	}
	if got := w.east.outbox("unchanged"); got != 1 {
		t.Errorf("the wait was written down %d times, want once", got)
	}
	if d := w.east.mails("ticket"); len(d) != 0 {
		t.Fatalf("the standby sent a digest it could not know was the only one: %q", subjects(w.east.mail))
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
	// A cap that is spent holds it back, counted once; it is owed, and goes
	// when the cap is fresh if the outage still stands (review 2026-12-25,
	// M1: before, it was dropped for the whole outage).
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
	w2.run(at(24, 10), orders()[0])
	if p := w2.east.mails("page"); len(p) != 1 || p[0].Subject != "[page] west silent" {
		t.Fatalf("the page the cap held did not go when the cap was fresh: %q", subjects(w2.east.mail))
	}
	if went := w2.east.sentAt[0]; went.Before(at(24, 0)) || went.After(at(24, 3)) {
		t.Errorf("it went at %s, want just past midnight", went.Format("Jan 2 15:04"))
	}
	w2.run(at(72, 0), orders()[0])
	if p := w2.east.mails("page"); len(p) != 1 {
		t.Fatalf("it went more than once: %q", subjects(w2.east.mail))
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

// The primary's Alertmanager is gone and its mailer stands: that mailer says
// it at once, once, and the standby, which hears "no receipt", does not say
// the same thing a second time. It is held as open there all the same.
func TestAStackGoneIsSaidByTheMailerThatStandsAndNotTwice(t *testing.T) {
	w := newWorld(t)
	w.west.immediate, w.east.immediate = true, true
	w.now = at(10, 0)
	w.start(w.west)
	w.start(w.east)
	// West's mailer expects a pipeline receipt and gets none after 10:10.
	w.west.m.cfg.PipelineSilentAfter = 20 * time.Minute
	w.on(at(10, 10), func() { _ = w.west.m.PipelineSeen() })
	w.run(at(12, 0), orders()[0])
	pages := w.west.mails("page")
	if len(pages) != 1 || pages[0].Subject != "[page] alert pipeline silent" || !strings.Contains(pages[0].Body, "since Dec 25 10:10 CST") {
		t.Fatalf("west's pages: %+v", pages)
	}
	if len(w.east.mail.sent) != 0 {
		t.Errorf("the standby said it too: %q", subjects(w.east.mail))
	}
	if f, open := w.east.m.st.BeatOpen["west"]; !open || f.Kind != beatPathDown || f.Owed {
		t.Errorf("the standby holds west as %+v (open %t), want path-down with nothing owed", f, open)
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

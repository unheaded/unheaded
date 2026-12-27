// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
	"unheaded/pkg/wardenbeat"
)

// The third reviewer's own simulation (2026-12-26), kept as a test: one
// Alertmanager group as v0.34 notifies it, with the log it keeps on disk over
// a night off (an alert is known there by its labels, not by its start), one
// mailer on the repository's policy, one relay, one clock that can be moved.
// It was written without a look at the builder's worlds, and it judges by
// what a person can read in a mail.

type r3mail struct {
	at            time.Time
	subject, body string
}

type r3ep struct { // one touch
	place string
	at    time.Time // true time
}

type r3relay int

const (
	r3ok r3relay = iota
	r3refuse
	r3lost  // takes it whole, no answer, never delivers
	r3ghost // takes it whole, no answer, delivers
	r3slow  // answers after 25 s, delivers
)

type r3crash struct{}

type r3world struct {
	t        *testing.T
	cfg      Settings
	dir      string
	true_    time.Time // true time
	skew     time.Duration
	m        *Mailer
	upAt     time.Time // mailer process is down until
	mails    []r3mail
	relay    func(time.Time) r3relay
	westUp   func(time.Time) bool
	crash    func(n int) int // at send n: 0 none, 1 before relay, 2 after acceptance
	sends    int
	touches  []r3ep
	left     []r3ep            // the touches that are not over yet
	fires    map[string]*Alert // Alertmanager's
	logF     map[string]bool
	logR     map[string]bool
	logAt    time.Time
	hasLog   bool
	flushAt  time.Time
	wasUp    bool
	bootAt   time.Time
	hbAt     time.Time
	lookAt   time.Time
	tickAt   time.Time
	attempts int
	extra    func(w *r3world) // each step
	errs     []string
	seen     map[r3ep]time.Time
	// The warden of west and the day's delivery canary, as Phase 6 has them:
	// the real sender (pkg/wardenbeat), and an alert on the ticket route.
	warden   *wardenbeat.Sender
	beatAt   time.Time
	canaryOf time.Time // the start of the last window whose canary was handed over
	twoADay  bool      // the clock was a day ahead for a while: the next day's digest may have gone
}

func (w *r3world) now() time.Time { return w.true_.Add(w.skew) }

func (w *r3world) Send(m Message) error {
	w.sends++
	c := 0
	if w.crash != nil {
		c = w.crash(w.sends)
	}
	if c == 1 {
		panic(r3crash{})
	}
	del := func() { w.mails = append(w.mails, r3mail{w.true_, m.Subject, m.Body}) }
	var err error
	switch w.relay(w.true_) {
	case r3ok:
		del()
	case r3refuse:
		err = errors.New("refused")
	case r3lost:
		w.true_ = w.true_.Add(30 * time.Second)
		err = errUnconfirmed
	case r3ghost:
		del()
		w.true_ = w.true_.Add(30 * time.Second)
		err = errUnconfirmed
	case r3slow:
		w.true_ = w.true_.Add(25 * time.Second)
		del()
	}
	if c == 2 {
		panic(r3crash{})
	}
	return err
}

func r3settings(t *testing.T) Settings {
	s, err := loadSettings("../../observability/alerting/policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func r3new(t *testing.T, start time.Time) *r3world {
	return &r3world{t: t, cfg: r3settings(t), dir: t.TempDir(), true_: start, relay: func(time.Time) r3relay { return r3ok },
		westUp: func(time.Time) bool { return true }, fires: map[string]*Alert{}, logF: map[string]bool{}, logR: map[string]bool{}}
}

func (w *r3world) boot() {
	m, err := NewMailer(w.cfg, w, w.dir, w.now)
	if err != nil {
		w.t.Fatal(err)
	}
	m.noSync = true
	m.role = roleConfig{role: expectations.RolePrimary, host: "west"}
	m.beats = newBeats(&beatConfig{hosts: map[string]string{"west": "warden-west"}, order: []string{"west"}, self: "west",
		skew: 5 * time.Minute, minInterval: 10 * time.Second, interval: 2 * time.Minute}, w.cfg.beatWindows(), w.dir, w.now)
	m.beats.noSync = true
	w.m = m
	if w.warden == nil {
		own := wardenbeat.Target{Host: "west"}
		w.warden = &wardenbeat.Sender{Own: &own, Now: w.now, Wait: func(context.Context) {}, Post: w.post}
	}
}

// post is the own mailer's door.
func (w *r3world) post(_ context.Context, _ wardenbeat.Target, body []byte) wardenbeat.Reply {
	rep := wardenbeat.Reply{Outcome: wardenbeat.Silent}
	_ = w.call(func() error {
		if status, reason := w.m.beats.take("west", bytes.NewReader(body)); reason != "" {
			w.t.Errorf("west's mailer refused its own warden: %d %s", status, reason)
			return nil
		}
		a := w.m.beatAnswer()
		rep = wardenbeat.Reply{Outcome: wardenbeat.Taken, Answer: &a}
		return nil
	})
	return rep
}

// phase6 is a beat every two minutes, and the canary a minute into its window.
func (w *r3world) phase6() {
	if w.warden != nil && w.true_.Sub(w.beatAt) >= 2*time.Minute {
		w.beatAt = w.true_
		if _, err := w.warden.Round(w.t.Context(), expectations.Beat{Host: "west", BootID: beatBootA, Checked: 10}, false); err != nil {
			w.t.Error(err)
		}
	}
	now := w.now().UTC()
	start := now.Truncate(24 * time.Hour).Add(w.cfg.CanaryFrom)
	if now.Before(start.Add(time.Minute)) || !now.Before(now.Truncate(24*time.Hour).Add(w.cfg.CanaryUntil)) || w.canaryOf.Equal(start) {
		return
	}
	if w.call(func() error {
		return w.m.Ticket(Webhook{Version: "4", Alerts: []Alert{{Status: "firing", Fingerprint: "canary", StartsAt: start,
			Labels: map[string]string{"alertname": w.cfg.Canary, "urgency": "ticket"}, Annotations: map[string]string{"summary": "the canary itself"}}}})
	}) == nil {
		w.canaryOf = start
	}
}

// call runs f on the mailer; a crash inside kills the process for 30 s.
func (w *r3world) call(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(r3crash); !ok {
				panic(r)
			}
			w.m, w.upAt = nil, w.true_.Add(30*time.Second)
			err = errors.New("connection reset")
		}
	}()
	if w.m == nil {
		return errors.New("connection refused")
	}
	return f()
}

// what Prometheus says fires: from 15 s after the touch, for two minutes; a
// touch while west was off is seen when it is back.
func (w *r3world) firing(e r3ep) (bool, time.Time) {
	if t, ok := w.seen[e]; ok && t.Add(2*time.Minute).Before(w.true_) {
		return false, t
	}
	from := e.at.Add(15 * time.Second)
	if !w.westUp(from) { // seen at the first boot after it, and at no other
		for !w.westUp(from) {
			from = from.Add(10 * time.Second)
		}
		from = from.Add(30 * time.Second)
	}
	if w.seen == nil {
		w.seen = map[r3ep]time.Time{}
	}
	w.seen[e] = from
	if from.Before(w.bootAt) {
		return false, from
	}
	return !w.true_.Before(from) && w.true_.Before(from.Add(2*time.Minute)), from
}

func r3alert(place string, starts time.Time) Alert {
	n, d := "HoneypotTouched", place
	l := map[string]string{"alertname": n, "host": "east", "decoy": d}
	if a, b, ok := strings.Cut(place, "/"); ok { // name/variant under one key
		l = map[string]string{"alertname": a, "host": "east", "class": b}
	}
	return Alert{Status: "firing", Labels: l, StartsAt: starts, Fingerprint: "fp-" + place,
		Annotations: map[string]string{"summary": "Honeypot on east: <" + place + "> was touched", "description": "Nothing legitimate connects to a decoy. Who: journalctl", "runbook_url": "wiki/Tripwire.md"}}
}

func (w *r3world) step() {
	up := w.westUp(w.true_)
	if up && !w.wasUp {
		w.bootAt = w.true_
		w.fires = map[string]*Alert{} // Alertmanager's alerts are in memory; nflog is on disk
		w.flushAt, w.upAt = time.Time{}, w.true_
	}
	if !up {
		if w.wasUp && w.m != nil {
			w.m.stop()
			w.m.settle()
		}
		w.m, w.wasUp = nil, false
		w.true_ = w.true_.Add(10 * time.Second)
		return
	}
	w.wasUp = true
	if w.m == nil && !w.true_.Before(w.upAt) {
		w.boot()
		w.tickAt = time.Time{}
	}
	if w.extra != nil {
		w.extra(w)
	}
	// Prometheus -> Alertmanager
	on := map[string]time.Time{}
	if w.left == nil {
		w.left = append([]r3ep{}, w.touches...)
	}
	kept := w.left[:0]
	for _, e := range w.left {
		// One that is over, two minutes after it was first seen, stays over.
		if t, ok := w.seen[e]; !ok || !t.Add(2*time.Minute).Before(w.true_) {
			kept = append(kept, e)
		}
		if w.true_.Before(e.at) {
			continue
		}
		if ok, from := w.firing(e); ok {
			if t, has := on[e.place]; !has || from.Before(t) {
				on[e.place] = from
			}
		}
	}
	w.left = kept
	for p, from := range on {
		a := w.fires[p]
		if a == nil || a.Status == "resolved" {
			n := r3alert(p, from.Add(w.skew))
			w.fires[p] = &n
			if w.flushAt.IsZero() {
				w.flushAt = w.true_.Add(10 * time.Second)
			}
		}
	}
	for p, a := range w.fires {
		if _, ok := on[p]; !ok && a.Status == "firing" {
			a.Status, a.EndsAt = "resolved", w.now()
		}
	}
	if !w.flushAt.IsZero() && !w.true_.Before(w.flushAt) {
		w.flush()
	}
	// the pipeline's receipt
	if w.true_.Sub(w.hbAt) >= 5*time.Minute {
		if w.call(func() error { return w.m.PipelineSeen() }) == nil {
			w.hbAt = w.true_
		}
	}
	if w.true_.Sub(w.lookAt) >= 5*time.Minute {
		w.lookAt = w.true_
		held := map[string]bool{}
		for _, a := range w.fires {
			held[a.Fingerprint] = true
		}
		_ = w.call(func() error { return w.m.Reconcile(held) })
	}
	w.phase6()
	if w.m != nil && w.true_.Sub(w.tickAt) >= time.Minute {
		w.tickAt = w.true_
		_ = w.call(func() error { return w.m.Tick() })
	}
	w.true_ = w.true_.Add(10 * time.Second)
}

func (w *r3world) flush() {
	var as []Alert
	f, r := map[string]bool{}, map[string]bool{}
	keys := make([]string, 0, len(w.fires))
	for p := range w.fires {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	for _, p := range keys {
		a := w.fires[p]
		as = append(as, *a)
		if a.Status == "resolved" {
			r[p] = true
		} else {
			f[p] = true
		}
	}
	sub := func(a, b map[string]bool) bool {
		for k := range a {
			if !b[k] {
				return false
			}
		}
		return true
	}
	need := false
	switch {
	case len(as) == 0:
	case !w.hasLog:
		need = len(f) > 0
	case !sub(f, w.logF):
		need = true
	case len(f) == 0:
		need = len(w.logF) > 0
	case !sub(r, w.logR):
		need = true
	default:
		need = w.true_.Sub(w.logAt) >= 12*time.Hour
	}
	w.flushAt = w.true_.Add(time.Minute)
	if need {
		w.attempts++
		if err := w.call(func() error { return w.m.Page(Webhook{Version: "4", Alerts: as}) }); err != nil {
			return // the next flush tries again: the log was not written
		}
		w.hasLog, w.logF, w.logR, w.logAt = true, f, r, w.true_
	}
	for p := range r {
		delete(w.fires, p)
	}
	if len(w.fires) == 0 {
		w.flushAt = time.Time{}
	}
}

func (w *r3world) run(until time.Time) {
	for w.true_.Before(until) {
		w.step()
	}
}

type r3result struct {
	mails, maxDay, digests, dup, untold int
	worst                               time.Duration
	worstPlace                          string
	resolvedMails                       int
	canaries                            int // mails that say anything of the canary
}

// judge: for every touch the first mail that arrived after it and names it.
func (w *r3world) judge() r3result {
	var r r3result
	r.mails = len(w.mails)
	day, dig := map[string]int{}, map[string]int{}
	seen := map[string]int{}
	for _, m := range w.mails {
		d := m.at.In(w.cfg.Loc).Format("2006-01-02")
		day[d]++
		r.maxDay = max(r.maxDay, day[d])
		if strings.HasPrefix(m.subject, "[digest]") {
			dig[d]++
			r.digests = max(r.digests, dig[d])
		}
		if strings.HasPrefix(m.subject, "[resolved]") {
			r.resolvedMails++
		}
		if strings.Contains(m.subject+m.body, "anary") {
			r.canaries++
		}
		b, _, _ := strings.Cut(m.body, "\n--\n")
		if seen[m.subject+b]++; seen[m.subject+b] > 1 {
			r.dup++
		}
	}
	for _, e := range w.touches {
		ok := false
		for _, m := range w.mails {
			if !m.at.Before(e.at) && strings.Contains(m.body, "<"+e.place+">") {
				if d := m.at.Sub(e.at); d > r.worst {
					r.worst, r.worstPlace = d, e.place
				}
				ok = true
				break
			}
		}
		if !ok {
			r.untold++
			if len(w.errs) < 5 {
				w.errs = append(w.errs, e.place+"@"+e.at.In(w.cfg.Loc).Format("02 15:04"))
			}
		}
	}
	return r
}

func r3day(h, m int) time.Time {
	loc, _ := time.LoadLocation("America/Chicago")
	return time.Date(2027, 1, 12, h, m, 0, 0, loc)
}

func r3places(n int, from time.Time, every time.Duration) []r3ep {
	var out []r3ep
	for i := 0; i < n; i++ {
		out = append(out, r3ep{fmt.Sprintf("d%03d", i), from.Add(time.Duration(i) * every)})
	}
	return out
}

// A state and the longest a touch may wait in it. Never told is no bound.
type r3state struct {
	name string
	set  func(w *r3world)
	most time.Duration
}

func r3states() []r3state {
	after := func(h int) time.Time { return r3day(0, 0).Add(time.Duration(h) * time.Hour) }
	relayFor := func(k r3relay, from, to int) func(w *r3world) {
		return func(w *r3world) {
			w.relay = func(at time.Time) r3relay {
				if !at.Before(after(from)) && at.Before(after(to)) {
					return k
				}
				return r3ok
			}
		}
	}
	clock := func(from, to, step time.Duration) func(w *r3world) {
		return func(w *r3world) {
			w.extra = func(w *r3world) {
				s := w.touches[0].at
				w.skew = 0
				if w.true_.After(s.Add(from)) && w.true_.Before(s.Add(to)) {
					w.skew = step
				}
				// A digest goes every day: a clock that says it is tomorrow
				// afternoon makes one, and that day then has none.
				w.twoADay = step > 0
			}
		}
	}
	crash := func(kind int) func(w *r3world) {
		return func(w *r3world) {
			w.crash = func(n int) int {
				if n <= 3 {
					return kind
				}
				return 0
			}
		}
	}
	const inside = time.Hour + 2*time.Minute // the hourly mail, whatever else goes on
	return []r3state{
		{"all up", func(w *r3world) {}, inside},
		{"the relay refuses for 12 hours", relayFor(r3refuse, 8, 20), 10*time.Hour + 5*time.Minute},
		{"the relay refuses for 3 days", relayFor(r3refuse, 8, 80), 70*time.Hour + 5*time.Minute},
		{"the relay loses all for 12 hours", relayFor(r3lost, 8, 20), 10*time.Hour + 4*time.Hour + 5*time.Minute},
		{"the relay loses all for 3 days", relayFor(r3lost, 8, 80), 70*time.Hour + 4*time.Hour + 5*time.Minute},
		{"the relay loses all for 7 days", relayFor(r3lost, 8, 176), 166*time.Hour + 4*time.Hour + 5*time.Minute},
		{"the relay delivers and does not answer for 12 hours", relayFor(r3ghost, 8, 20), inside},
		{"the relay delivers and does not answer for 3 days", relayFor(r3ghost, 8, 80), inside},
		{"the relay is slow", relayFor(r3slow, 0, 300), inside},
		{"west is off from 22 to 07 each night", func(w *r3world) {
			w.westUp = func(at time.Time) bool { h := at.In(w.cfg.Loc).Hour(); return h >= 7 && h < 22 }
		}, 9*time.Hour + 15*time.Minute},
		{"west goes off 40 seconds after the first touch, for a night", func(w *r3world) {
			w.westUp = func(at time.Time) bool {
				return at.Before(w.touches[0].at.Add(40*time.Second)) || at.After(w.touches[0].at.Add(9*time.Hour))
			}
		}, 9*time.Hour + 15*time.Minute},
		{"other mail has spent the caps", func(w *r3world) {
			w.boot()
			w.m.st.Day, w.m.st.Sent = "2027-01-12", 6
			_ = w.m.save()
			w.m = nil
		}, inside},
		{"the process dies before the relay in its first three sends", crash(1), 2*time.Hour + 5*time.Minute},
		{"the process dies after the relay's yes in its first three sends", crash(2), inside},
		{"the clock a day ahead for ten minutes around the first touch", clock(-time.Minute, 10*time.Minute, 24*time.Hour), inside},
		{"the clock thirty days ahead for ten minutes around the first touch", clock(-time.Minute, 10*time.Minute, 720*time.Hour), inside},
		{"the clock a day behind from ten minutes after the first touch", clock(10*time.Minute, 10000*time.Hour, -24*time.Hour), inside},
	}
}

func TestEveryTouchIsToldByAnAlertmanagerThatKeepsItsLog(t *testing.T) {
	loads := []struct {
		name    string
		touches func() []r3ep
	}{
		{"one", func() []r3ep { return r3places(1, r3day(10, 0), 0) }},
		{"one place twice, 5 h apart", func() []r3ep { return []r3ep{{"d000", r3day(10, 0)}, {"d000", r3day(15, 0)}} }},
		{"one place at 21:58 and at 08:30", func() []r3ep { return []r3ep{{"d000", r3day(21, 58)}, {"d000", r3day(24+8, 30)}} }},
		{"100 places, one a minute", func() []r3ep { return r3places(100, r3day(10, 0), time.Minute) }},
		{"100 places, one in 7 minutes from 21:00", func() []r3ep { return r3places(100, r3day(21, 0), 7*time.Minute) }},
	}
	table := make([][]string, len(r3states()))
	t.Run("states", func(t *testing.T) {
		for i, s := range r3states() {
			table[i] = make([]string, len(loads))
			for j, l := range loads {
				// A plain run takes a part of them: the outages of days
				// and most of the floods are MAILER_SIM_ALL=1's.
				if os.Getenv("MAILER_SIM_ALL") == "" && (j == 0 || s.most > 24*time.Hour || (j >= 3 && (i+j)%9 != 0) || (j < 3 && (i+j)%2 != 0)) {
					continue
				}
				if raceDetector && (j >= 3 || i%4 != 0) {
					continue // without it they all run (simulated)
				}
				t.Run(s.name+"/"+l.name, func(t *testing.T) {
					t.Parallel()
					w := r3new(t, r3day(0, 0))
					w.touches = l.touches()
					s.set(w)
					days := 4
					switch {
					case s.most > 72*time.Hour:
						days = 9
					case os.Getenv("MAILER_SIM_ALL") == "":
						days = 2
					}
					w.run(r3day(0, 0).Add(time.Duration(days) * 24 * time.Hour))
					r := w.judge()
					most := 1
					if w.twoADay || s.name == "the process dies after the relay's yes in its first three sends" {
						// A digest whose send left no outcome is tried once more
						// (digestTriesMax), and now one goes on the first day.
						most = 2
					}
					if r.canaries > 0 && !w.twoADay { // under a clock a day ahead the last canary is a day old
						t.Errorf("%d mails speak of the canary", r.canaries)
					}
					if r.untold > 0 || r.digests > most || r.resolvedMails > 0 || r.worst > s.most || r.maxDay > 6+4+24 {
						t.Errorf("%d never told %v, the slowest %s (%s; at most %s), %d mails on the worst day, %d digests on one, %d all-clears by mail",
							r.untold, w.errs, r.worst.Round(time.Second), r.worstPlace, s.most, r.maxDay, r.digests, r.resolvedMails)
					}
					table[i][j] = fmt.Sprintf("| %s | %s | %d | %d | %d | %d | %d | %s |\n", s.name, l.name, r.mails, r.maxDay, r.digests, r.dup, r.untold, r.worst.Round(time.Second))
				})
			}
		}
	})
	if f := os.Getenv("MAILER_SIM_AM_TABLE"); f != "" {
		b := "| State | Touches | Mails (4 days; 9 for the outages past 3) | Most a day | Digests a day | Same words again | Never told | Slowest |\n|---|---|---|---|---|---|---|---|\n"
		for _, rows := range table {
			b += strings.Join(rows, "")
		}
		if err := os.WriteFile(f, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func r3count(w *r3world, sub string) (n int, first time.Time) {
	for _, m := range w.mails {
		if strings.Contains(m.subject+"\n"+m.body, sub) {
			if n == 0 {
				first = m.at
			}
			n++
		}
	}
	return n, first
}

// H1. West's ordinary night: touched, told, off before the end was handed
// over; touched again in the morning under 12 h after the mail. Alertmanager
// v0.34.2 finds "firing" in its log, says nothing, and two minutes later
// hands over the end alone.
func TestATouchHandedOverOnlyAsEndedIsTold(t *testing.T) {
	t.Parallel()
	for _, first := range []time.Time{r3day(22, 58), r3day(21, 58)} {
		for _, second := range []time.Time{r3day(24+7, 30), r3day(24+8, 30), r3day(24+9, 35), r3day(24+12, 0)} {
			w := r3new(t, r3day(20, 0))
			off, on := first.Add(time.Minute), r3day(24+7, 0)
			w.westUp = func(at time.Time) bool { return at.Before(off) || !at.Before(on) }
			w.touches = []r3ep{{"web", first}, {"web", second}}
			w.run(r3day(24*4, 0))
			var at []time.Time
			for _, m := range w.mails {
				if strings.HasPrefix(m.subject, "[page]") {
					at = append(at, m.at)
				}
			}
			if len(at) != 2 || at[1].Before(second) || at[1].Sub(second) > 4*time.Minute {
				t.Errorf("touched %s and %s: pages at %v", first.Format("02 15:04"), second.Format("02 15:04"), at)
			}
		}
	}
	// The mail says that it is over, and an end already told of is no news.
	x := newStory(t)
	began := x.c.t.Add(-2 * time.Minute)
	for range 3 {
		if err := x.m.Page(Webhook{Version: "4", Alerts: []Alert{x.alert("resolved", "web", began)}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := subjects(x.f); len(got) != 1 || !strings.HasSuffix(got[0], ": fired 09:58, has ended") {
		t.Errorf("%q", got)
	}
}

// H2. A stranger keeps one kind of east's traffic alarm firing; east speaking
// out begins beside it and is told by its own name.
func TestAKindThatKeepsFiringHidesNoOther(t *testing.T) {
	t.Parallel()
	for _, flood := range []bool{false, true} {
		w := r3new(t, r3day(8, 0))
		for at := r3day(10, 0); at.Before(r3day(10, 0).Add(24 * time.Hour)); at = at.Add(time.Minute) {
			w.touches = append(w.touches, r3ep{"EastTrafficUnexpected/probe_in", at})
		}
		out := r3day(12, 0)
		w.touches = append(w.touches, r3ep{"EastTrafficUnexpected/unexpected_out", out})
		if flood { // and touches decoys, a new one every 20 minutes
			w.touches = append(w.touches, r3places(60, r3day(10, 30), 20*time.Minute)...)
		}
		w.run(r3day(8, 0).Add(2 * 24 * time.Hour))
		n, first := r3count(w, "<EastTrafficUnexpected/unexpected_out>")
		most := time.Minute
		if flood {
			most = time.Hour + 2*time.Minute
		}
		if n == 0 || first.Sub(out) > most {
			t.Errorf("flood %t: named in %d of %d mails, first after %s", flood, n, len(w.mails), first.Sub(out))
		}
	}
	// A kind that no configured label tells apart waits for its key's hour at
	// most, and is not lost behind the one that fires.
	x := newStory(t)
	x.m.cfg.ImmediateKeyLabels = []string{"host"}
	_ = x.fires("web")
	x.to(onDay(25, 10, 10))
	_ = x.fires("db")
	x.to(onDay(25, 11, 2))
	x.wantTold("db", onDay(25, 10, 10), 52*time.Minute)
}

// M1. Tickets are open; a stranger touches decoys in the small hours, every
// night. The day's one digest goes all the same.
func TestTouchesDoNotSwitchTheDigestOff(t *testing.T) {
	t.Parallel()
	for _, perNight := range []int{0, 5, 9} {
		w := r3new(t, r3day(0, 0))
		const days = 4
		for d := range days {
			for i := range perNight {
				w.touches = append(w.touches, r3ep{fmt.Sprintf("d%03d", i), r3day(0, 5).Add(time.Duration(d)*24*time.Hour + time.Duration(i)*20*time.Minute)})
			}
		}
		w.extra = func(w *r3world) {
			if w.m != nil && w.true_.Sub(r3day(0, 0))%time.Hour == 0 {
				_ = w.m.Ticket(Webhook{Alerts: []Alert{{Status: "firing", Labels: map[string]string{"alertname": "AIDEChangeDetected"}, StartsAt: r3day(0, 0), Annotations: map[string]string{"summary": "AIDE-TICKET"}}}})
			}
		}
		w.run(r3day(0, 0).Add(days * 24 * time.Hour))
		digests, _ := r3count(w, "[digest]")
		if named, _ := r3count(w, "AIDE-TICKET"); digests != days || named != days || w.judge().digests != 1 {
			t.Errorf("%d touches a night: %d digests in %d days, the open ticket in %d", perNight, digests, days, named)
		}
		for _, m := range w.mails {
			if strings.HasPrefix(m.subject, "[digest]") && m.at.In(w.cfg.Loc).Format("15:04") != "12:00" {
				t.Errorf("a digest at %s, want 12:00 (Stevie, 2026-12-26)", m.at.In(w.cfg.Loc).Format("15:04"))
			}
		}
	}
}

// The most mail a stranger can cause: the caps, the allowance, one an hour
// and the digest.
func TestTheMostAStrangerCanCause(t *testing.T) {
	t.Parallel()
	for _, every := range []time.Duration{2 * time.Minute, 30 * time.Minute} {
		w := r3new(t, r3day(0, 0))
		i := 0
		for at := r3day(0, 1); at.Before(r3day(0, 0).Add(3 * 24 * time.Hour)); at = at.Add(every) {
			w.touches = append(w.touches, r3ep{fmt.Sprintf("d%03d", i%12), at})
			i++
		}
		w.run(r3day(0, 0).Add(4 * 24 * time.Hour))
		r := w.judge()
		if r.untold > 0 || r.maxDay > 6+4+24+1 || r.digests > 1 || r.resolvedMails > 0 {
			t.Errorf("12 decoys, a touch every %s: %+v", every, r)
		}
		t.Logf("12 decoys, a touch every %s for 3 days: most a day %d, slowest %s", every, r.maxDay, r.worst.Round(time.Second))
	}
}

// L2. How long after a relay that never answered is mended a touch is told.
func TestAMendedRelayIsFoundWithinFourHours(t *testing.T) {
	t.Parallel()
	for _, h := range []int{2, 12, 24, 72} {
		for _, k := range []r3relay{r3lost, r3refuse} {
			w := r3new(t, r3day(13, 0)) // after the day's digest, which would find it too
			w.touches = r3places(1, r3day(14, 0), 0)
			mend := r3day(13, 30).Add(time.Duration(h)*time.Hour + 7*time.Minute)
			w.relay = func(at time.Time) r3relay {
				if at.After(r3day(13, 30)) && at.Before(mend) {
					return k
				}
				return r3ok
			}
			w.run(mend.Add(24 * time.Hour))
			n, first := r3count(w, "<d000>")
			most := 2 * time.Minute
			if k == r3lost {
				most = longestWait*time.Hour + 2*time.Minute
			}
			if n == 0 || first.Sub(mend) > most {
				t.Errorf("relay kind %d for %dh: told %s after it was mended", k, h, first.Sub(mend))
			}
		}
	}
}

// L5. The state the version on west writes: a name that fires, and nothing of
// its alerts. The alert is not told a second time and not said to have ended.
func TestTheStateOfTheVersionBefore(t *testing.T) {
	w := r3new(t, r3day(8, 0))
	old := map[string]any{"day": "2027-01-12", "sent": 1, "tickets": map[string]any{}, "page_firing": []string{"HoneypotTouched{host=east,decoy=web}"},
		"page_mailed_at": r3day(7, 0), "pipeline_last": r3day(7, 59), "last_digest": "2027-01-12", "resolved": nil, "outbox": nil}
	b, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.dir, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	for at := r3day(6, 59); at.Before(r3day(18, 0)); at = at.Add(time.Minute) {
		w.touches = append(w.touches, r3ep{"web", at})
	}
	w.hasLog, w.logF, w.logAt = true, map[string]bool{"web": true}, r3day(7, 0)
	a := r3alert("web", r3day(6, 59))
	w.fires["web"] = &a
	w.flushAt, w.wasUp = r3day(8, 0), true
	w.run(r3day(18, 0))
	if n := len(w.mails); n != 0 {
		t.Errorf("%d mails about an alert the version before told of: %q", n, w.mails[0].subject)
	}
	if r := strings.Join(w.m.st.Resolved, "\n"); r != "" {
		t.Errorf("it still fires, and the digest will say %q", r)
	}
	w.touches = append(w.touches, r3ep{"web", r3day(20, 0)})
	w.left = nil
	w.run(r3day(21, 0))
	if n, _ := r3count(w, "<web>"); n != 1 {
		t.Errorf("a new touch after it: named in %d mails, want 1", n)
	}
}

// Every place the process can die in, for one touch: before and after each
// write and at each send, by dying at the nth look at the clock.
func TestATouchOutlivesADeathAnywhere(t *testing.T) {
	t.Parallel()
	for _, rel := range []r3relay{r3ok, r3refuse, r3lost} {
		died := 0
		for n := 1; n < 60; n++ {
			w := r3new(t, r3day(9, 50))
			w.touches = r3places(1, r3day(10, 0), 0)
			w.relay = func(at time.Time) r3relay {
				if at.Before(r3day(10, 20)) {
					return rel
				}
				return r3ok
			}
			armed, left := false, n
			w.extra = func(w *r3world) {
				if !armed && w.true_.After(r3day(10, 0)) && w.m != nil {
					armed = true
					inner := w.m.now
					w.m.now = func() time.Time {
						if left--; left == 0 {
							panic(r3crash{})
						}
						return inner()
					}
				}
			}
			w.run(r3day(13, 0))
			r, pages := w.judge(), 0
			for _, m := range w.mails {
				if strings.HasPrefix(m.subject, "[page]") {
					pages++
				}
			}
			if r.untold > 0 || r.worst > time.Hour+5*time.Minute || pages > 2 {
				t.Errorf("relay kind %d, dead at look %d: %+v, %d pages", rel, n, r, pages)
			}
			if left <= 0 {
				died++
			}
		}
		if died < 20 {
			t.Errorf("relay kind %d: %d deaths of 59, too few to say anything", rel, died)
		}
	}
}

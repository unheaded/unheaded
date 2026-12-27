// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/expectations"
)

// What a row is after a cycle. The first four are judged; the beat counts
// them as checked. The others say why the warden did not look.
const (
	statePresent = "present"
	stateMissing = "missing"
	stateUnknown = "unknown" // could not be read: never counted as present
	stateManual  = "manual"  // started by hand and not started: the beat's "waiting"

	statePlanned   = "planned"
	stateWaived    = "waived"
	stateGap       = "gap"
	stateOff       = "off"       // its module's switch is off
	stateElsewhere = "elsewhere" // judged by a rule, the mailer or CI, not by a warden
)

// states is every value of the state label, in the order they are written.
var states = []string{statePresent, stateMissing, stateUnknown, stateManual, statePlanned, stateWaived, stateGap, stateOff, stateElsewhere}

// verdict is what one look at one row found.
type verdict struct {
	state  string
	reason string
}

func present(reason string) verdict { return verdict{statePresent, reason} }
func manual(reason string) verdict  { return verdict{stateManual, reason} }
func missingf(format string, a ...any) verdict {
	return verdict{stateMissing, fmt.Sprintf(format, a...)}
}
func unknownf(format string, a ...any) verdict {
	return verdict{stateUnknown, fmt.Sprintf(format, a...)}
}

// outcome is one row after a cycle, as the status file holds it.
type outcome struct {
	Signal string `json:"signal"`
	Kind   string `json:"kind"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Since  int64  `json:"since,omitempty"` // missing: when the warden first saw it, Unix seconds
	// Module, on a row that is off: the module whose switch took it away. It
	// is the registry's own name for it, so a reader that leaves the reason
	// alone (the collector's probe) still knows why the row was not looked at.
	Module string `json:"module,omitempty"`
}

// snapshot is one finished cycle.
type snapshot struct {
	Host    string         `json:"host"`
	BootID  string         `json:"boot_id"`
	Started int64          `json:"started"`
	Ended   int64          `json:"ended"`
	Counts  map[string]int `json:"counts"`
	// StateRefused says that the state file found at the start was not
	// trusted: first-seen times and hours up began anew.
	StateRefused bool `json:"state_refused"`
	// StateFound says that a state file was found at the start and taken.
	// Without one, first-seen times and hours up began at the first look: a
	// first start and a file somebody deleted look alike.
	StateFound bool      `json:"state_found"`
	Rows       []outcome `json:"rows"`

	// aborted: the warden was told to stop while it was reading. Nothing was
	// judged and nothing may be written down: what a cancelled request did
	// not answer says nothing about the host.
	aborted bool
	// registry names the rows this cycle went through (File.WardenHash), for
	// the beat.
	registry string
}

// world is what one cycle read of the host, before any row is judged.
type world struct {
	now    int64
	boot   string
	booted int64
	// bootErr is set when the boot id or the boot time could not be read:
	// hours up cannot be counted then.
	bootErr string

	units, timers, services, pulls             map[string]unitState
	unitsErr, timersErr, servicesErr, pullsErr string

	hostState, userUnits textfile
	modules              map[string]bool // false: the switch is off
	answers              map[fetch]httpAnswer
}

// warden is one host's watcher.
type warden struct {
	cfg  config
	file *expectations.File
	plan []item
	log  zerolog.Logger

	systemctl systemctlFunc
	get       func(ctx context.Context, f fetch, want map[string]bool) httpAnswer
	now       func() time.Time
	bootInfo  func() (id string, booted int64, err error)

	// stat, readText and lxdEvents are the three reads of the host's files
	// that a row may hang on, each behind bounded().
	stat     func(root, rel string) (fs.FileInfo, error)
	readText func(dir, name string, max int64) ([]byte, fs.FileInfo, error)

	records      map[string]*record
	stateRefused bool
	stateFound   bool
	saveFailed   bool

	// stuck names the reads that have not come back: none of them is begun
	// a second time while the first still hangs.
	stuckMu sync.Mutex
	stuck   map[string]bool

	// beats is where a finished cycle is told to the mailers (beat.go); nil
	// while --beat-to names none.
	beats beatSender
	// beater is the same sender when it is this program's own: run() starts it
	// and has it say goodbye.
	beater *beater
}

// cycle looks at every row once and settles what it saw against what it
// knew: streaks, first-seen times, hours up.
func (w *warden) cycle(ctx context.Context) snapshot {
	started := w.now()
	wd := w.read(ctx, started.Unix())
	snap := snapshot{Host: w.cfg.host, BootID: wd.boot, Started: wd.now, Counts: map[string]int{}, StateRefused: w.stateRefused, StateFound: w.stateFound,
		registry: w.file.WardenHash(w.cfg.host)}
	if errors.Is(ctx.Err(), context.Canceled) {
		snap.aborted = true
		return snap
	}
	for _, s := range states {
		snap.Counts[s] = 0
	}
	for _, it := range w.plan {
		o := outcome{Signal: it.row.Signal, Kind: it.row.Kind}
		rec := w.records[it.row.Signal]
		switch {
		case it.disposition != "":
			o.State, o.Reason = it.disposition, it.why
		case it.row.Module != "" && !wd.modules[it.row.Module]:
			o.State, o.Reason, o.Module = stateOff, "the switch of module "+it.row.Module+" is off", it.row.Module
			if rec != nil && rec.Since != 0 {
				w.log.Info().Str("signal", o.Signal).Str("kind", o.Kind).Int64("since", rec.Since).Msg("finding cleared: its module was switched off")
				rec.Since, rec.Good = 0, 0
			}
			if rec != nil { // what was counted while it was on is not counted on when it is on again
				rec.Unknown, rec.Calm, rec.Streak = 0, 0, 0
			}
		default:
			if rec == nil {
				rec = &record{}
				w.records[it.row.Signal] = rec
			}
			o.State, o.Reason, o.Since = w.settle(it.row, rec, w.judge(ctx, wd, it, rec), wd.now)
		}
		o.Reason = reduce(o.Reason, maxReason) // the one way into the status file
		snap.Counts[o.State]++
		snap.Rows = append(snap.Rows, o)
	}
	snap.Ended = w.now().Unix()
	return snap
}

// judge is one look at one row.
func (w *warden) judge(ctx context.Context, wd *world, it item, rec *record) verdict {
	switch it.via {
	case viaUnit:
		return w.unit(wd, it.row, rec)
	case viaTimer:
		return w.timer(wd, it.row, rec)
	case viaUserUnit:
		return w.userUnit(wd, it.row)
	case viaUserTimer:
		return w.userTimer(wd, it.row, rec)
	case viaContainer:
		return w.container(wd, it.row, rec)
	case viaLXD:
		return w.lxd(ctx, it.row)
	case viaFile:
		return w.fileRow(ctx, wd, it, rec)
	case viaReady:
		return w.ready(wd, it.row, rec)
	case viaPage:
		return w.page(wd, it.row)
	case viaScrape:
		return w.scrape(wd, it.row)
	case viaRelay:
		return w.relay(wd, it.row, rec)
	case viaJob:
		return w.job(wd, it.row)
	}
	// buildPlan refuses a row with no evaluator, so this is a defect; it is
	// said as loudly as a row can say anything.
	return missingf("the warden has no evaluator for it")
}

// settle turns a look into the row's state. What could not be read for longer
// than the row's window is missing. A finding keeps the time it was first
// seen, and closes only after clearAfter good cycles in a row: one good look
// between two bad ones is not a recovery.
func (w *warden) settle(r expectations.Row, rec *record, v verdict, now int64) (state, reason string, since int64) {
	v.reason = reduce(v.reason, maxReason) // before it reaches the journal
	switch {
	case v.state == stateUnknown:
		rec.Calm = 0
		if rec.Unknown == 0 || rec.Unknown > now {
			rec.Unknown = now
		}
		if time.Duration(now-rec.Unknown)*time.Second > r.MaxSilence.Duration() {
			v = missingf("could not be read for longer than %s: %s", r.MaxSilence, v.reason)
		}
	case rec.Unknown != 0:
		// One look that could be read does not end the count: a thing that is
		// unreadable two looks of every three would never be missing.
		if rec.Calm++; rec.Calm >= w.cfg.clearAfter {
			rec.Unknown, rec.Calm = 0, 0
		}
	}
	switch {
	case v.state == stateMissing:
		rec.Good = 0
		if rec.Since == 0 {
			rec.Since = now
			w.log.Warn().Str("signal", r.Signal).Str("kind", r.Kind).Str("reason", v.reason).Int64("since", now).Msg("finding opened")
		}
	case rec.Since == 0:
	case v.state == stateUnknown:
		rec.Good = 0
		v = missingf("was missing, and now cannot be read: %s", v.reason)
	default: // present, or waiting for a hand: good
		rec.Good++
		if rec.Good < w.cfg.clearAfter {
			v = missingf("was missing; good for %d of %d cycles", rec.Good, w.cfg.clearAfter)
			break
		}
		w.log.Info().Str("signal", r.Signal).Str("kind", r.Kind).Int64("since", rec.Since).Msg("finding cleared")
		rec.Since, rec.Good = 0, 0
	}
	return v.state, v.reason, rec.Since
}

// late reports whether a row has been silent for longer than it may. run is
// the last run or the last line the host itself can name, 0 when it names
// none. A run that lies ahead of now by more than the clock skew is not
// believed (ahead): a time to come never grows old, and the row that took it
// would be present without end. By the wall clock with a run that is known,
// that run is all there is to it. Otherwise the record on disk carries the
// last run and the hours up since across restarts and boots
// (expectations.Seen), and File.Late has the hard end.
func (w *warden) late(wd *world, r expectations.Row, rec *record, run int64) (late, ahead bool) {
	if run < 0 || run-wd.now > int64(w.cfg.clockSkew/time.Second) {
		run, ahead = 0, true
	}
	if run > 0 {
		rec.Named = true
	}
	if r.Clock != expectations.ClockHostUp && run > 0 {
		rec.Seen = &expectations.Seen{Last: min(run, wd.now), At: wd.now, Boot: wd.boot}
		return w.file.Late(r, *rec.Seen, wd.now), ahead
	}
	var s expectations.Seen
	if rec.Seen != nil {
		s = *rec.Seen
	}
	s = s.Next(wd.now, run, wd.boot, wd.booted)
	rec.Seen = &s
	return w.file.Late(r, s, wd.now), ahead
}

// asTime reads a time a file or a service gives as a number: whole seconds,
// 0 for never. What is no number, below zero or past any date is a time to
// come as far as the warden is concerned: late() refuses it.
func asTime(v float64) int64 {
	if !(v >= 0 && v < 1e11) {
		return 1 << 62
	}
	return int64(v)
}

// bounded runs one read of the host's files and waits for it no longer than
// --read-timeout, or the end of the cycle. A read that has not come back is
// left behind, its row is cut and says so, and the cycle goes on: one file on
// a dead mount cannot stall every row. While a read still hangs, the same
// read is not begun again.
func bounded[T any](ctx context.Context, w *warden, key string, read func() T) (T, bool) {
	var zero T
	w.stuckMu.Lock()
	if w.stuck == nil {
		w.stuck = map[string]bool{}
	}
	if w.stuck[key] {
		w.stuckMu.Unlock()
		return zero, false
	}
	w.stuck[key] = true
	w.stuckMu.Unlock()
	done := make(chan T, 1)
	go func() {
		v := read()
		w.stuckMu.Lock()
		delete(w.stuck, key)
		w.stuckMu.Unlock()
		done <- v
	}()
	t := time.NewTimer(w.cfg.readTimeout)
	defer t.Stop()
	select {
	case v := <-done:
		return v, true
	case <-t.C:
	case <-ctx.Done():
	}
	return zero, false
}

// cut is the reason of a row whose read did not come back.
func (w *warden) cut(what string) string {
	return fmt.Sprintf("cut: reading %s did not end within %s, or the cycle's time was spent", what, w.cfg.readTimeout)
}

// maxReason bounds a reason: it goes into the status file and the journal.
const maxReason = 160

// reduce cuts text to [a-z0-9 _.:-], at most n characters of it. Everything a
// row's reason holds, the warden's own words and what the host or a probed
// service said, goes through it before it reaches the status file or the
// journal.
func reduce(s string, n int) string {
	var b strings.Builder
	space := false
	for _, c := range strings.ToLower(s) {
		if b.Len() >= n {
			break
		}
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == ':' || c == '-' {
			if space && b.Len() > 0 && b.Len() < n-1 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(c)
			continue
		}
		space = true
	}
	return b.String()
}

// ago writes a length of time for a person.
func ago(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	switch {
	case d < 0:
		return "0m"
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

// read takes everything a cycle needs from the host: one call of systemctl a
// list, each textfile once, each address once.
func (w *warden) read(ctx context.Context, now int64) *world {
	wd := &world{now: now, modules: map[string]bool{}, answers: map[fetch]httpAnswer{}}
	type bootInfo struct {
		id     string
		booted int64
		err    error
	}
	if b, ok := bounded(ctx, w, "proc", func() bootInfo { id, at, err := w.bootInfo(); return bootInfo{id, at, err} }); !ok || b.err != nil {
		wd.bootErr = "this boot's id and time could not be read"
	} else {
		wd.boot, wd.booted = b.id, b.booted
	}
	var units, timers []string
	needHost, needUser := false, false
	for _, it := range w.plan {
		if it.disposition != "" {
			continue
		}
		if m := it.row.Module; m != "" {
			if _, done := wd.modules[m]; !done {
				// A switch that cannot be read in time says nothing: the rows are owed.
				on, ok := bounded(ctx, w, "module "+m, func() bool { return w.moduleOn(m) })
				wd.modules[m] = on || !ok
			}
		}
		switch it.via {
		case viaUnit:
			units = append(units, it.row.Match)
		case viaTimer:
			timers = append(timers, it.row.Match)
		case viaContainer:
			needHost = true
		case viaUserUnit, viaUserTimer:
			needUser = true
		}
	}
	if len(units) > 0 {
		wd.units, wd.unitsErr = w.show(ctx, unitArgv, units)
		var static []string
		for _, it := range w.plan {
			if it.via == viaUnit && it.row.Boot == expectations.BootEnabled && wd.units[it.row.Match].file == "static" {
				static = append(static, it.row.Match)
			}
		}
		if len(static) > 0 {
			wd.pulls, wd.pullsErr = w.show(ctx, pulledArgv, static)
		}
	}
	if len(timers) > 0 {
		wd.timers, wd.timersErr = w.show(ctx, timerArgv, timers)
		var services []string
		for _, t := range timers {
			if s := wd.timers[t].unit; s != "" {
				services = append(services, s)
			}
		}
		if len(services) > 0 {
			wd.services, wd.servicesErr = w.show(ctx, serviceArgv, services)
		}
	}
	text := func(name string, maxAge time.Duration, want map[string]bool, uid uint32) textfile {
		t, ok := bounded(ctx, w, name, func() textfile { return w.textfile(name, maxAge, now, want, uid) })
		if !ok {
			return textfile{err: w.cut(name)}
		}
		return t
	}
	if needHost {
		wd.hostState = text(w.cfg.hostState, w.cfg.hostStateMaxAge, hostStateSeries, w.cfg.hostStateUID)
	}
	if needUser {
		wd.userUnits = text(w.cfg.userUnits, w.cfg.userUnitsMaxAge, userUnitSeries, w.cfg.userUnitsUID)
	}
	w.fetchAll(ctx, wd)
	return wd
}

// fetchAll asks every address a row of this cycle needs, each once, a few at
// a time, and keeps of each answer only the series a row reads. When the
// cycle's time is spent, get sends nothing more and says so (cut): its rows
// were not asked, and not known is not "no answer".
func (w *warden) fetchAll(ctx context.Context, wd *world) {
	var todo []fetch
	want := map[fetch]map[string]bool{}
	for _, it := range w.plan {
		if it.disposition != "" || (it.row.Module != "" && !wd.modules[it.row.Module]) {
			continue
		}
		f, series, ok := w.fetchOf(wd, it)
		if !ok {
			continue
		}
		if want[f] == nil {
			want[f] = map[string]bool{}
			todo = append(todo, f)
		}
		for _, name := range series {
			want[f][name] = true
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, w.cfg.probes)
	for _, f := range todo {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			a := w.get(ctx, f, want[f])
			mu.Lock()
			wd.answers[f] = a
			mu.Unlock()
			<-slots
		}()
	}
	wg.Wait()
}

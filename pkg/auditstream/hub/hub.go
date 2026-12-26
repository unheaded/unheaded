// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package hub is the sending program of the audit stream (ADR-167) without its
// settings: the taps write one stream, full; a second one, made from it by a
// filter, has numbers and a chain of its own; each goes to its receiver.
package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/send"
	"unheaded/pkg/auditstream/spool"
	"unheaded/pkg/auditstream/tap"
)

// Filter is what the second stream gets of the first.
type Filter struct {
	Sources []string `json:"sources"` // every line of these
	Units   []string `json:"units"`   // and the journal's login decisions of these services
}

func (f *Filter) takes(l *auditstream.Line) bool {
	if o := l.Own(); o != nil {
		return o.Kind == auditstream.KindLost && slices.Contains(f.Sources, o.Source)
	}
	if slices.Contains(f.Sources, l.Source) {
		return true
	}
	return l.Source == tap.SourceJournal && slices.Contains(f.Units, tap.UnitOfDecision(l.Data))
}

// Road is a stream and how it leaves.
type Road struct {
	Spool *spool.Spool
	Send  *send.Sender // nil: it has no receiver yet and waits on this disk
}

// Hub runs the taps and the roads.
type Hub struct {
	Sender string // the first part of the streams' names
	Taps   []tap.Tap
	Slow   map[string]bool // taps that may not use the spool's reserve
	Full   Road
	Part   *Road // the second stream; nil for none
	Filter Filter
	Key    *auditstream.Key
	Log    func(string)
	Now    func() time.Time

	Table, TableError string // for the start lines

	Booted     time.Time
	HostEnding func() bool   // whether the host is going down
	Beat       time.Duration // DefaultBeat when 0
	Away       time.Duration // a beat when no receiver is there; DefaultAway when 0
	Farewell   time.Duration // how long a goodbye may take; DefaultFarewell when 0
	Pause      time.Duration // before a tap that failed or waits is tried again; DefaultPause when 0

	// placing is held while a tap's records are written and its place moves on,
	// and while a beat says the places: one that said an older place after the
	// records would have them read again.
	placing sync.Mutex

	mu      sync.Mutex
	places  map[string]string
	waiting map[string]time.Time
	told    map[string]time.Time // when it was last said that a tap waits
	failing map[string]string
	read    map[string]int64 // records put in the spool, by tap
	lost    map[string]int64
	dropped int64 // lines of full the second stream had no room for
	pending drop

	// derive is held while a line of full becomes one of part, and while full
	// begins a new life.
	derive sync.Mutex
	cursor *spool.Cursor
	made   auditstream.Head // the last line of full that was looked at
}

type drop struct {
	count    int64
	from, to auditstream.Head
}

// Defaults of a Hub.
const (
	DefaultBeat     = time.Minute
	DefaultAway     = time.Hour
	DefaultFarewell = 10 * time.Second
	DefaultPause    = time.Second

	placeFull   = "full"
	deriveBytes = 256 << 10
)

func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Renew gives full a new life. What of the old one the second stream has not
// seen is brought there first, so that nothing is there twice.
func (h *Hub) Renew(why string, had *auditstream.Head) error {
	if h.Part == nil {
		return h.Full.Spool.Renew(why, had)
	}
	h.derive.Lock()
	defer h.derive.Unlock()
	whole := h.drain() == nil
	if err := h.Full.Spool.Renew(why, had); err != nil {
		return err
	}
	h.cursor = h.Full.Spool.Oldest()
	if whole {
		return h.pass()
	}
	return nil
}

// pass steps over the lines of a new life that the old one had.
func (h *Hub) pass() error {
	first, err := h.cursor.Next(1)
	if err != nil || len(first) == 0 {
		return err
	}
	h.made = first[0].Head()
	o := first[0].Own()
	if o == nil {
		return nil
	}
	for h.made.N <= o.Again {
		got, err := h.cursor.Next(1)
		if err != nil {
			return err
		}
		if len(got) == 0 {
			return nil
		}
		h.made = got[0].Head()
	}
	h.Full.Spool.Hold(h.made.N)
	return nil
}

// find puts the cursor behind the last line of full the second stream has.
func (h *Hub) find() error {
	h.derive.Lock()
	defer h.derive.Unlock()
	h.cursor = h.Full.Spool.Oldest()
	last, err := auditstream.ParseOf(h.Part.Spool.Places()[placeFull])
	if err != nil {
		return nil // the second stream is new: all of full there is
	}
	c, err := h.Full.Spool.After(last)
	switch {
	case err == nil:
		h.cursor, h.made = c, last
	case errors.Is(err, spool.ErrGone):
		oldest := h.cursor.Head().N
		return h.Part.Spool.Append(true, auditstream.Own{Kind: auditstream.KindLost, Source: placeFull, From: last.Of(), Count: oldest - last.N, Why: "the lines are gone from full"}.Record(h.Now()))
	default:
		// Full has begun a new life since. Where the old one had been passed on to
		// its end, what the new one took over from it is there already.
		got, err := h.Full.Spool.Oldest().Next(1)
		if err != nil || len(got) == 0 {
			return err
		}
		if o := got[0].Own(); o != nil && o.Before != nil && o.Before.Life == last.Life && last.N >= o.Before.N {
			return h.pass()
		}
	}
	return nil
}

// drain brings the second stream up to the end of full.
func (h *Hub) drain() error {
	for {
		got, err := h.cursor.Next(deriveBytes)
		if err != nil || len(got) == 0 {
			return err
		}
		for _, r := range got {
			if err := h.pay(false); err != nil {
				return h.rewind(err)
			}
			if h.Filter.takes(r.Line) {
				rec := r.Record
				rec.Place = r.Head().Of()
				err := h.Part.Spool.Append(true, rec)
				if errors.Is(err, spool.ErrFull) {
					h.mu.Lock()
					h.dropped++
					if h.pending.count++; h.pending.count == 1 {
						h.pending.from = r.Head()
					}
					h.pending.to = r.Head()
					h.mu.Unlock()
				} else if err != nil {
					return h.rewind(err)
				}
			}
			h.made = r.Head()
		}
		h.Full.Spool.Hold(h.made.N)
	}
}

// rewind puts the cursor back behind the last line that was dealt with, after
// err kept the second stream from taking the next one.
func (h *Hub) rewind(err error) error {
	if h.made.N == 0 {
		h.cursor = h.Full.Spool.Oldest()
		return err
	}
	c, aerr := h.Full.Spool.After(h.made)
	if aerr == nil {
		h.cursor = c
	}
	return errors.Join(err, aerr)
}

// pay says in the second stream what was dropped from it, once there is room.
func (h *Hub) pay(always bool) error {
	h.mu.Lock()
	d := h.pending
	h.mu.Unlock()
	st := h.Part.Spool.State()
	if d.count == 0 || !always && st.Bytes > st.Max/10*9 {
		return nil
	}
	err := h.Part.Spool.Append(true, auditstream.Own{Kind: auditstream.KindDropped, Source: placeFull, Count: d.count, From: d.from.Of(), To: d.to.Of(), Why: "no room"}.Record(h.Now()))
	if errors.Is(err, spool.ErrFull) {
		return nil
	}
	if err == nil {
		h.mu.Lock()
		h.pending = drop{}
		h.mu.Unlock()
	}
	return err
}

func (h *Hub) deriving(ctx context.Context) {
	for ctx.Err() == nil {
		grown := h.Full.Spool.Grown()
		h.derive.Lock()
		err := h.drain()
		h.derive.Unlock()
		if err != nil {
			h.Log("the second stream: " + err.Error())
			if errors.Is(err, spool.ErrDamaged) {
				if err := h.Renew("the spool is damaged", nil); err != nil {
					h.Log("full: " + err.Error())
				}
			}
			h.sleep(ctx, or(h.Pause, DefaultPause))
			continue
		}
		select {
		case <-ctx.Done():
		case <-grown:
		}
	}
}

func (h *Hub) sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// put is what a tap writes through. It waits while there is no room: the source
// keeps its events, and the tap goes on from its place.
func (h *Hub) put(name string) tap.Put {
	return func(ctx context.Context, recs []auditstream.Record, place string) error {
		for len(recs) > 0 {
			// In parts, so that a batch can be larger than what is free.
			part := recs[:min(len(recs), 100)]
			err := h.write(name, part)
			if errors.Is(err, spool.ErrRecord) {
				part = part[:1]
				if err = h.write(name, part); errors.Is(err, spool.ErrRecord) {
					h.Log(name + ": " + err.Error())
					part[0] = auditstream.Own{Kind: auditstream.KindLost, Source: name, Count: 1, Why: "an event no line can hold"}.Record(h.Now())
					continue
				}
			}
			if err != nil {
				h.waits(name, err)
				h.sleep(ctx, or(h.Pause, DefaultPause))
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
			h.mu.Lock()
			delete(h.waiting, name)
			h.read[name] += int64(len(part))
			for _, r := range part {
				if o := (&auditstream.Line{Record: r}).Own(); o != nil && o.Kind == auditstream.KindLost {
					h.lost[o.Source] += max(o.Count, 1)
				}
			}
			h.mu.Unlock()
			recs = recs[len(part):]
		}
		h.mu.Lock()
		if place != "" {
			h.places[name] = place
		}
		delete(h.failing, name)
		h.mu.Unlock()
		return ctx.Err()
	}
}

// tellAgain is how long a tap that waits, goes on and waits again is not told of
// a second time.
const tellAgain = 10 * time.Minute

// waits says that a tap has begun to wait, at once and on both roads: the
// second may be open while the first is not.
func (h *Hub) waits(name string, why error) {
	h.mu.Lock()
	begins := h.waiting[name].IsZero()
	if begins {
		h.waiting[name] = h.Now()
	}
	tell := begins && (h.told[name].IsZero() || h.Now().Sub(h.told[name]).Abs() >= tellAgain)
	if tell {
		h.told[name] = h.Now()
	}
	h.mu.Unlock()
	if !tell {
		return
	}
	h.Log(name + " waits: " + why.Error())
	rec := auditstream.Own{Kind: auditstream.KindWaiting, Source: name, Why: "no room"}.Record(h.Now())
	if err := h.Full.Spool.Append(true, rec); err != nil {
		h.Log("full cannot be told: " + err.Error())
	}
	if h.Part == nil {
		return
	}
	h.derive.Lock()
	defer h.derive.Unlock()
	if err := h.Part.Spool.Append(true, rec); err != nil {
		h.Log("the second stream cannot be told: " + err.Error())
	}
}

// write puts recs in the spool and moves the tap's place with them.
func (h *Hub) write(name string, recs []auditstream.Record) error {
	h.placing.Lock()
	defer h.placing.Unlock()
	if err := h.Full.Spool.Append(!h.Slow[name], recs...); err != nil {
		return err
	}
	if place := recs[len(recs)-1].Place; place != "" {
		h.mu.Lock()
		h.places[name] = place
		h.mu.Unlock()
	}
	return nil
}

func (h *Hub) tapping(ctx context.Context, t tap.Tap) {
	name := t.Name()
	pause := or(h.Pause, DefaultPause)
	wait := pause
	for ctx.Err() == nil {
		h.mu.Lock()
		place := h.places[name]
		h.mu.Unlock()
		began := time.Now()
		err := t.Run(ctx, place, h.put(name))
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) > time.Minute {
			wait = pause
		}
		h.mu.Lock()
		h.failing[name] = tap.Text(fmt.Sprint(err))
		h.mu.Unlock()
		h.Log(fmt.Sprintf("the tap %s ended: %v; again in %s", name, err, wait))
		h.sleep(ctx, wait)
		wait = min(2*wait, 64*pause)
	}
}

// Run runs until ctx ends, then says goodbye.
func (h *Hub) Run(ctx context.Context) error {
	if h.Now == nil {
		h.Now = time.Now
	}
	h.mu.Lock()
	h.told = map[string]time.Time{}
	h.waiting, h.failing, h.read, h.lost = map[string]time.Time{}, map[string]string{}, map[string]int64{}, map[string]int64{}
	h.places = h.Full.Spool.Places()
	h.mu.Unlock()
	start := func(r Road) error {
		clean := r.Spool.State().Clean
		err := r.Spool.Append(true, auditstream.Own{Kind: auditstream.KindStart, Clean: &clean, Booted: h.Booted.UTC().Format(time.RFC3339), Table: h.Table, TableError: h.TableError}.Record(h.Now()))
		if errors.Is(err, spool.ErrFull) {
			h.Log("no room for the line that says the program began")
			return nil
		}
		return err
	}
	if err := start(h.Full); err != nil {
		return err
	}
	roads := []Road{h.Full}
	if h.Part != nil {
		if err := start(*h.Part); err != nil {
			return err
		}
		if err := h.find(); err != nil {
			return err
		}
		h.Full.Spool.Hold(h.made.N)
		roads = append(roads, *h.Part)
	}

	// The roads stay open until the goodbye is over them.
	sending, stopSending := context.WithCancel(context.WithoutCancel(ctx))
	defer stopSending()
	var senders, workers sync.WaitGroup
	if h.Full.Send != nil {
		h.Full.Send.Renew = h.Renew
	}
	for _, r := range roads {
		if r.Send != nil {
			senders.Go(func() { r.Send.Run(sending) })
		}
	}
	for _, t := range h.Taps {
		workers.Go(func() { h.tapping(ctx, t) })
	}
	if h.Part != nil {
		workers.Go(func() { h.deriving(ctx) })
	}
	workers.Go(func() { h.beating(ctx) })
	<-ctx.Done()
	workers.Wait()
	h.goodbye(roads)
	stopSending()
	senders.Wait()
	return nil
}

func (h *Hub) beating(ctx context.Context) {
	every := time.NewTicker(or(h.Beat, DefaultBeat))
	defer every.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		}
		there := h.Full.Send != nil && h.Full.Send.State().Connected || h.Part != nil && h.Part.Send != nil && h.Part.Send.State().Connected
		if !there && time.Since(last) < or(h.Away, DefaultAway) {
			continue // nobody listens: an hour's beats would only fill the spool
		}
		last = time.Now()
		h.beat()
	}
}

func (h *Hub) beat() {
	full := h.Full.Spool.State()
	h.placing.Lock()
	h.mu.Lock()
	o := auditstream.Own{Kind: auditstream.KindBeat, Backlog: full.Backlog, Places: maps.Clone(h.places), Failing: maps.Clone(h.failing), Lost: maps.Clone(h.lost)}
	for name := range h.waiting {
		o.Waiting = append(o.Waiting, name)
	}
	h.mu.Unlock()
	slices.Sort(o.Waiting)
	if h.Part != nil {
		o.Other = &auditstream.Named{Stream: h.Sender + "/" + h.partName(), Head: h.Part.Spool.State().Head}
	}
	err := h.Full.Spool.Append(true, o.Record(h.Now()))
	h.placing.Unlock()
	if err != nil {
		h.Log("no beat in full: " + err.Error())
	}
	if h.Part == nil {
		return
	}
	h.derive.Lock()
	defer h.derive.Unlock()
	st := h.Part.Spool.State()
	head := h.Full.Spool.State().Head
	p := auditstream.Own{Kind: auditstream.KindBeat, Backlog: st.Backlog, Other: &auditstream.Named{Stream: h.Sender + "/" + auditstream.PartFull, Head: head}}
	if h.made.N > 0 && h.made.Hash != "" {
		p.Places = map[string]string{placeFull: h.made.Of()}
	}
	h.mu.Lock()
	if h.dropped > 0 {
		p.Lost = map[string]int64{placeFull: h.dropped}
	}
	h.mu.Unlock()
	if err := h.Part.Spool.Append(true, p.Record(h.Now())); err != nil {
		h.Log("no beat in the second stream: " + err.Error())
	}
}

// PartName is the name of the second stream behind the sender's.
const PartName = "zhen"

func (h *Hub) partName() string { return PartName }

func (h *Hub) goodbye(roads []Road) {
	why := auditstream.WhyProgram
	if h.HostEnding != nil && h.HostEnding() {
		why = auditstream.WhyHost
	}
	if h.Part != nil {
		h.derive.Lock()
		err := h.drain()
		h.derive.Unlock()
		if err != nil {
			h.Log("the second stream: " + err.Error())
		}
	}
	h.beat() // how far the taps were read
	end := time.Now().Add(or(h.Farewell, DefaultFarewell))
	for _, r := range roads {
		h.farewell(r, why)
	}
	for _, r := range roads {
		for r.Send != nil && r.Spool.State().Backlog > 0 && time.Now().Before(end) {
			time.Sleep(20 * time.Millisecond)
		}
		if st := r.Spool.State(); st.Backlog > 0 {
			h.Log(fmt.Sprintf("%d lines wait on this disk for the next start, the goodbye among them", st.Backlog))
		}
	}
}

func (h *Hub) farewell(r Road, why string) {
	// A new life may begin between the look at the end and the line after it:
	// then the signature is over the wrong place, and it is said again.
	for range 3 {
		head := r.Spool.State().Head
		name := h.Sender + "/" + auditstream.PartFull
		if h.Part != nil && r.Spool == h.Part.Spool {
			name = h.Sender + "/" + h.partName()
		}
		rec, err := h.Key.Goodbye(name, head, why, h.Now())
		if err == nil {
			err = r.Spool.AppendAfter(head, rec)
		}
		if err == nil {
			return
		}
		h.Log("no goodbye: " + err.Error())
	}
}

// Metrics writes what there is to know as Prometheus text.
func (h *Hub) Metrics(w io.Writer) error {
	var b strings.Builder
	head := func(name, kind, help string) {
		fmt.Fprintf(&b, "# HELP audit_stream_%s %s\n# TYPE audit_stream_%s %s\n", name, help, name, kind)
	}
	roads := map[string]Road{h.Sender + "/" + auditstream.PartFull: h.Full}
	if h.Part != nil {
		roads[h.Sender+"/"+h.partName()] = *h.Part
	}
	names := slices.Sorted(maps.Keys(roads))
	each := func(name, kind, help string, v func(spool.State, *send.State) (float64, bool)) {
		head(name, kind, help)
		for _, n := range names {
			var st *send.State
			if roads[n].Send != nil {
				s := roads[n].Send.State()
				st = &s
			}
			if x, ok := v(roads[n].Spool.State(), st); ok {
				fmt.Fprintf(&b, "audit_stream_%s{stream=%q} %v\n", name, n, x)
			}
		}
	}
	each("line_number", "gauge", "The newest number of the stream's life.", func(s spool.State, _ *send.State) (float64, bool) { return float64(s.Head.N), true })
	each("backlog_lines", "gauge", "Lines the receiver is not known to have.", func(s spool.State, _ *send.State) (float64, bool) { return float64(s.Backlog), true })
	each("spool_bytes", "gauge", "Lines on the sender's disk, those kept for a restored receiver included.", func(s spool.State, _ *send.State) (float64, bool) { return float64(s.Bytes), true })
	each("spool_max_bytes", "gauge", "The most the spool may hold.", func(s spool.State, _ *send.State) (float64, bool) { return float64(s.Max), true })
	each("connected", "gauge", "1 while the receiver takes lines.", func(_ spool.State, s *send.State) (float64, bool) {
		if s == nil || !s.Connected {
			return 0, true
		}
		return 1, true
	})
	each("last_ack_timestamp_seconds", "gauge", "When the receiver last said that a line is on its disk.", func(_ spool.State, s *send.State) (float64, bool) {
		if s == nil || s.LastAck.IsZero() {
			return 0, false
		}
		return float64(s.LastAck.Unix()), true
	})
	each("connection_failures_total", "counter", "Connections that ended or never came.", func(_ spool.State, s *send.State) (float64, bool) {
		if s == nil {
			return 0, false
		}
		return float64(s.Failures), true
	})
	each("new_lives_total", "counter", "Lives begun because the histories differ or the disk is damaged.", func(_ spool.State, s *send.State) (float64, bool) {
		if s == nil {
			return 0, false
		}
		return float64(s.Renewals), true
	})
	each("receiver_gaps_total", "counter", "Times the receiver lacked lines that are gone here.", func(_ spool.State, s *send.State) (float64, bool) {
		if s == nil {
			return 0, false
		}
		return float64(s.Gaps), true
	})
	head("refusals_total", "counter", "Connections the receiver ended, by its word.")
	for _, n := range names {
		if roads[n].Send == nil {
			continue
		}
		r := roads[n].Send.State().Refusals
		for _, why := range slices.Sorted(maps.Keys(r)) {
			fmt.Fprintf(&b, "audit_stream_refusals_total{stream=%q,why=%q} %d\n", n, why, r[why])
		}
	}
	h.mu.Lock()
	tapped := func(name, kind, help string, v func(tap string) int64) {
		head(name, kind, help)
		for _, t := range h.Taps {
			fmt.Fprintf(&b, "audit_stream_%s{tap=%q} %d\n", name, t.Name(), v(t.Name()))
		}
	}
	tapped("records_total", "counter", "Records a tap put in the spool.", func(n string) int64 { return h.read[n] })
	tapped("tap_waiting", "gauge", "1 while a tap waits for room.", func(n string) int64 { return one(!h.waiting[n].IsZero()) })
	tapped("tap_failing", "gauge", "1 while a tap cannot read its source.", func(n string) int64 { return one(h.failing[n] != "") })
	tapped("lost_total", "counter", "Events a source no longer had when the tap came to them, as far as they can be counted.", func(n string) int64 { return h.lost[n] })
	head("dropped_total", "counter", "Lines the second stream had no room for.")
	fmt.Fprintf(&b, "audit_stream_dropped_total %d\n", h.dropped)
	h.mu.Unlock()
	_, err := io.WriteString(w, b.String())
	return err
}

func one(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package logs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/cmd/dashboard-backend/internal/logsource"
	"unheaded/pkg/auth"
)

// Stream serves GET /ws/logs, Server-Sent Events:
//
//	data:             one line (logsource.Entry)
//	event: trouble    the store did not answer; the stream goes on
//	event: skipped    more came at once than is read in one look
//	event: busy       no place for this stream; it ends (EventSource cannot
//	                  read the body of an error)
//	event: renew      the stream ends, open another
//
// A line can come twice over two streams, or over a stream and the history:
// its id says so. The service, level and search of the filter hold here too;
// a range does not.
func (v *Viewer) Stream(w http.ResponseWriter, r *http.Request) {
	if !get(w, r) {
		return
	}
	if v.src == nil {
		fail(w, logsource.ErrNotConfigured)
		return
	}
	q := r.URL.Query()
	q.Del("from")
	q.Del("to")
	f, err := logsource.ParseFilter(q, v.now())
	if err != nil {
		fail(w, err)
		return
	}
	f.Limit = logsource.MaxLimit
	who := ""
	if id := auth.IdentityFromContext(r.Context()); id != nil {
		who = id.Subject
	}
	placed := v.enter(who)
	if placed {
		defer v.leave(who)
	}

	// The server's WriteTimeout is for answers; it cut this one off after
	// 30 s. It stays for every other route.
	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Time{}); err != nil {
		log.Error().Err(err).Msg("logs: the stream's write deadline")
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	// No Access-Control-Allow-Origin: the page reads this from its own
	// origin. A wildcard let any web page in an operator's browser read
	// every service's live logs.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // nginx

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s := &stream{w: w, rc: rc, keepalive: v.set.Keepalive, ends: time.Now().Add(v.set.StreamLife), closed: v.closed, ctx: ctx}
	// A byte at once: a front that buffers passes the headers on with it.
	if s.send(": open\nretry: 5000\n\n") != nil {
		return
	}
	if !placed {
		_ = s.send("event: busy\ndata: {\"error\":\"too many live views at once\"}\n\n")
		return
	}
	end := time.NewTimer(v.set.StreamLife)
	defer end.Stop()
	look := time.NewTimer(0)
	defer look.Stop()
	quiet := time.NewTicker(v.set.Keepalive)
	defer quiet.Stop()

	// over handles what a write said, and says whether the stream is over.
	over := func(err error) bool {
		if errors.Is(err, errEnds) {
			s.renew()
		}
		return err != nil
	}
	found := make(chan result, 1)
	t := newTail(v.src, f, v.set.TailOverlap)
	for {
		select {
		case <-ctx.Done():
			return
		case <-v.closed:
			return
		case <-end.C:
			s.renew()
			return
		case <-quiet.C:
			if over(s.send(": keepalive\n\n")) {
				return
			}
		case <-look.C:
			// Beside the loop: a store that takes its time must not hold up
			// the keepalive, the end or a client that left.
			go func() { found <- t.look(ctx, v.now()) }()
		case res := <-found:
			if over(s.result(res)) {
				return
			}
			look.Reset(v.set.TailInterval)
		}
	}
}

// errEnds says that the stream's life is over.
var errEnds = errors.New("the stream's life is over")

// stream writes events, each with a deadline of its own, twice the keepalive:
// a client that stops reading must not hold the stream and its place. Nor
// must one that reads slowly outlive the stream's end, where the login is
// checked again.
type stream struct {
	w         http.ResponseWriter
	rc        *http.ResponseController
	keepalive time.Duration
	ends      time.Time
	closed    <-chan struct{}
	ctx       context.Context
	trouble   bool
}

func (s *stream) send(text string) error {
	now := time.Now()
	if !now.Before(s.ends) {
		return errEnds
	}
	by, last := now.Add(2*s.keepalive), s.ends.Add(time.Second)
	if by.After(last) {
		by = last
	}
	return s.write(text, by)
}

// renew is the last word, and has a second for it: without it the page sees a
// broken stream, and opens another all the same.
func (s *stream) renew() { _ = s.write("event: renew\ndata: {}\n\n", time.Now().Add(time.Second)) }

func (s *stream) write(text string, by time.Time) error {
	if err := s.rc.SetWriteDeadline(by); err != nil {
		return err
	}
	if _, err := s.w.Write([]byte(text)); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *stream) result(res result) error {
	if res.err != nil {
		if errors.Is(res.err, context.Canceled) {
			return res.err
		}
		if !s.trouble {
			log.Warn().Err(res.err).Msg("logs: the live view's read failed")
		}
		s.trouble = true
		return s.send("event: trouble\ndata: {\"error\":\"" + logsource.ErrUnavailable.Error() + "\"}\n\n")
	}
	if s.trouble {
		s.trouble = false
		if err := s.send("event: trouble\ndata: {}\n\n"); err != nil {
			return err
		}
	}
	if res.skipped {
		if err := s.send("event: skipped\ndata: {}\n\n"); err != nil {
			return err
		}
	}
	for _, e := range res.lines {
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-s.closed:
			return http.ErrServerClosed
		default:
		}
		b, err := json.Marshal(e)
		if err != nil {
			continue // a field no JSON holds; the line is in the history
		}
		if err := s.send("data: " + string(b) + "\n\n"); err != nil {
			return err
		}
	}
	return nil
}

type result struct {
	lines   []logsource.Entry
	skipped bool
	err     error
}

// maxPages is how many answers one look reads: with 1,000 lines in each, more
// than the busiest 90 s there were (3,400 lines, a start of everything).
const maxPages = 5

// tail finds the lines that have become readable since it last looked.
type tail struct {
	src     logsource.Source
	filter  logsource.Filter
	overlap time.Duration
	seen    map[string]time.Time // id to time, of what a look can still find

	more    bool      // the last look did not read all there was; said once
	good    time.Time // the last look that worked
	failing bool
	// After a stretch without the store, lines come that are as old as it was
	// long, and not all at once: until then, each look goes back to here.
	back, until time.Time
}

func newTail(src logsource.Source, f logsource.Filter, overlap time.Duration) *tail {
	return &tail{src: src, filter: f, overlap: overlap, seen: map[string]time.Time{}}
}

func (t *tail) look(ctx context.Context, now time.Time) result {
	if t.good.IsZero() {
		t.good = now
	}
	from := now.Add(-t.overlap)
	if t.failing || now.Before(t.until) {
		from = t.back
	}
	lines, more, err := t.read(ctx, from, now)
	if err != nil {
		if !t.failing && !now.Before(t.until) {
			t.back = t.good.Add(-t.overlap)
		}
		t.failing = true
		return result{err: err}
	}
	if t.failing {
		t.failing, t.until = false, now.Add(t.overlap)
	}
	t.good = now
	res := result{skipped: more && !t.more}
	t.more = more
	for _, e := range lines {
		if _, ok := t.seen[e.ID]; !ok {
			t.seen[e.ID] = e.Timestamp
			res.lines = append(res.lines, e)
		}
	}
	for id, at := range t.seen {
		if at.Before(from) {
			delete(t.seen, id)
		}
	}
	return res
}

// read returns the lines since from, oldest first, and whether there are
// older ones it did not read.
func (t *tail) read(ctx context.Context, from, now time.Time) (lines []logsource.Entry, more bool, err error) {
	f := t.filter
	// A host's clock may run ahead of this one by a little.
	f.From, f.To = from, now.Add(t.overlap)
	for range maxPages {
		page, err := t.src.Query(ctx, f)
		if err != nil {
			return nil, false, err
		}
		lines = append(page, lines...)
		if len(page) < f.Limit {
			return lines, false, nil
		}
		f.To, f.Before = page[0].Timestamp, page[0].ID
	}
	return lines, true, nil
}

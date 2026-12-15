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
)

// Stream serves GET /ws/logs, Server-Sent Events:
//
//	data:             one line (logsource.Entry)
//	event: trouble    the store did not answer; the stream goes on
//	event: skipped    more came at once than is read in one look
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
	select {
	case v.streams <- struct{}{}:
		defer func() { <-v.streams }()
	default:
		w.Header().Set("Retry-After", "30")
		fail(w, errTooMany)
		return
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
	s := &stream{w: w, rc: rc, keepalive: v.set.Keepalive}
	// A byte at once: a front that buffers passes the headers on with it.
	if s.send(": open\nretry: 5000\n\n") != nil {
		return
	}
	end := time.NewTimer(v.set.StreamLife)
	defer end.Stop()
	look := time.NewTimer(0)
	defer look.Stop()
	quiet := time.NewTicker(v.set.Keepalive)
	defer quiet.Stop()

	found := make(chan result, 1)
	t := tail{src: v.src, filter: f, overlap: v.set.TailOverlap, seen: map[string]time.Time{}}
	for {
		select {
		case <-ctx.Done():
			return
		case <-v.closed:
			return
		case <-end.C:
			_ = s.send("event: renew\ndata: {}\n\n")
			return
		case <-quiet.C:
			if s.send(": keepalive\n\n") != nil {
				return
			}
		case <-look.C:
			// Beside the loop: a store that takes its time must not hold up
			// the keepalive, the end or a client that left.
			go func() { found <- t.look(ctx, v.now()) }()
		case res := <-found:
			if s.result(res) != nil {
				return
			}
			look.Reset(v.set.TailInterval)
		}
	}
}

var errTooMany = errors.New("too many live views at once")

// stream writes events, each with a deadline of its own, twice the keepalive:
// a client that stops reading must not hold the stream and its place.
type stream struct {
	w         http.ResponseWriter
	rc        *http.ResponseController
	keepalive time.Duration
	trouble   bool
}

func (s *stream) send(text string) error {
	if err := s.rc.SetWriteDeadline(time.Now().Add(2 * s.keepalive)); err != nil {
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

// tail finds the lines that have become readable since it last looked.
type tail struct {
	src     logsource.Source
	filter  logsource.Filter
	overlap time.Duration
	seen    map[string]time.Time // id to time, of the overlap only
	looked  bool
}

func (t *tail) look(ctx context.Context, now time.Time) result {
	f := t.filter
	// A host's clock may run ahead of this one by a little.
	f.From, f.To = now.Add(-t.overlap), now.Add(t.overlap)
	lines, err := t.src.Query(ctx, f)
	if err != nil {
		return result{err: err}
	}
	var res result
	for _, e := range lines {
		if _, ok := t.seen[e.ID]; !ok {
			t.seen[e.ID] = e.Timestamp
			res.lines = append(res.lines, e)
		}
	}
	// Full, and not one line known: there were more than one look reads.
	res.skipped = t.looked && len(lines) == f.Limit && len(res.lines) == len(lines)
	t.looked = true
	for id, at := range t.seen {
		if at.Before(f.From) {
			delete(t.seen, id)
		}
	}
	return res
}

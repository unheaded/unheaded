// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package send brings the lines of a spool to a receiver, in order, and forgets
// none before the receiver has it on its disk.
package send

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/spool"
)

// Sender is one stream's road to its receiver.
type Sender struct {
	Spool    *spool.Spool
	Stream   string
	Addr     string // host:port
	Key      *auditstream.Key
	Receiver *auditstream.Cert
	Log      func(string)

	// Wait is the pause after a connection that failed, doubled up to MaxWait.
	Wait, MaxWait time.Duration
	// Answer is how long the receiver may owe an answer; DefaultAnswer when 0.
	Answer time.Duration
	Dial   func(ctx context.Context, network, addr string) (net.Conn, error) // of a test

	// Renew begins a new life of the stream; the spool's own when nil.
	Renew func(why string, had *auditstream.Head) error

	mu    sync.Mutex
	state State
}

// State is what there is to say about the road.
type State struct {
	Connected bool
	LastAck   time.Time // when the receiver last said a line is on its disk
	Failures  int64     // connections that ended or never came
	Refusals  map[auditstream.Refusal]int64
	Renewals  int64 // new lives, because the histories differ or the disk is damaged
	Gaps      int64 // the receiver lacked lines that are gone here
}

// State is a copy of it.
func (s *Sender) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	st.Refusals = map[auditstream.Refusal]int64{}
	for k, v := range s.state.Refusals {
		st.Refusals[k] = v
	}
	return st
}

func (s *Sender) set(f func(*State)) { s.mu.Lock(); f(&s.state); s.mu.Unlock() }

const (
	dialTime = 15 * time.Second
	// DefaultAnswer leaves the receiver time to sync its disk.
	DefaultAnswer = 60 * time.Second
	// Window is how many bytes may be sent and not acknowledged, and a chunk.
	Window = 4 << 20
	chunk  = 256 << 10
)

// Run sends until ctx ends.
func (s *Sender) Run(ctx context.Context) {
	if s.Wait == 0 {
		s.Wait = time.Second
	}
	if s.MaxWait == 0 {
		s.MaxWait = 30 * time.Second
	}
	if s.Answer == 0 {
		s.Answer = DefaultAnswer
	}
	wait := s.Wait
	for ctx.Err() == nil {
		began := time.Now()
		acked, err := s.once(ctx)
		if ctx.Err() != nil {
			return
		}
		s.set(func(st *State) {
			st.Connected = false
			st.Failures++
			if r := (auditstream.Refused{}); errors.As(err, &r) {
				if st.Refusals == nil {
					st.Refusals = map[auditstream.Refusal]int64{}
				}
				st.Refusals[r.Why]++
			}
		})
		if acked || time.Since(began) > time.Minute {
			wait = s.Wait
		}
		s.Log(fmt.Sprintf("%s: %v; again in %s", s.Stream, err, wait))
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(2*wait, s.MaxWait)
	}
}

// renew begins a new life of the stream: the two histories are not one.
func (s *Sender) renew(why string, had *auditstream.Head) error {
	begin := s.Renew
	if begin == nil {
		begin = s.Spool.Renew
	}
	if err := begin(why, had); err != nil {
		return fmt.Errorf("%s, and no new life could begin: %w", why, err)
	}
	s.set(func(st *State) { st.Renewals++ })
	return errors.New(why + ": a new life of the stream began")
}

func (s *Sender) dial(ctx context.Context) (*tls.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTime)
	defer cancel()
	dial := s.Dial
	if dial == nil {
		dial = (&net.Dialer{KeepAlive: 15 * time.Second}).DialContext
	}
	raw, err := dial(ctx, "tcp", s.Addr)
	if err != nil {
		return nil, err
	}
	c := tls.Client(raw, s.Key.ClientConfig(s.Receiver))
	if err := c.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return c, nil
}

// once is one connection. acked says that a line was acknowledged over it.
func (s *Sender) once(ctx context.Context) (acked bool, err error) {
	c, err := s.dial(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = c.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()

	life := s.Spool.State().Head.Life
	_ = c.SetDeadline(time.Now().Add(dialTime))
	if err := auditstream.WriteMessage(c, auditstream.Hello{Hello: auditstream.Version, Stream: s.Stream, Life: life}); err != nil {
		return false, err
	}
	r := auditstream.NewReader(c)
	var a auditstream.Answer
	if err := auditstream.ReadMessage(r, &a); err != nil {
		return false, err
	}
	if a.No != "" {
		return false, auditstream.Refused{Why: a.No}
	}
	_ = c.SetDeadline(time.Time{})
	cur, err := s.from(auditstream.Head{Life: life, N: a.N, Hash: a.Hash})
	if err != nil {
		return false, err
	}
	if a.N > 0 {
		if err := s.Spool.Ack(a.N); err != nil {
			return false, err
		}
	}
	s.set(func(st *State) { st.Connected = true; st.LastAck = time.Now() })
	s.Log(fmt.Sprintf("%s: connected, from line %d", s.Stream, a.N+1))

	// What was sent and not acknowledged: the hash of every line, so that an
	// answer about a line that was never sent is seen.
	f := &flight{sent: map[int64]string{}, room: make(chan struct{}, 1), over: make(chan struct{})}
	answers := make(chan error, 1)
	go func() {
		err := s.answers(r, f)
		_ = c.Close() // the writer may be waiting for room on the wire
		close(f.over)
		answers <- err
	}()
	werr := s.write(ctx, c, cur, f)
	_ = c.Close()
	rerr := <-answers
	if no := (auditstream.Refused{}); errors.As(rerr, &no) && no.Why == auditstream.NoFork {
		return f.any(), s.renew("the receiver says our line does not follow what it has", nil)
	}
	if errors.Is(werr, spool.ErrDamaged) {
		return f.any(), s.renew(werr.Error(), nil)
	}
	if rerr != nil && (werr == nil || errors.Is(werr, net.ErrClosed)) || errors.As(rerr, new(auditstream.Refused)) {
		return f.any(), rerr
	}
	return f.any(), werr
}

// from finds where to go on from what the receiver has.
func (s *Sender) from(h auditstream.Head) (*spool.Cursor, error) {
	cur, err := s.Spool.After(h)
	switch {
	case errors.Is(err, spool.ErrGone):
		s.set(func(st *State) { st.Gaps++ })
		s.Log(fmt.Sprintf("%s: the receiver has line %d, and the next ones are gone here: it will see a gap", s.Stream, h.N))
		return s.Spool.Oldest(), nil
	case errors.Is(err, spool.ErrAhead), errors.Is(err, spool.ErrDiffers), errors.Is(err, spool.ErrDamaged):
		return nil, s.renew(err.Error(), &h)
	}
	return cur, err
}

type flight struct {
	mu    sync.Mutex
	sent  map[int64]string
	sizes []sized
	bytes int
	acked bool
	since time.Time // when the oldest line that waits was sent, or the last answer came
	room  chan struct{}
	over  chan struct{} // closed when no answer comes any more
}

type sized struct {
	n    int64
	size int
}

func (f *flight) any() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.acked }

func (f *flight) add(rs []spool.Read) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sizes) == 0 {
		f.since = time.Now()
	}
	for _, r := range rs {
		f.sent[r.N] = r.Hash
		f.sizes = append(f.sizes, sized{r.N, len(r.Raw)})
		f.bytes += len(r.Raw)
	}
}

func (f *flight) ack(a auditstream.Answer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.sent[a.N]; !ok || h != a.Hash {
		return fmt.Errorf("the receiver acknowledges line %d, which is not one it was sent here", a.N)
	}
	for len(f.sizes) > 0 && f.sizes[0].n <= a.N {
		f.bytes -= f.sizes[0].size
		if f.sizes[0].n != a.N { // the last one may be acknowledged again
			delete(f.sent, f.sizes[0].n)
		}
		f.sizes = f.sizes[1:]
	}
	f.acked, f.since = true, time.Now()
	select {
	case f.room <- struct{}{}:
	default:
	}
	return nil
}

// waits is how long the receiver has owed an answer.
func (f *flight) waits() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sizes) == 0 {
		return 0
	}
	return time.Since(f.since)
}

func (f *flight) full() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.bytes >= Window }

// answers reads what the receiver says until it says no more.
func (s *Sender) answers(r *bufio.Reader, f *flight) error {
	for {
		var a auditstream.Answer
		if err := auditstream.ReadMessage(r, &a); err != nil {
			return err
		}
		if a.No != "" {
			// It may have taken some of the lines before the one it refuses. The
			// number may also be from before this connection.
			if f.ack(a) == nil {
				_ = s.Spool.Ack(a.N)
			}
			return auditstream.Refused{Why: a.No}
		}
		if err := f.ack(a); err != nil {
			return err // the spool must not hear of it: it forgets what it acknowledges
		}
		if err := s.Spool.Ack(a.N); err != nil {
			return err
		}
		s.set(func(st *State) { st.LastAck = time.Now() })
	}
}

// write sends the lines as they come, until the connection ends or a line on
// this disk is damaged.
func (s *Sender) write(ctx context.Context, c net.Conn, cur *spool.Cursor, f *flight) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		grown := s.Spool.Grown()
		var got []spool.Read
		if !f.full() {
			var err error
			if got, err = cur.Next(chunk); err != nil {
				return err
			}
		}
		if len(got) > 0 {
			f.add(got)
			var b []byte
			for _, r := range got {
				b = append(b, r.Raw...)
			}
			_ = c.SetWriteDeadline(time.Now().Add(s.Answer))
			if _, err := c.Write(b); err != nil {
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.over:
			return net.ErrClosed
		case <-grown:
		case <-f.room:
		case <-tick.C:
			if w := f.waits(); w > s.Answer {
				return fmt.Errorf("no answer for %s", w.Round(time.Second))
			}
		}
	}
}

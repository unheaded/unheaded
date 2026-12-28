// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
)

// Sender is one certificate and the streams it may append to.
type Sender struct {
	Name    string
	Cert    *auditstream.Cert
	Streams []string
}

// Options of a Server. Config makes them from a file.
type Options struct {
	Name        string // this receiver, in the mails
	Data, State disk.FS
	Key         *auditstream.Key
	Senders     []Sender
	Limits      Limits
	Send        func(Message) error // nil: no mail
	Log         func(string)
	Now         func() time.Time // the wall clock: names of files, times of alarms
	Steady      func() time.Time // a clock that only runs forward, for the limits of a day; time.Now when nil
	Tick        time.Duration    // how often silence is looked for; a few seconds when 0
}

// Limits are the settings of a Server that have a default.
type Limits struct {
	Silent    Duration `json:"silent"`       // a live stream that says nothing for this long is an alarm
	Restart   Duration `json:"restart"`      // the same after a goodbye of the program alone
	MaxAway   Duration `json:"max_away"`     // and after one of the host
	Idle      Duration `json:"idle"`         // a connection that says nothing for this long is over
	Handshake Duration `json:"handshake"`    // until a connection has shown who it is and what it brings
	Skew      Duration `json:"skew"`         // how far the sender's clock may be from ours
	Again     Duration `json:"again_after"`  // one mail of a kind and stream in this time
	Remind    Duration `json:"remind_after"` // what lasts (silent, gap, broken) is said again after this
	AllWell   string   `json:"all_well"`     // when the weekly mail goes: "Mon 09:00", this machine's time; "never"
	MailsADay int      `json:"mails_a_day"`
	MaxConns  int      `json:"max_connections"` // at once, before they have shown who they are
	MaxFile   int64    `json:"max_file_bytes"`
	MaxDay    int64    `json:"max_day_bytes"` // of one stream
	MinFree   uint64   `json:"min_free_bytes"`
	WarnUsed  int      `json:"warn_used_percent"`
}

// DefaultLimits is what a setting is when it is left out.
func DefaultLimits() Limits {
	return Limits{
		Silent: Duration(5 * time.Minute), Restart: Duration(10 * time.Minute), MaxAway: Duration(24 * time.Hour),
		Idle: Duration(150 * time.Second), Handshake: Duration(10 * time.Second), Skew: Duration(5 * time.Minute), Again: Duration(6 * time.Hour), Remind: Duration(24 * time.Hour), AllWell: "Mon 09:00",
		MailsADay: 20, MaxConns: 32, MaxFile: 1 << 30, MaxDay: 8 << 30, MinFree: 1 << 30, WarnUsed: 80,
	}
}

func (l Limits) check() error {
	if l.Silent <= 0 || l.Restart <= 0 || l.MaxAway <= 0 || l.Idle <= 0 || l.Handshake <= 0 || l.Skew <= 0 || l.Again <= 0 || l.Remind <= 0 ||
		l.MailsADay < 1 || l.MaxConns < 1 || l.MaxFile < 1 || l.MaxDay < 1 || l.WarnUsed < 1 || l.WarnUsed > 100 {
		return errors.New("limits: every one of them has to be more than nothing")
	}
	if l.Idle >= l.Silent {
		return errors.New("limits: idle has to be shorter than silent, or a dead connection keeps the next one out until the alarm")
	}
	_, _, err := weekly(l.AllWell)
	return err
}

const (
	writeTime  = 30 * time.Second
	batchBytes = 1 << 20
	perAddress = 4
	tickEvery  = 5 * time.Second
	markEvery  = time.Minute
	// SecondAfter: a connection that still brings lines this long after another
	// one was turned away is not the dead one of the same sender.
	SecondAfter = 5 * time.Second
)

// Server receives. Make one with New.
type Server struct {
	opt     Options
	alarms  *alarms
	streams map[string]*stream
	start   time.Time
	certs   []*auditstream.Cert
	slots   chan struct{}
	wg      sync.WaitGroup

	mu   sync.Mutex
	from map[string]int // connections of an address that has not shown who it is

	diskWarned bool
}

type stream struct {
	mu     sync.Mutex
	st     *store
	sender int

	conn      net.Conn  // the one that may append
	turned    time.Time // when another one was turned away while conn was there
	last      time.Time // when a line came, or the start; its monotonic part is what counts
	before    silence   // what the silence was at the start, until a line comes
	savedAt   time.Time
	marked    auditstream.Head
	markedAt  time.Time
	clockSaid bool
}

// New opens the files of every stream.
func New(opt Options) (*Server, error) {
	if err := opt.Limits.check(); err != nil {
		return nil, err
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Steady == nil {
		opt.Steady = time.Now
	}
	if opt.Log == nil {
		opt.Log = func(string) {}
	}
	s := &Server{opt: opt, streams: map[string]*stream{}, start: time.Now(), slots: make(chan struct{}, opt.Limits.MaxConns), from: map[string]int{}}
	s.alarms = newAlarms(&alarms{data: opt.Data, state: opt.State, name: opt.Name, again: time.Duration(opt.Limits.Again), aDay: opt.Limits.MailsADay, remind: time.Duration(opt.Limits.Remind), allWell: opt.Limits.AllWell, status: s.status, send: opt.Send, now: opt.Now, log: opt.Log})
	for i, snd := range opt.Senders {
		for _, c := range s.certs {
			if c.Equal(snd.Cert) {
				return nil, fmt.Errorf("the sender %s has another one's certificate", snd.Name)
			}
		}
		s.certs = append(s.certs, snd.Cert)
		for _, name := range snd.Streams {
			if !auditstream.ValidStream(name) {
				return nil, fmt.Errorf("%q is no name of a stream", name)
			}
			if s.streams[name] != nil {
				return nil, fmt.Errorf("the stream %s has two senders", name)
			}
			st := &store{data: opt.Data, state: opt.State, stream: name, cert: snd.Cert, maxFile: opt.Limits.MaxFile, now: opt.Now, steady: opt.Steady, alarm: s.alarms.Raise}
			if err := st.load(); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			s.streams[name] = &stream{st: st, sender: i, last: time.Now(), before: st.silent.goneOn(opt.Now()), marked: st.kept.Head}
		}
	}
	if len(s.streams) == 0 {
		return nil, errors.New("no sender and no stream")
	}
	return s, nil
}

// Serve takes connections until ctx ends.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	context.AfterFunc(ctx, func() { _ = l.Close() })
	s.wg.Go(func() { s.watch(ctx) })
	s.wg.Go(func() { s.mail(ctx) })
	cfg := s.opt.Key.ServerConfig(s.certs)
	for {
		c, err := l.Accept()
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			s.opt.Log("accept: " + err.Error())
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		release, ok := s.enter(c.RemoteAddr())
		if !ok { // nobody who has not shown a certificate is told why
			_ = c.Close()
			continue
		}
		s.wg.Go(func() {
			defer release()
			s.serve(ctx, tls.Server(c, cfg), c.RemoteAddr().String(), release)
		})
	}
	s.wg.Wait()
	for _, st := range s.streams {
		st.mu.Lock()
		_ = s.save(st)
		st.st.close()
		st.mu.Unlock()
	}
	_ = s.alarms.deliver()
	return nil
}

// enter takes a place for a connection nobody knows yet. An address has a few,
// so that one cannot keep the others out. release gives the place back, once.
func (s *Server) enter(a net.Addr) (release func(), ok bool) {
	addr := a.String()
	if host, _, err := net.SplitHostPort(addr); err == nil {
		addr = host
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.from[addr] >= perAddress {
		return nil, false
	}
	select {
	case s.slots <- struct{}{}:
	default:
		return nil, false
	}
	s.from[addr]++
	return sync.OnceFunc(func() {
		<-s.slots
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.from[addr]--; s.from[addr] == 0 {
			delete(s.from, addr)
		}
	}), true
}

// serve is one connection. release is called when it has shown a certificate
// and a stream has let it in: there is one of those a stream.
func (s *Server) serve(ctx context.Context, c *tls.Conn, from string, release func()) {
	defer func() { _ = c.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	_ = c.SetDeadline(time.Now().Add(time.Duration(s.opt.Limits.Handshake)))
	if err := c.HandshakeContext(ctx); err != nil {
		s.opt.Log(fmt.Sprintf("%s: no handshake: %v", from, err))
		return
	}
	who := auditstream.Peer(c.ConnectionState(), s.certs)
	if who < 0 {
		return
	}
	name := s.opt.Senders[who].Name
	r := auditstream.NewReader(c)
	var hello auditstream.Hello
	if err := auditstream.ReadMessage(r, &hello); err != nil {
		s.opt.Log(fmt.Sprintf("%s (%s): no hello: %v", from, name, err))
		return
	}
	st := s.streams[hello.Stream]
	if hello.Hello != auditstream.Version || st == nil || st.sender != who || !auditstream.ValidLife(hello.Life) {
		s.opt.Log(fmt.Sprintf("%s (%s): not a stream of this sender", from, name))
		_ = auditstream.WriteMessage(c, auditstream.Answer{No: auditstream.NoBad})
		return
	}
	answer := s.admit(st, c, hello.Life)
	if answer.No == "" {
		defer st.leave(c)
	}
	if err := auditstream.WriteMessage(c, answer); err != nil || answer.No != "" {
		return
	}
	release()
	s.opt.Log(fmt.Sprintf("%s (%s): %s from line %d", from, name, hello.Stream, answer.N+1))
	err := s.lines(st, c, r)
	s.opt.Log(fmt.Sprintf("%s (%s): %s: the connection ended: %v", from, name, hello.Stream, err))
}

// admit makes c the stream's connection, unless it has one.
func (s *Server) admit(st *stream, c net.Conn, life string) auditstream.Answer {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.conn != nil {
		if st.turned.IsZero() {
			st.turned = time.Now()
		}
		return auditstream.Answer{No: auditstream.NoBusy}
	}
	if st.st.cur == nil {
		if err := st.st.load(); err != nil {
			s.alarms.Raise(Alarm{Kind: KindDisk, Stream: st.st.stream, Text: "the files cannot be opened: " + cause(err)})
			return auditstream.Answer{No: auditstream.NoFull}
		}
	}
	st.conn, st.turned = c, time.Time{}
	h := st.st.kept.Lives[life]
	return auditstream.Answer{N: h.N, Hash: h.Hash}
}

func (st *stream) leave(c net.Conn) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.conn == c {
		st.conn, st.turned = nil, time.Time{}
	}
}

func (s *Server) lines(st *stream, c *tls.Conn, r *bufio.Reader) error {
	for {
		_ = c.SetReadDeadline(time.Now().Add(time.Duration(s.opt.Limits.Idle)))
		batch, err := readBatch(r)
		if len(batch) > 0 {
			head, no := s.append(st, batch)
			_ = c.SetWriteDeadline(time.Now().Add(writeTime))
			if werr := auditstream.WriteMessage(c, auditstream.Answer{N: head.N, Hash: head.Hash, No: no}); werr != nil {
				return werr
			}
			if no != "" {
				return auditstream.Refused{Why: no}
			}
		}
		if errors.Is(err, auditstream.ErrTooLong) {
			s.alarms.Raise(Alarm{Kind: KindBadLine, Stream: st.st.stream, Text: "a line longer than any line can be"})
			_ = auditstream.WriteMessage(c, auditstream.Answer{No: auditstream.NoBad})
		}
		if err != nil {
			return err
		}
	}
}

// readBatch waits for one line and takes those that are here already with it.
func readBatch(r *bufio.Reader) (batch [][]byte, err error) {
	for size := 0; size < batchBytes; {
		if len(batch) > 0 {
			here, _ := r.Peek(r.Buffered())
			if bytes.IndexByte(here, '\n') < 0 {
				return batch, nil
			}
		}
		b, err := auditstream.ReadLine(r)
		if err != nil {
			return batch, err
		}
		batch = append(batch, slices.Clone(b))
		size += len(b)
	}
	return batch, nil
}

func (s *Server) append(st *stream, batch [][]byte) (auditstream.Head, auditstream.Refusal) {
	st.mu.Lock()
	defer st.mu.Unlock()
	name := st.st.stream
	if !st.turned.IsZero() && time.Since(st.turned) > SecondAfter {
		s.alarms.Raise(Alarm{Kind: KindSecond, Stream: name, Text: "two senders with the same key: one was turned away while the other goes on"})
		st.turned = time.Time{}
	}
	free, _, err := s.opt.Data.Space()
	if err != nil || free < s.opt.Limits.MinFree {
		s.alarms.Raise(Alarm{Kind: KindDisk, Stream: name, Head: st.st.kept.Head, Text: fmt.Sprintf("the disk is full (%d MiB free): no line is taken until there is room. The sender keeps them", free>>20)})
		return auditstream.Head{}, auditstream.NoFull
	}
	if st.st.over(s.opt.Limits.MaxDay) {
		s.alarms.Raise(Alarm{Kind: KindFlood, Stream: name, Head: st.st.kept.Head, Text: fmt.Sprintf("more than %d MiB in a day: no line is taken until the 24 hours are over. The sender keeps them", s.opt.Limits.MaxDay>>20)})
		return auditstream.Head{}, auditstream.NoLimit
	}
	was := st.st.kept.Head
	head, no, err := st.st.append(batch)
	if err != nil {
		s.alarms.Raise(Alarm{Kind: KindDisk, Stream: name, Text: "the disk did not take the lines: " + cause(err)})
		return auditstream.Head{}, auditstream.NoFull
	}
	if head != was {
		if s.alarms.End(name) {
			s.alarms.Raise(Alarm{Kind: KindBack, Stream: name, Head: head, Text: fmt.Sprintf("lines come again, after %s", st.quiet().Round(time.Second))})
		}
		st.last, st.before = time.Now(), silence{}
		s.clock(st, batch[len(batch)-1])
	}
	return head, no
}

// clock compares the sender's clock with this one, by a beat that did not wait.
func (s *Server) clock(st *stream, raw []byte) {
	l, err := auditstream.Parse(raw)
	if err != nil {
		return
	}
	o := l.Own()
	if o == nil || o.Kind != auditstream.KindBeat || o.Backlog > 5 {
		return
	}
	t, err := time.Parse(time.RFC3339, l.Time)
	off := s.opt.Now().Sub(t)
	wrong := err != nil || off.Abs() > time.Duration(s.opt.Limits.Skew)
	if wrong && !st.clockSaid {
		s.alarms.Raise(Alarm{Kind: KindClock, Stream: l.Stream, Head: l.Head(), Text: fmt.Sprintf("the sender's clock and this one are %s apart", off.Round(time.Second))})
	}
	st.clockSaid = wrong
}

// status is the newest line of each stream, for the weekly mail.
func (s *Server) status() string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(s.streams)) {
		st := s.streams[name]
		st.mu.Lock()
		h, ago := st.st.kept.Head, st.quiet()
		st.mu.Unlock()
		fmt.Fprintf(&b, "%s  line %d of life %s, %s ago\n    %s\n", name, h.N, h.Life, ago.Round(time.Second), h.Hash)
	}
	if free, total, err := s.opt.Data.Space(); err == nil {
		fmt.Fprintf(&b, "disk  %d GiB free of %d\n", free>>30, total>>30)
	}
	return b.String()
}

// cause is an error without the path it names.
func cause(err error) string {
	for {
		u := errors.Unwrap(err)
		if u == nil {
			return err.Error()
		}
		err = u
	}
}

// watch judges silence, writes the marks and looks at the disk.
func (s *Server) watch(ctx context.Context) {
	every := time.NewTicker(cmp.Or(s.opt.Tick, tickEvery))
	defer every.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-every.C:
			s.look()
		}
	}
}

// Mark is when this receiver had which line: its own clock beside the sender's.
type Mark struct {
	At     time.Time        `json:"at"`
	Kind   string           `json:"kind"`
	Stream string           `json:"stream"`
	Head   auditstream.Head `json:"head"`
}

// quiet is how long nothing has come, restarts and the time between them
// included.
func (st *stream) quiet() time.Duration {
	return st.before.Up + st.before.Gone + time.Since(st.last)
}

// tooLong reports whether nothing has come for longer than limit. While this
// receiver was away itself no line could come, so that time counts only once it
// has listened for the time a live stream has; what it listened through, over
// all restarts, always counts.
func (s *Server) tooLong(st *stream, limit time.Duration) bool {
	return st.before.Up+time.Since(st.last) > limit ||
		st.quiet() > limit && time.Since(s.start) > time.Duration(s.opt.Limits.Silent)
}

// save writes the end of the stream and its silence for the next start.
func (s *Server) save(st *stream) error {
	st.savedAt = time.Now()
	st.st.silent = silence{At: s.opt.Now().UTC(), Up: st.before.Up + time.Since(st.last), Gone: st.before.Gone}
	return st.st.saveSeen()
}

func (s *Server) look() {
	for name, st := range s.streams {
		st.mu.Lock()
		limit := s.opt.Limits.Silent
		text := "nothing has come for %s, and no goodbye"
		switch st.st.kept.Mode {
		case stopped:
			limit, text = s.opt.Limits.Restart, "nothing has come for %s: the sender was stopped on a host that stays up"
		case away:
			limit, text = s.opt.Limits.MaxAway, "nothing has come for %s since the host went down with a goodbye"
		}
		if s.tooLong(st, time.Duration(limit)) && !s.alarms.Lasts(classSilent, name) {
			s.alarms.Raise(Alarm{Kind: KindSilent, Stream: name, Head: st.st.kept.Head, Text: fmt.Sprintf(text, st.quiet().Round(time.Second))})
		}
		if head := st.st.kept.Head; head != st.marked && time.Since(st.markedAt) >= markEvery {
			st.marked, st.markedAt = head, time.Now()
			if err := errors.Join(s.save(st), s.alarms.note(Mark{At: s.opt.Now().UTC(), Kind: "mark", Stream: name, Head: head}, false)); err != nil {
				s.opt.Log("a mark could not be written: " + err.Error())
			}
		} else if time.Since(st.savedAt) >= markEvery {
			if err := s.save(st); err != nil {
				s.opt.Log("the silence could not be written down: " + err.Error())
			}
		}
		st.mu.Unlock()
	}
	free, total, err := s.opt.Data.Space()
	if err != nil || total == 0 {
		return
	}
	used := int(100 - free*100/total)
	if used >= s.opt.Limits.WarnUsed && !s.diskWarned {
		s.diskWarned = true
		s.alarms.Raise(Alarm{Kind: KindDisk, Text: fmt.Sprintf("the disk is %d %% full. This program deletes nothing", used)})
	} else if used < s.opt.Limits.WarnUsed-2 {
		s.diskWarned = false
	}
}

func (s *Server) mail(ctx context.Context) {
	wait := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.alarms.fresh:
		case <-time.After(max(wait, time.Minute)):
		}
		if err := s.alarms.deliver(); err != nil {
			wait = min(max(2*wait, time.Minute), 10*time.Minute)
			s.opt.Log(fmt.Sprintf("a mail did not go, again in %s: %v", wait, err))
		} else {
			wait = 0
		}
	}
}

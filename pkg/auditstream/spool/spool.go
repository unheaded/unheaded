// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package spool keeps the lines of one stream on the sender's disk until the
// receiver has them (ADR-167, "disk buffer").
//
// One directory holds one life of the stream, in files of consecutive lines
// named by the first number in them. A line has its number only once it is on
// the disk, and only then may it be sent: so a power loss cuts off lines nobody
// has seen, and the taps read them again. Beside each file is what the taps had
// read when it began (.places), so that where they go on from is found in the
// last file alone and cannot differ from the lines.
package spool

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
)

// Options of a spool.
type Options struct {
	Stream string
	Max    int64 // the most bytes of lines it holds
	// Reserve is what of Max only an urgent Append may use.
	Reserve int64
	// Keep is how many bytes of lines the receiver has stay here all the same,
	// for one that is restored from an old copy.
	Keep int64
	// File is when a new file begins; DefaultFile when 0.
	File int64
	// PlaceOf names the tap of every record but the stream's own, where the
	// lines of all sources come from one place: the other stream. Empty: each
	// source is its own tap.
	PlaceOf string
	Now     func() time.Time // time.Now when nil
}

// DefaultFile is the size at which a new file begins.
const DefaultFile = 8 << 20

// Errors a caller acts on.
var (
	// ErrFull is an Append there is no room for.
	ErrFull = errors.New("the spool is full")
	// ErrAhead: the receiver has a line this spool never wrote.
	ErrAhead = errors.New("the receiver has more than this spool")
	// ErrDiffers: the receiver has another line at that number.
	ErrDiffers = errors.New("the receiver has another line in the place of ours")
	// ErrGone: the line after that one is not here any more.
	ErrGone = errors.New("the lines the receiver lacks are gone")
	// ErrRecord is an Append of something no line can hold.
	ErrRecord = errors.New("no line can hold the record")
	// ErrMoved: the stream does not end where the caller thought.
	ErrMoved = errors.New("the stream has gone on")
	// ErrDamaged: a line on this disk is not as it was written.
	ErrDamaged = errors.New("the spool is damaged")
)

type file struct {
	first int64
	size  int64
}

// Spool is one stream's lines on the disk. It is safe for concurrent use.
type Spool struct {
	fs  disk.FS
	opt Options

	mu     sync.Mutex
	w      writer
	files  []file // of this life, the oldest first
	acked  int64
	hold   int64 // no line after this one may be dropped; -1 for no hold
	last   *auditstream.Line
	broken bool // the last write failed: the end of the file is not known to be ours
	grown  chan struct{}
}

// writer puts lines at the end of a life.
type writer struct {
	fs     disk.FS
	opt    *Options
	dir    string
	head   auditstream.Head
	places map[string]string
	cur    disk.File
}

const nameWidth = 19

func fileName(first int64) string   { return fmt.Sprintf("%0*d.jsonl", nameWidth, first) }
func placesName(first int64) string { return fmt.Sprintf("%0*d.places", nameWidth, first) }

// Open opens the spool in fs, or begins one. What a power loss left at its end
// is cut off.
func Open(fs disk.FS, opt Options) (*Spool, error) {
	if !auditstream.ValidStream(opt.Stream) {
		return nil, fmt.Errorf("%q is no name of a stream", opt.Stream)
	}
	if opt.File == 0 {
		opt.File = DefaultFile
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	s := &Spool{fs: fs, opt: opt, hold: -1, grown: make(chan struct{})}
	lives, err := s.lives()
	if err != nil {
		return nil, err
	}
	if len(lives) == 0 {
		return s, s.begin(1, auditstream.Own{Kind: auditstream.KindStart, Why: "first"}, nil)
	}
	for _, old := range lives[:len(lives)-1] {
		if err := fs.RemoveAll(old); err != nil {
			return nil, err
		}
	}
	return s, s.load(lives[len(lives)-1])
}

// lives is the directories of whole lives, the newest last. One that was never
// finished is taken away.
func (s *Spool) lives() ([]string, error) {
	names, err := s.fs.List(".")
	if err != nil {
		return nil, err
	}
	var lives []string
	for _, n := range names {
		num, life, ok := strings.Cut(n, "-")
		if _, err := strconv.ParseUint(num, 10, 63); ok && err == nil && auditstream.ValidLife(life) {
			lives = append(lives, n)
		} else if n == unfinished {
			if err := s.fs.RemoveAll(n); err != nil {
				return nil, err
			}
		}
	}
	return lives, nil
}

const unfinished = "unfinished"

func number(dir string) int64 {
	num, _, _ := strings.Cut(dir, "-")
	n, _ := strconv.ParseInt(num, 10, 64)
	return n
}

func (s *Spool) load(dir string) error {
	names, err := s.fs.List(dir)
	if err != nil {
		return err
	}
	var files []file
	for _, n := range names {
		base, ok := strings.CutSuffix(n, ".jsonl")
		first, err := strconv.ParseInt(base, 10, 64)
		if !ok || err != nil || n != fileName(first) {
			continue
		}
		size, err := s.sizeOf(path.Join(dir, n))
		if err != nil {
			return err
		}
		files = append(files, file{first, size})
	}
	_, life, _ := strings.Cut(dir, "-")
	s.w = writer{fs: s.fs, opt: &s.opt, dir: dir, head: auditstream.Head{Life: life}}
	// The last file with a whole line in it is where the life ends.
	for len(files) > 0 {
		f := &files[len(files)-1]
		if err := s.loadLast(f); err != nil {
			return err
		}
		if f.size > 0 {
			// What another process wrote and did not sync may be read here and be
			// on no disk; it is sent only once it is.
			if err := s.fs.Rewrite(path.Join(dir, fileName(f.first)), 0); err != nil {
				return err
			}
			s.files = files
			s.w.cur, err = s.fs.Append(path.Join(dir, fileName(f.first)))
			return err
		}
		if err := s.fs.Remove(path.Join(dir, fileName(f.first))); err != nil {
			return err
		}
		if err := s.fs.SyncDir(dir); err != nil {
			return err
		}
		files = files[:len(files)-1]
	}
	// A life is only given its name with its first line in it, so this one was
	// emptied by something else.
	return s.begin(number(dir)+1, auditstream.Own{Kind: auditstream.KindStart, Why: "the spool was empty"}, nil)
}

func (s *Spool) sizeOf(name string) (int64, error) {
	f, err := s.fs.Open(name)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	return f.Size()
}

// loadLast reads f, the last file, cuts off what is no line of the chain and
// takes the end of the life and the places from the rest.
func (s *Spool) loadLast(f *file) error {
	name := path.Join(s.w.dir, fileName(f.first))
	in, err := s.fs.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	s.w.places = map[string]string{}
	if b, err := disk.ReadFile(s.fs, path.Join(s.w.dir, placesName(f.first))); err == nil {
		// Places that cannot be read are no places: the taps then begin anew,
		// which sends events again and loses none.
		_ = json.Unmarshal(b, &s.w.places)
	}
	r := auditstream.NewReader(io.NewSectionReader(in, 0, f.size))
	var good int64
	head := auditstream.Head{Life: s.w.head.Life, N: f.first - 1}
	for {
		b, err := auditstream.ReadLine(r)
		if err != nil {
			break
		}
		l, err := auditstream.Parse(b)
		if err != nil || l.Stream != s.opt.Stream || l.Life != head.Life || l.N != head.N+1 || head.Hash != "" && l.Prev != head.Hash {
			break
		}
		good += int64(len(b)) + 1
		head = l.Head()
		s.last = l
		s.w.note(&l.Record)
	}
	s.w.head = head
	if good == f.size {
		return nil
	}
	out, err := s.fs.Append(name)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if err := out.Truncate(good); err != nil {
		return err
	}
	f.size = good
	return out.Sync()
}

// note keeps how far the taps are after r.
func (w *writer) note(r *auditstream.Record) {
	if r.Source == auditstream.SourceStream {
		if o := (&auditstream.Line{Record: *r}).Own(); o != nil {
			maps.Copy(w.places, o.Places)
		}
		return
	}
	tap := r.Source
	if w.opt.PlaceOf != "" {
		tap = w.opt.PlaceOf
	}
	w.places[tap] = r.Place
}

// roll begins the next file: what the taps had read first, then the file, then
// both names.
func (w *writer) roll() (file, error) {
	f := file{first: w.head.N + 1}
	if w.cur != nil {
		_ = w.cur.Close()
		w.cur = nil
	}
	b, err := json.Marshal(w.places)
	if err != nil {
		return f, err
	}
	p, err := w.fs.Append(path.Join(w.dir, placesName(f.first)))
	if err != nil {
		return f, err
	}
	// One that was left there by a roll that failed is written anew.
	if err = p.Truncate(0); err == nil {
		if _, err = p.Write(b); err == nil {
			err = p.Sync()
		}
	}
	if err := errors.Join(err, p.Close()); err != nil {
		return f, err
	}
	if w.cur, err = w.fs.Append(path.Join(w.dir, fileName(f.first))); err != nil {
		return f, err
	}
	return f, w.fs.SyncDir(w.dir)
}

// lines numbers recs after the end of the life.
func (w *writer) lines(recs []auditstream.Record) ([]byte, auditstream.Head, error) {
	var out []byte
	head := w.head
	for _, r := range recs {
		b, next, err := head.Next(w.opt.Stream, w.opt.Now(), r)
		if err != nil {
			return nil, head, fmt.Errorf("%w: %v", ErrRecord, err)
		}
		out = append(append(out, b...), '\n')
		head = next
	}
	return out, head, nil
}

// Append gives recs the next numbers, all or none of them, and returns when they
// are on the disk. An urgent one may use the reserve.
func (s *Spool) Append(urgent bool, recs ...auditstream.Record) error {
	if len(recs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.append(urgent, recs)
}

// AppendAfter is an urgent Append of one record, only if h is the end.
func (s *Spool) AppendAfter(h auditstream.Head, r auditstream.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.w.head != h {
		return ErrMoved
	}
	return s.append(true, []auditstream.Record{r})
}

func (s *Spool) append(urgent bool, recs []auditstream.Record) error {
	if s.broken {
		if err := s.mend(); err != nil {
			return err
		}
	}
	b, head, err := s.w.lines(recs)
	if err != nil {
		return err
	}
	room := s.opt.Max
	if !urgent {
		room -= s.opt.Reserve
	}
	if s.bytes()+int64(len(b)) > room {
		if err := s.trim(0); err != nil {
			return err
		}
		if s.bytes()+int64(len(b)) > room {
			return ErrFull
		}
	}
	if s.files[len(s.files)-1].size >= s.opt.File {
		f, err := s.w.roll()
		if err != nil {
			s.broken = true
			return err
		}
		s.files = append(s.files, f)
	}
	if _, err := s.w.cur.Write(b); err != nil {
		s.broken = true
		return err
	}
	if err := s.w.cur.Sync(); err != nil {
		s.broken = true
		return err
	}
	s.files[len(s.files)-1].size += int64(len(b))
	s.w.head = head
	for i := range recs {
		s.w.note(&recs[i])
	}
	s.last = &auditstream.Line{Stream: s.opt.Stream, Life: head.Life, N: head.N, Record: recs[len(recs)-1], Hash: head.Hash}
	close(s.grown)
	s.grown = make(chan struct{})
	return nil
}

// mend puts the last file back to its last good byte after a write that failed.
func (s *Spool) mend() error {
	if s.w.cur != nil {
		_ = s.w.cur.Close()
		s.w.cur = nil
	}
	f := s.files[len(s.files)-1]
	cur, err := s.fs.Append(path.Join(s.w.dir, fileName(f.first)))
	if err != nil {
		return err
	}
	if err := errors.Join(cur.Truncate(f.size), cur.Sync()); err != nil {
		_ = cur.Close()
		return err
	}
	s.w.cur, s.broken = cur, false
	return nil
}

func (s *Spool) bytes() (sum int64) {
	for _, f := range s.files {
		sum += f.size
	}
	return sum
}

// trim takes away the oldest files whose every line the receiver has and nobody
// holds, until no more than keep bytes of such are left.
func (s *Spool) trim(keep int64) error {
	done := s.acked
	if s.hold >= 0 {
		done = min(done, s.hold)
	}
	var have int64
	n := 0 // files that may go
	for ; n < len(s.files)-1 && s.files[n+1].first-1 <= done; n++ {
		have += s.files[n].size
	}
	for ; n > 0 && have > keep; n-- {
		f := s.files[0]
		if err := s.fs.Remove(path.Join(s.w.dir, fileName(f.first))); err != nil {
			return err
		}
		_ = s.fs.Remove(path.Join(s.w.dir, placesName(f.first)))
		s.files = s.files[1:]
		have -= f.size
		// One after the other: a power loss must not leave a hole.
		if err := s.fs.SyncDir(s.w.dir); err != nil {
			return err
		}
	}
	return nil
}

// Ack says that the receiver has every line up to n on its disk.
func (s *Spool) Ack(n int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > s.w.head.N {
		return ErrAhead
	}
	s.acked = max(s.acked, n)
	return s.trim(s.opt.Keep)
}

// Hold keeps every line after n, whoever has it.
func (s *Spool) Hold(n int64) { s.mu.Lock(); s.hold = n; s.mu.Unlock() }

// State is what there is to say about a spool.
type State struct {
	Head    auditstream.Head
	Oldest  int64 // the first number still here
	Acked   int64
	Backlog int64 // lines the receiver is not known to have
	Bytes   int64
	Max     int64
	Clean   bool // the last line is a goodbye
}

// State implements the metrics and the beat.
func (s *Spool) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := State{Head: s.w.head, Acked: s.acked, Bytes: s.bytes(), Max: s.opt.Max, Oldest: s.files[0].first}
	st.Backlog = st.Head.N - max(s.acked, st.Oldest-1)
	if s.last != nil {
		if o := s.last.Own(); o != nil {
			st.Clean = o.Kind == auditstream.KindGoodbye
		}
	}
	return st
}

// Places is how far each tap was read when the last line was written.
func (s *Spool) Places() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.w.places)
}

// Grown is closed at the next Append.
func (s *Spool) Grown() <-chan struct{} { s.mu.Lock(); defer s.mu.Unlock(); return s.grown }

// begin makes a new life whose first line is own, with every line of the old
// one the receiver is not known to have numbered again after it. The old life
// is there until the new one is whole.
func (s *Spool) begin(num int64, own auditstream.Own, places map[string]string) error {
	if err := s.fs.RemoveAll(unfinished); err != nil {
		return err
	}
	if err := s.fs.MkdirAll(unfinished); err != nil {
		return err
	}
	w := writer{fs: s.fs, opt: &s.opt, dir: unfinished, head: auditstream.Head{Life: auditstream.NewLife()}, places: map[string]string{}}
	maps.Copy(w.places, places)
	var files []file
	var last *auditstream.Line
	put := func(recs ...auditstream.Record) error {
		if len(files) == 0 || files[len(files)-1].size >= s.opt.File {
			if w.cur != nil {
				if err := w.cur.Sync(); err != nil {
					return err
				}
			}
			f, err := w.roll()
			if err != nil {
				return err
			}
			files = append(files, f)
		}
		b, head, err := w.lines(recs)
		if err != nil {
			return err
		}
		if _, err := w.cur.Write(b); err != nil {
			return err
		}
		files[len(files)-1].size += int64(len(b))
		w.head = head
		for i := range recs {
			w.note(&recs[i])
		}
		last = &auditstream.Line{Stream: s.opt.Stream, Life: head.Life, N: head.N, Record: recs[len(recs)-1], Hash: head.Hash}
		return nil
	}
	again, lost, err := s.pending(nil)
	if err != nil {
		return err
	}
	if own.Again = again; lost > 0 {
		own.Again++ // the line that says so
	}
	err = put(own.Record(s.opt.Now()))
	if err == nil && lost > 0 {
		err = put(auditstream.Own{Kind: auditstream.KindLost, Source: auditstream.SourceStream, Count: lost, Why: "damaged on the sender's disk"}.Record(s.opt.Now()))
	}
	if err == nil {
		_, _, err = s.pending(func(l *auditstream.Line) error { return put(l.Record) })
	}
	if err == nil {
		err = w.cur.Sync()
	}
	if err != nil {
		if w.cur != nil {
			_ = w.cur.Close()
		}
		return err
	}
	old := s.w.dir
	w.dir = fmt.Sprintf("%06d-%s", num, w.head.Life)
	if err := s.fs.Rename(unfinished, w.dir); err != nil {
		return err
	}
	if s.w.cur != nil {
		_ = s.w.cur.Close()
	}
	s.w, s.files, s.last, s.broken, s.acked = w, files, last, false, 0
	if s.hold >= 0 {
		s.hold = 0
	}
	if err := s.fs.SyncDir("."); err != nil {
		return err
	}
	if old != "" {
		if err := s.fs.RemoveAll(old); err != nil {
			return err
		}
		return s.fs.SyncDir(".")
	}
	return nil
}

// pending gives each every line the receiver is not known to have, but for
// beats: they were about a moment. A line that is damaged is counted.
func (s *Spool) pending(each func(*auditstream.Line) error) (n, lost int64, err error) {
	for i, f := range s.files {
		end := s.w.head.N
		if i+1 < len(s.files) {
			end = s.files[i+1].first - 1
		}
		if end <= s.acked {
			continue
		}
		var got int64
		err := s.scan(f, func(l *auditstream.Line) error {
			if l.N <= s.acked || l.N > end || l.Life != s.w.head.Life {
				return nil
			}
			got++
			if o := l.Own(); o != nil && o.Kind == auditstream.KindBeat {
				return nil
			}
			n++
			if each != nil {
				return each(l)
			}
			return nil
		})
		if err != nil {
			return n, lost, err
		}
		lost += end - max(f.first-1, s.acked) - got
	}
	return n, lost, nil
}

// scan gives each every line of f that is whole.
func (s *Spool) scan(f file, each func(*auditstream.Line) error) error {
	in, err := s.fs.Open(path.Join(s.w.dir, fileName(f.first)))
	if err != nil {
		return nil //nolint:nilerr // a file that is gone is counted as lost
	}
	defer func() { _ = in.Close() }()
	r := auditstream.NewReader(io.NewSectionReader(in, 0, f.size))
	for {
		b, err := auditstream.ReadLine(r)
		if errors.Is(err, auditstream.ErrTooLong) {
			continue
		}
		if err != nil {
			return nil //nolint:nilerr // the end of what can be read
		}
		l, err := auditstream.Parse(b)
		if err != nil {
			continue
		}
		if err := each(l); err != nil {
			return err
		}
	}
}

// Renew ends this life and begins another: the receiver's history and ours are
// not the same, or this disk is damaged. had is what the receiver said it has.
func (s *Spool) Renew(why string, had *auditstream.Head) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.w.head
	err := s.begin(number(s.w.dir)+1, auditstream.Own{Kind: auditstream.KindStart, Why: why, Before: &before, Had: had}, s.w.places)
	if err == nil {
		close(s.grown)
		s.grown = make(chan struct{})
	}
	return err
}

// Cursor reads a spool in order, past its end as it grows.
type Cursor struct {
	s     *Spool
	after auditstream.Head
	file  int64 // first number of the file it reads
	off   int64
}

// Read is a line and its bytes.
type Read struct {
	*auditstream.Line
	Raw []byte // with the newline
}

// Oldest is a cursor before the oldest line there is.
func (s *Spool) Oldest() *Cursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &Cursor{s: s, after: auditstream.Head{Life: s.w.head.Life, N: s.files[0].first - 1}, file: s.files[0].first}
}

// After is a cursor behind the line h, which the receiver says it has. A head
// with no number is before line 1.
func (s *Spool) After(h auditstream.Head) (*Cursor, error) {
	c := s.Oldest()
	st := s.State()
	switch {
	case h.Life != st.Head.Life:
		return nil, ErrDiffers
	case h.N > st.Head.N:
		return nil, ErrAhead
	case h.N < c.after.N:
		return nil, ErrGone
	}
	if h.N == c.after.N {
		// The oldest line names the one before it.
		if h.N == 0 {
			return c, nil
		}
		l, err := c.peek()
		if err != nil {
			return nil, err
		}
		if l.Prev != h.Hash {
			return nil, ErrDiffers
		}
		c.after = h
		return c, nil
	}
	s.mu.Lock()
	for _, f := range s.files {
		if f.first <= h.N {
			c.file, c.after = f.first, auditstream.Head{Life: h.Life, N: f.first - 1}
		}
	}
	s.mu.Unlock()
	for c.after.N < h.N {
		got, err := c.next(int(h.N-c.after.N), 1<<20)
		if err != nil {
			return nil, err
		}
		if len(got) == 0 {
			return nil, ErrDamaged
		}
	}
	if c.after.Hash != h.Hash {
		return nil, ErrDiffers
	}
	return c, nil
}

func (c *Cursor) peek() (*auditstream.Line, error) {
	d := *c
	got, err := d.next(1, 1)
	if err != nil {
		return nil, err
	}
	if len(got) == 0 {
		return nil, ErrDamaged
	}
	return got[0].Line, nil
}

// Next is the lines after the last it gave, up to about size bytes and at least
// one if there is one; none at the end. Each is checked before it is given.
func (c *Cursor) Next(size int) ([]Read, error) { return c.next(1<<30, size) }

// Head is the last line it gave.
func (c *Cursor) Head() auditstream.Head { return c.after }

func (c *Cursor) next(most, size int) ([]Read, error) {
	for {
		c.s.mu.Lock()
		if c.after.Life != c.s.w.head.Life {
			c.s.mu.Unlock()
			return nil, ErrDiffers
		}
		if c.after.N >= c.s.w.head.N {
			c.s.mu.Unlock()
			return nil, nil
		}
		i := slices.IndexFunc(c.s.files, func(f file) bool { return f.first == c.file })
		if i < 0 {
			// A file that was read to its end may be gone.
			if i = slices.IndexFunc(c.s.files, func(f file) bool { return f.first == c.after.N+1 }); i >= 0 {
				c.file, c.off = c.s.files[i].first, 0
			}
		}
		if i < 0 {
			c.s.mu.Unlock()
			return nil, ErrGone
		}
		f := c.s.files[i]
		if c.off >= f.size && i+1 < len(c.s.files) {
			next := c.s.files[i+1].first
			c.s.mu.Unlock()
			if next != c.after.N+1 {
				return nil, ErrDamaged
			}
			c.file, c.off = next, 0
			continue
		}
		in, err := c.s.fs.Open(path.Join(c.s.w.dir, fileName(f.first)))
		c.s.mu.Unlock()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrDamaged, err)
		}
		got, err := c.read(in, f.size, most, size)
		_ = in.Close()
		return got, err
	}
}

func (c *Cursor) read(in disk.File, end int64, most, size int) ([]Read, error) {
	r := bufio.NewReaderSize(io.NewSectionReader(in, c.off, end-c.off), auditstream.MaxLine)
	var got []Read
	for sum := 0; len(got) < most && sum < size; {
		b, err := auditstream.ReadLine(r)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrDamaged, err)
		}
		l, err := auditstream.Parse(b)
		if err != nil || l.Stream != c.s.opt.Stream || l.Life != c.after.Life || l.N != c.after.N+1 || c.after.Hash != "" && l.Prev != c.after.Hash {
			return nil, fmt.Errorf("%w: the line after %d", ErrDamaged, c.after.N)
		}
		raw := append(slices.Clone(b), '\n')
		got = append(got, Read{l, raw})
		sum += len(raw)
		c.off += int64(len(raw))
		c.after = l.Head()
	}
	if len(got) == 0 {
		return nil, ErrDamaged
	}
	return got, nil
}

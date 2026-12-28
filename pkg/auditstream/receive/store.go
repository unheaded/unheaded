// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package receive is the receiving end of the audit stream (ADR-167). Over the
// network it does one thing: it takes the next line of a stream it was told
// about, from the one certificate it was told about, and says so once the line
// is on its disk. It judges the chain and the silence, and mails by itself.
//
// It imports nothing outside the standard library but pkg/auditstream,
// pkg/audit/chain and what they stand on (TestDependencies).
package receive

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
)

// store is one stream's files: <sender>/<part>/<day>.<nnnn>.jsonl, the lines as
// they came. A file is written to its end, then read-only for good.
type store struct {
	data, state disk.FS
	stream      string
	cert        *auditstream.Cert
	maxFile     int64
	now         func() time.Time
	alarm       func(Alarm)

	cur  disk.File // nil: not open, load reads the files again
	size int64
	kept snapshot

	ring [ringSize]string // hashes of the newest numbers, by number
	// steady is a clock that only runs forward: the limits of a day hold by it,
	// whatever the time is said to be.
	steady  func() time.Time
	taken   int64 // bytes since takenAt
	takenAt time.Time
	begun   []time.Time // when the stream changed its life, the last day's

	// doubt is a file whose bytes from size on may be on no disk: a write or a
	// sync failed. They are cut off before anything is read from it.
	doubt struct {
		file string
		size int64
	}
	ahead bool // it was said that the clock had been ahead

	silent silence // as the last mark has it
}

const (
	ringSize = 4096
	// maxLives bounds the lives that are remembered; a stream begins one when a
	// spool is lost, which is an alarm each time.
	maxLives = 1000
	// livesADay is how many may begin in a day.
	livesADay = 24
)

// snapshot is what is known at the beginning of a file, or, in seen.json, at
// some later moment.
type snapshot struct {
	File  string                      `json:"file"` // the file it stands before
	Head  auditstream.Head            `json:"head"`
	Lives map[string]auditstream.Head `json:"lives"` // the end of each life
	Order []string                    `json:"order"` // and which came first: the oldest are forgotten
	Again int64                       `json:"again"` // lines of this life up to here were in the last one too
	Rows  rows                        `json:"rows"`
	Mode  mode                        `json:"mode"` // what the last line said of the time after it
	Ended string                      `json:"ended,omitempty"`
}

// silence is how long nothing had come at a mark, so that a restart does not
// begin it anew. Up is what this receiver listened through, by a clock that only
// runs forward; Gone is the time it was not there itself, by the wall clock.
type silence struct {
	At   time.Time     `json:"at"`
	Up   time.Duration `json:"up_ns"`
	Gone time.Duration `json:"gone_ns"`
}

// goneOn is the silence at a start: the time since the mark is Gone too. A clock
// that went back takes nothing away.
func (q silence) goneOn(now time.Time) silence {
	q.Up, q.Gone = max(q.Up, 0), max(q.Gone, 0)
	if !q.At.IsZero() {
		q.Gone += max(now.Sub(q.At), 0)
	}
	return q
}

// seenState is seen.json.
type seenState struct {
	snapshot
	Silent silence `json:"silent"`
}

func (s *snapshot) clone() snapshot {
	c := *s
	c.Lives = make(map[string]auditstream.Head, len(s.Lives))
	for k, v := range s.Lives {
		c.Lives[k] = v
	}
	c.Order = slices.Clone(s.Order)
	return c
}

// mode is what is to be expected of a stream that says nothing.
type mode string

const (
	live    mode = ""        // a line a minute
	stopped mode = "program" // the sender was stopped; its host is up
	away    mode = "host"    // the host went down
)

func (s *store) dir() string { return s.stream }

func fileName(day string, n int) string { return fmt.Sprintf("%s.%04d.jsonl", day, n) }

func parseName(name string) (day string, n int, ok bool) {
	p := strings.Split(name, ".")
	if len(p) != 3 || p[2] != "jsonl" {
		return "", 0, false
	}
	n, err := strconv.Atoi(p[1])
	return p[0], n, err == nil && fileName(p[0], n) == name
}

func files(fs disk.FS, dir string) ([]string, error) {
	names, err := fs.List(dir)
	var out []string
	for _, n := range names {
		if _, _, ok := parseName(n); ok {
			out = append(out, n)
		}
	}
	return out, err
}

func (s *store) stateName(what string) string {
	return strings.ReplaceAll(s.stream, "/", "_") + "." + what + ".json"
}

// readState reads what writeState wrote. there is false, and no error, where it
// wrote nothing.
func (s *store) readState(what string, v any) (there bool, err error) {
	b, err := disk.ReadFile(s.state, s.stateName(what))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	return err == nil, err
}

func (s *store) writeState(what string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return disk.Replace(s.state, s.stateName(what), append(b, '\n'))
}

// load finds the end of the stream in its files. A last line that was cut off
// was never acknowledged; it is set aside, not thrown away.
func (s *store) load() (err error) {
	was := s.kept
	defer func() {
		if err == nil {
			return
		}
		// The next hello loads again. Until then the end is where it was: look
		// saves it for the next start, and judges the silence by it.
		s.close()
		s.kept = was
	}()
	if err := s.data.MkdirAll(s.dir()); err != nil {
		return err
	}
	names, err := files(s.data, s.dir())
	if err != nil {
		return err
	}
	if err := s.settle(); err != nil {
		return err
	}
	s.kept, s.cur, s.size = snapshot{}, nil, 0
	s.ring = [ringSize]string{}
	if there, _ := s.readState("begin", &s.kept); !there && len(names) > 0 {
		s.alarm(Alarm{Kind: KindReceiver, Stream: s.stream, Text: "what this receiver knew before its newest file is gone; every file is read again"})
		s.kept = snapshot{}
	}
	if s.kept.Lives == nil {
		s.kept.Lives = map[string]auditstream.Head{}
	}
	for i, name := range names {
		if i < len(names)-1 || name < s.kept.File {
			if err := s.data.Seal(path.Join(s.dir(), name)); err != nil {
				return err
			}
		}
		if name < s.kept.File {
			continue
		}
		if err := s.scan(name, i == len(names)-1); err != nil {
			return err
		}
	}
	var seen seenState
	there, err := s.readState("seen", &seen)
	if err != nil {
		s.alarm(Alarm{Kind: KindReceiver, Stream: s.stream, Head: s.kept.Head, Text: "where this stream ended at the last mark cannot be read: whether its files were cut since is not known"})
	}
	cut := there && seen.Head.N > s.kept.Lives[seen.Head.Life].N
	if there {
		s.silent = seen.Silent
		if seen.Head != s.kept.Head && !cut { // lines came after the mark
			s.silent = silence{At: seen.Silent.At}
		}
	}
	if cut {
		s.alarm(Alarm{Kind: KindCut, Stream: s.stream, Head: seen.Head,
			Text: fmt.Sprintf("this receiver had line %d of life %s on its disk and now ends at %d: its files were cut or put back from a copy", seen.Head.N, seen.Head.Life, s.kept.Lives[seen.Head.Life].N)})
		if err := s.saveSeen(); err != nil {
			return err
		}
	}
	return nil
}

// settle cuts off what a failed write or sync left behind.
func (s *store) settle() error {
	if s.doubt.file == "" {
		return nil
	}
	f, err := s.data.Append(path.Join(s.dir(), s.doubt.file))
	if err != nil {
		return err
	}
	if err := errors.Join(f.Truncate(s.doubt.size), f.Sync(), f.Close()); err != nil {
		return err
	}
	s.doubt.file = ""
	return nil
}

// tail is more than one batch can leave on a disk without a sync.
const tail = 2*batchBytes + auditstream.MaxLine

func (s *store) scan(name string, last bool) error {
	full := path.Join(s.dir(), name)
	f, err := s.data.Open(full)
	if err != nil {
		return err
	}
	size, err := f.Size()
	if err != nil {
		_ = f.Close()
		return err
	}
	r := auditstream.NewReader(io.NewSectionReader(f, 0, size))
	var good int64
	odd := 0
	for {
		b, err := auditstream.ReadLine(r)
		if noRead(err) { // no end of the file: what comes after it was acknowledged
			_ = f.Close()
			return err
		}
		if err != nil {
			break
		}
		l, err := auditstream.Parse(b)
		if err != nil || l.Stream != s.stream {
			break
		}
		if v := s.judge(l); v == auditstream.Old || v == auditstream.Same || v == auditstream.Fork {
			// append would have refused it; it is whole, so it stays where it is.
			odd++
		}
		s.take(l, nil)
		good += int64(len(b)) + 1
	}
	rest := make([]byte, size-good)
	if _, err := f.ReadAt(rest, good); err != nil && !errors.Is(err, io.EOF) {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if odd > 0 {
		s.alarm(Alarm{Kind: KindReceiver, Stream: s.stream, Text: fmt.Sprintf("%d lines of the file %s do not follow what stands before them", odd, name)})
	}
	if !last {
		if len(rest) > 0 {
			s.alarm(Alarm{Kind: KindReceiver, Stream: s.stream, Text: fmt.Sprintf("the closed file %s is not as it was written, after byte %d", name, good)})
		}
		return nil
	}
	s.kept.File = name // also where what was known before is gone
	s.size = good
	if len(rest) > 0 {
		if err := s.setAside(name, rest); err != nil {
			return err
		}
		if len(rest) > tail {
			s.alarm(Alarm{Kind: KindReceiver, Stream: s.stream, Text: fmt.Sprintf("%d bytes at the end of %s are no lines: more than a power loss leaves", len(rest), name)})
		}
	}
	s.cur, err = s.data.Append(full)
	if errors.Is(err, fs.ErrPermission) {
		// Closed already: the disk kept that and lost what came after it. The next
		// line begins the next file.
		if len(rest) > 0 {
			s.alarm(Alarm{Kind: KindReceiver, Stream: s.stream, Text: fmt.Sprintf("the closed file %s is not as it was written, after byte %d", name, good)})
		}
		return nil
	}
	if err == nil && len(rest) > 0 {
		err = errors.Join(s.cur.Truncate(good), s.cur.Sync())
	}
	if err != nil {
		return err
	}
	// What is read here may be in memory only. It is said to be on the disk next.
	return s.data.Rewrite(full, max(0, good-tail))
}

// setAside keeps the end of a file that is no line, beside the files.
func (s *store) setAside(name string, rest []byte) error {
	aside := path.Join(s.dir(), fmt.Sprintf("%s.%d.torn", strings.TrimSuffix(name, ".jsonl"), s.now().UnixNano()))
	f, err := s.data.Append(aside)
	if err != nil {
		return err
	}
	_, err = f.Write(rest)
	return errors.Join(err, f.Close())
}

func (s *store) judge(l *auditstream.Line) auditstream.Verdict {
	h := s.kept.Head
	if l.Life != h.Life {
		if _, known := s.kept.Lives[l.Life]; known {
			return auditstream.Fork // a life that was over goes on
		}
	}
	return h.Judge(l)
}

// take makes l the end of the stream. say is nil when it was judged before.
func (s *store) take(l *auditstream.Line, say func(Alarm)) {
	k := &s.kept
	if l.Life != k.Head.Life {
		k.Again = 0
		if o := l.Own(); o != nil && o.Kind == auditstream.KindStart && l.N == 1 {
			k.Again = l.N + o.Again
		}
	}
	own := l.Own()
	if own != nil && own.Kind == auditstream.KindStart && k.Mode == away && say != nil {
		// Both times are the sender's own.
		booted, err1 := time.Parse(time.RFC3339, own.Booted)
		ended, err2 := time.Parse(time.RFC3339, k.Ended)
		if err1 == nil && err2 == nil && booted.Before(ended.Add(-time.Minute)) {
			say(Alarm{Kind: KindStayedUp, Stream: s.stream, Head: l.Head(), Text: "its goodbye said the host was going down, and the host has been up since before that"})
		} else if err1 != nil && l.N != 1 {
			say(Alarm{Kind: KindStayedUp, Stream: s.stream, Head: l.Head(), Text: "after the goodbye of its host it began without saying when the host did"})
		}
	} else if k.Mode == away && say != nil {
		say(Alarm{Kind: KindStayedUp, Stream: s.stream, Head: l.Head(), Text: "its goodbye said the host was going down, and it went on without a beginning"})
	}
	k.Mode, k.Ended = live, ""
	if own != nil && own.Kind == auditstream.KindGoodbye {
		why, err := s.cert.CheckGoodbye(l)
		switch {
		case err == nil:
			k.Mode, k.Ended = mode(why), l.Time
		case say != nil:
			say(Alarm{Kind: KindBadLine, Stream: s.stream, Head: l.Head(), Text: "a goodbye the sender's key did not sign"})
		}
	}
	if own != nil && own.Kind == auditstream.KindStart && own.TableError != "" && say != nil {
		say(Alarm{Kind: KindTable, Stream: s.stream, Head: l.Head(), Text: "the sender could not use its programs_file: the table that is built in stands alone, which shows less. Its start line says why"})
	}
	if own != nil && own.Kind == auditstream.KindWaiting && say != nil {
		say(Alarm{Kind: KindWaiting, Stream: s.stream, Head: l.Head(), Text: "the sender's spool is full, and a source there has begun to wait: what it throws away before there is room is lost"})
	}
	k.Rows.take(l, l.N <= k.Again, func(text string) {
		if say != nil {
			say(Alarm{Kind: KindRows, Stream: s.stream, Head: l.Head(), Text: text})
		}
	})
	k.Head = l.Head()
	if _, known := k.Lives[l.Life]; !known {
		k.Order = append(k.Order, l.Life)
	}
	k.Lives[l.Life] = k.Head
	s.ring[l.N%ringSize] = l.Hash
	if len(k.Order) > maxLives {
		delete(k.Lives, k.Order[0])
		k.Order = k.Order[1:]
	}
}

// day is the day a line that comes now belongs to. It never goes back, so a
// clock that does cannot open a closed file again.
func (s *store) day() string {
	day := s.now().UTC().Format(time.DateOnly)
	if d, _, ok := parseName(s.kept.File); ok && d > day {
		if !s.ahead {
			s.ahead = true
			s.alarm(Alarm{Kind: KindClock, Stream: s.stream, Text: "this receiver's clock was at " + d + " once and is behind that now: until then its files keep that day's name"})
		}
		return d
	}
	return day
}

// roll closes the file and begins the next.
func (s *store) roll(day string) error {
	n := 1
	if d, was, ok := parseName(s.kept.File); ok && d == day {
		n = was + 1
	}
	next := s.kept.clone()
	next.File = fileName(day, n)
	if err := s.writeState("begin", next); err != nil {
		return err
	}
	if s.cur != nil {
		if err := s.cur.Close(); err != nil {
			return err
		}
		s.cur = nil
		if err := s.data.Seal(path.Join(s.dir(), s.kept.File)); err != nil {
			return err
		}
	}
	s.kept.File = next.File
	cur, err := s.data.Append(path.Join(s.dir(), next.File))
	if err != nil {
		return err
	}
	s.cur, s.size = cur, 0
	return s.data.SyncDir(s.dir())
}

// append writes the lines that follow and returns the end of the stream as it
// is on the disk. After a refusal the lines before the refused one are kept; an
// error means the disk did not take them, and nothing of them counts.
func (s *store) append(raw [][]byte) (auditstream.Head, auditstream.Refusal, error) {
	if s.cur == nil {
		if err := s.load(); err != nil {
			return auditstream.Head{}, "", err
		}
	}
	var out bytes.Buffer
	var refused auditstream.Refusal
	var alarms []Alarm
	say := func(a Alarm) { alarms = append(alarms, a) }
	before := s.kept.clone()
	for _, b := range raw {
		l, err := auditstream.Parse(b)
		if err != nil || l.Stream != s.stream {
			say(Alarm{Kind: KindBadLine, Stream: s.stream, Head: s.kept.Head, Text: "what came after this line is no line of the stream"})
			refused = auditstream.NoBad
			break
		}
		h := s.kept.Head
		verdict := s.judge(l)
		if l.Life != h.Life && h.N > 0 && (verdict == auditstream.Gap || verdict == auditstream.Begins) && !s.mayBegin() {
			say(Alarm{Kind: KindBegins, Stream: s.stream, Head: h, Text: fmt.Sprintf("more than %d new lives in a day", livesADay)})
			refused = auditstream.NoLimit
			break
		}
		switch verdict {
		case auditstream.Same:
			continue
		case auditstream.Old:
			if h.N-l.N < ringSize && s.ring[l.N%ringSize] == l.Hash {
				continue
			}
			say(Alarm{Kind: KindRewritten, Stream: s.stream, Head: l.Head(), Text: fmt.Sprintf("line %d came again and is not the one this receiver has, or is too old to tell", l.N)})
			refused = auditstream.NoFork
		case auditstream.Fork:
			say(Alarm{Kind: KindFork, Stream: s.stream, Head: l.Head(), Text: fmt.Sprintf("line %d does not follow line %d, which this receiver has", l.N, h.N)})
			refused = auditstream.NoFork
		case auditstream.Gap:
			from := h.N + 1
			if l.Life != h.Life {
				from = 1
			}
			say(Alarm{Kind: KindGap, Stream: s.stream, Head: l.Head(), Text: fmt.Sprintf("lines %d to %d are missing", from, l.N-1)})
		case auditstream.Begins:
			if h.N > 0 {
				say(Alarm{Kind: KindBegins, Stream: s.stream, Head: h, Text: beginsText(l.Own(), h)})
			}
		}
		if refused != "" {
			break
		}
		out.Write(b)
		out.WriteByte('\n')
		s.take(l, say)
	}
	if err := s.write(out.Bytes(), before); err != nil {
		s.close()
		s.kept = before // nothing of them counts, not even for what look saves
		return auditstream.Head{}, "", err
	}
	for _, a := range alarms {
		s.alarm(a)
	}
	return s.kept.Head, refused, nil
}

func beginsText(o *auditstream.Own, h auditstream.Head) string {
	const lead = "the sender began a new life of the stream: "
	switch {
	case o == nil || o.Kind != auditstream.KindStart || o.Before == nil:
		return lead + fmt.Sprintf("it does not know the old one, which ends here at %d", h.N)
	case *o.Before == h:
		return lead + fmt.Sprintf("the old one ends at %d there and here", h.N)
	}
	return lead + fmt.Sprintf("the old one ends at %d there and at %d here; %d lines were numbered again", o.Before.N, h.N, o.Again)
}

func (s *store) mayBegin() bool {
	now := s.steady()
	for len(s.begun) > 0 && now.Sub(s.begun[0]) > 24*time.Hour {
		s.begun = s.begun[1:]
	}
	if len(s.begun) >= livesADay {
		return false
	}
	s.begun = append(s.begun, now)
	return true
}

func (s *store) write(b []byte, before snapshot) error {
	if len(b) == 0 {
		return nil
	}
	if day := s.day(); s.cur == nil || s.size >= s.maxFile || !strings.HasPrefix(s.kept.File, day+".") {
		// The next file begins before these lines.
		after := s.kept
		s.kept = before
		err := s.roll(day)
		after.File = s.kept.File
		s.kept = after
		if err != nil {
			return err
		}
	}
	if _, err := s.cur.Write(b); err != nil {
		s.fail()
		return err
	}
	if err := s.cur.Sync(); err != nil {
		s.fail()
		return err
	}
	s.size += int64(len(b))
	s.taken += int64(len(b))
	return nil
}

// fail remembers up to where the open file is good, and cuts the rest off at
// once if the disk lets it; load does it before it reads anything otherwise.
func (s *store) fail() {
	s.doubt.file, s.doubt.size = s.kept.File, s.size
	_ = s.settle()
}

// over reports whether the stream has brought more than most bytes in a day of
// the steady clock.
func (s *store) over(most int64) bool {
	if now := s.steady(); s.takenAt.IsZero() || now.Sub(s.takenAt) >= 24*time.Hour {
		s.taken, s.takenAt = 0, now
	}
	return s.taken > most
}

func (s *store) close() {
	if s.cur != nil {
		_ = s.cur.Close()
		s.cur = nil
	}
}

// saveSeen keeps the end of the stream apart from its files, so that files that
// are cut are seen at the next start, and how long nothing has come.
func (s *store) saveSeen() error {
	return s.writeState("seen", seenState{snapshot{Head: s.kept.Head}, s.silent})
}

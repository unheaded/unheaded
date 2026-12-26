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

	ring  [ringSize]string // hashes of the newest numbers, by number
	today int64            // bytes taken in the file's day
	begun []time.Time      // when lives began, the last day's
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
	Again int64                       `json:"again"` // lines of this life up to here were in the last one too
	Rows  rows                        `json:"rows"`
	Mode  mode                        `json:"mode"` // what the last line said of the time after it
	Ended string                      `json:"ended,omitempty"`
}

func (s *snapshot) clone() snapshot {
	c := *s
	c.Lives = make(map[string]auditstream.Head, len(s.Lives))
	for k, v := range s.Lives {
		c.Lives[k] = v
	}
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

func (s *store) readState(what string, v any) bool {
	b, err := disk.ReadFile(s.state, s.stateName(what))
	return err == nil && json.Unmarshal(b, v) == nil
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
func (s *store) load() error {
	if err := s.data.MkdirAll(s.dir()); err != nil {
		return err
	}
	names, err := files(s.data, s.dir())
	if err != nil {
		return err
	}
	s.kept, s.cur, s.size, s.today = snapshot{}, nil, 0, 0
	s.ring = [ringSize]string{}
	if !s.readState("begin", &s.kept) && len(names) > 0 {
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
	var seen snapshot
	if s.readState("seen", &seen) && seen.Head.N > s.kept.Lives[seen.Head.Life].N {
		s.alarm(Alarm{Kind: KindCut, Stream: s.stream, Head: seen.Head,
			Text: fmt.Sprintf("this receiver had line %d of life %s on its disk and now ends at %d: its files were cut or put back from a copy", seen.Head.N, seen.Head.Life, s.kept.Lives[seen.Head.Life].N)})
		if err := s.saveSeen(); err != nil {
			return err
		}
	}
	return nil
}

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
	for {
		b, err := auditstream.ReadLine(r)
		if err != nil {
			break
		}
		l, err := auditstream.Parse(b)
		if err != nil || l.Stream != s.stream {
			break
		}
		if v := s.judge(l); v == auditstream.Old || v == auditstream.Same || v == auditstream.Fork {
			break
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
	if !last {
		if day, _, _ := parseName(name); strings.HasPrefix(s.kept.File, day+".") {
			s.today += size
		}
		if len(rest) > 0 {
			s.alarm(Alarm{Kind: KindReceiver, Stream: s.stream, Text: fmt.Sprintf("the closed file %s is not as it was written, after byte %d", name, good)})
		}
		return nil
	}
	s.kept.File = name // also where what was known before is gone
	s.size = good
	s.today += good
	if len(rest) > 0 {
		if err := s.setAside(name, rest); err != nil {
			return err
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
	if err != nil || len(rest) == 0 {
		return err
	}
	return errors.Join(s.cur.Truncate(good), s.cur.Sync())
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
		}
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
	k.Rows.take(l, l.N <= k.Again, func(text string) {
		if say != nil {
			say(Alarm{Kind: KindRows, Stream: s.stream, Head: l.Head(), Text: text})
		}
	})
	k.Head = l.Head()
	k.Lives[l.Life] = k.Head
	s.ring[l.N%ringSize] = l.Hash
	if len(k.Lives) > maxLives {
		for life := range k.Lives {
			if life != l.Life {
				delete(k.Lives, life)
				break
			}
		}
	}
}

// day is the day a line that comes now belongs to. It never goes back, so a
// clock that does cannot open a closed file again.
func (s *store) day() string {
	day := s.now().UTC().Format(time.DateOnly)
	if d, _, ok := parseName(s.kept.File); ok && d > day {
		return d
	}
	return day
}

// roll closes the file and begins the next.
func (s *store) roll(day string) error {
	n := 1
	if d, was, ok := parseName(s.kept.File); ok && d == day {
		n = was + 1
	} else {
		s.today = 0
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
		switch s.judge(l) {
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
			if h.N > 0 && !s.mayBegin() {
				say(Alarm{Kind: KindBegins, Stream: s.stream, Head: h, Text: fmt.Sprintf("more than %d new lives in a day", livesADay)})
				refused = auditstream.NoLimit
				break
			}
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
	now := s.now()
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
		// Best effort: load does it again.
		_ = s.cur.Truncate(s.size)
		return err
	}
	if err := s.cur.Sync(); err != nil {
		return err
	}
	s.size += int64(len(b))
	s.today += int64(len(b))
	return nil
}

func (s *store) close() {
	if s.cur != nil {
		_ = s.cur.Close()
		s.cur = nil
	}
}

// saveSeen keeps the end of the stream apart from its files, so that files that
// are cut are seen at the next start.
func (s *store) saveSeen() error { return s.writeState("seen", snapshot{Head: s.kept.Head}) }

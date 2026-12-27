// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
)

// Report is what a look at a receiver's files found.
type Report struct {
	Stream  string           `json:"stream"`
	Files   int              `json:"files"`
	Lines   int64            `json:"lines"`
	Lives   int              `json:"lives"`
	Head    auditstream.Head `json:"head"`
	Breaks  []string         `json:"breaks"`            // at most maxBreaks
	More    bool             `json:"more,omitempty"`    // there are more
	Matched int              `json:"matched,omitempty"` // lines another receiver was told of that are the same here
	Told    int              `json:"told,omitempty"`    // of so many
	Torn    []string         `json:"torn,omitempty"`    // ends of files that were set aside; a power loss leaves a small one
}

const maxBreaks = 100

func (r *Report) add(format string, a ...any) {
	if len(r.Breaks) >= maxBreaks {
		r.More = true
		return
	}
	r.Breaks = append(r.Breaks, fmt.Sprintf(format, a...))
}

// walk gives each every line of a stream's files, in order, and tells bad of
// what is none.
func walk(data disk.FS, stream string, each func(*auditstream.Line), bad func(file string, n int64)) (int, error) {
	names, err := files(data, stream)
	if err != nil {
		return 0, err
	}
	for _, name := range names {
		f, err := data.Open(path.Join(stream, name))
		if err != nil {
			return 0, err
		}
		size, err := f.Size()
		if err != nil {
			_ = f.Close()
			return 0, err
		}
		r := auditstream.NewReader(io.NewSectionReader(f, 0, size))
		for n := int64(1); ; n++ {
			b, err := auditstream.ReadLine(r)
			if errors.Is(err, io.EOF) {
				break
			}
			if noRead(err) {
				_ = f.Close()
				return 0, fmt.Errorf("%s after line %d: %w", name, n-1, err)
			}
			var l *auditstream.Line
			if err == nil {
				l, err = auditstream.Parse(b)
			}
			if err != nil || l.Stream != stream {
				bad(name, n)
				if errors.Is(err, io.ErrUnexpectedEOF) {
					break
				}
				continue
			}
			each(l)
		}
		if err := f.Close(); err != nil {
			return 0, err
		}
	}
	return len(names), nil
}

// noRead reports whether ReadLine failed for the disk and not for what stands
// there. The same place fails again: it can be neither judged nor passed over.
func noRead(err error) bool {
	return err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, auditstream.ErrTooLong)
}

// Streams is every stream there are files of.
func Streams(data disk.FS) ([]string, error) {
	senders, err := data.List(".")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range senders {
		if !auditstream.ValidStream(s + "/x") {
			continue
		}
		parts, err := data.List(s)
		if err != nil {
			return nil, err
		}
		for _, p := range parts {
			if auditstream.ValidStream(s + "/" + p) {
				out = append(out, s+"/"+p)
			}
		}
	}
	return out, nil
}

// Verify reads every line of a stream again. told is what another receiver was
// told of this stream (Told): each of them has to be here, with that hash.
func Verify(data disk.FS, stream string, told []auditstream.Named) (*Report, error) {
	rep := &Report{Stream: stream, Breaks: []string{}}
	type place struct {
		life string
		n    int64
	}
	want := map[place]string{}
	for _, t := range told {
		if t.Stream != stream {
			continue
		}
		p := place{t.Life, t.N}
		if h, ok := want[p]; ok && h != t.Hash {
			rep.add("the other receiver was told two hashes of line %d of life %s", t.N, t.Life)
		}
		want[p] = t.Hash
	}
	rep.Told = len(want)
	ended := map[string]bool{}
	var r rows
	var again int64
	n, err := walk(data, stream, func(l *auditstream.Line) {
		rep.Lines++
		h := rep.Head
		if l.Life != h.Life {
			rep.Lives++
			if ended[l.Life] {
				rep.add("line %d of life %s stands after another life", l.N, l.Life)
			}
			ended[h.Life] = true
			again = 0
			if o := l.Own(); o != nil && o.Kind == auditstream.KindStart && l.N == 1 {
				again = 1 + o.Again
			}
		}
		switch h.Judge(l) {
		case auditstream.Gap:
			from := h.N + 1
			if l.Life != h.Life {
				from = 1
			}
			rep.add("lines %d to %d of life %s are missing", from, l.N-1, l.Life)
		case auditstream.Fork:
			rep.add("line %d of life %s does not follow the one before it", l.N, l.Life)
		case auditstream.Same, auditstream.Old:
			rep.add("line %d of life %s stands after line %d", l.N, l.Life, h.N)
		}
		r.take(l, l.N <= again, func(text string) { rep.add("line %d of life %s: %s", l.N, l.Life, text) })
		p := place{l.Life, l.N}
		if hash, ok := want[p]; ok {
			if hash == l.Hash {
				rep.Matched++
			} else {
				rep.add("line %d of life %s is not the one the other receiver was told of", l.N, l.Life)
			}
			delete(want, p)
		}
		rep.Head = l.Head()
	}, func(file string, n int64) { rep.add("%s, line %d: no line of the stream as it was written", file, n) })
	if err != nil {
		return nil, err
	}
	rep.Files = n
	if err := torn(data, stream, rep); err != nil {
		return nil, err
	}
	for p := range want {
		rep.add("line %d of life %s, which the other receiver was told of, is not here", p.n, p.life)
	}
	return rep, nil
}

// torn names what was set aside, and calls it a break where it is more than a
// batch that was never acknowledged.
func torn(data disk.FS, stream string, rep *Report) error {
	names, err := data.List(stream)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !strings.HasSuffix(name, ".torn") {
			continue
		}
		b, err := disk.ReadFile(data, path.Join(stream, name))
		if err != nil {
			return err
		}
		rep.Torn = append(rep.Torn, name)
		if len(b) > tail {
			rep.add("%s holds %d bytes: more than a power loss leaves", name, len(b))
		}
	}
	return nil
}

// Told is every line of a sender's full stream that the lines of another of its
// streams name: what this receiver can hold the other one's copy against.
func Told(data disk.FS, stream string, each func(auditstream.Named) error) (damaged int64, err error) {
	sender, _, _ := strings.Cut(stream, "/")
	full := sender + "/" + auditstream.PartFull
	if stream == full {
		return 0, nil
	}
	var last auditstream.Named
	var failed error
	say := func(n auditstream.Named) {
		if failed == nil && n != last && n.N > 0 {
			failed = each(n)
			last = n
		}
	}
	_, err = walk(data, stream, func(l *auditstream.Line) {
		if o := l.Own(); o != nil && o.Other != nil {
			say(*o.Other)
		}
		if h, err := auditstream.ParseOf(l.Place); err == nil {
			say(auditstream.Named{Stream: full, Head: h})
		}
	}, func(string, int64) { damaged++ })
	return damaged, errors.Join(err, failed)
}

// End is the last line of what the heads command writes: without it, or with
// another count, a part of the file is missing.
type End struct {
	End   bool `json:"end"`
	Lines int  `json:"lines"`
}

// ReadTold reads what the heads command wrote: one JSON object a line.
func ReadTold(r io.Reader) ([]auditstream.Named, error) {
	dec := json.NewDecoder(r)
	var out []auditstream.Named
	for {
		var n struct {
			auditstream.Named
			End
		}
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file has no end: a part of it is missing")
		}
		if err != nil {
			return nil, err
		}
		if n.End.End {
			if n.Lines != len(out) || dec.More() {
				return nil, fmt.Errorf("the file says it has %d lines and has %d", n.Lines, len(out))
			}
			return out, nil
		}
		if !auditstream.ValidStream(n.Stream) || !auditstream.ValidLife(n.Life) || n.N < 1 {
			return nil, errors.New("not what the heads command writes")
		}
		out = append(out, n.Named)
	}
}

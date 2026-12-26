// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package auditstream is the audit stream that leaves the house (ADR-167): one
// JSON line an event, numbered and chained, and the TLS link it travels on.
// spool keeps the lines on the sender's disk, tap reads the sources, send and
// receive are the two ends. docs/battle-plans/S-AUDIT-STREAM-battle-plan.md has
// the format and the reasons, wiki/Audit-Stream.md the operation.
//
// This package and receive import the standard library and pkg/tls/aes256 only
// (receive also pkg/audit/chain): the receiver runs on a box with nothing else
// of this project.
package auditstream

import (
	"bytes"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

const (
	// Version is the line format.
	Version = 1
	// MaxLine bounds a line, its newline included. A row of audit_events may
	// hold 64 KiB of JSON, which is escaped once more inside a line.
	MaxLine = 512 << 10
	// SourceStream is the source of the lines the sender writes about itself.
	SourceStream = "stream"
	// NoHash is what the first line of a life names as the line before it.
	NoHash = "000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000"

	// maxNumber leaves room to count on, and is what every reader of JSON holds.
	maxNumber = 1 << 53

	timeFormat = "2006-01-02T15:04:05.000000Z"
	hashMark   = `,"h":"`
)

var (
	streamRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}/[a-z0-9][a-z0-9-]{0,31}$`)
	lifeRE   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hashRE   = regexp.MustCompile(`^[0-9a-f]{96}$`)
	sourceRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

// ValidStream reports whether s names a stream: sender/part, both of them safe
// as the name of a directory.
func ValidStream(s string) bool { return streamRE.MatchString(s) }

// ValidLife reports whether s is the name of a life.
func ValidLife(s string) bool { return lifeRE.MatchString(s) }

// NewLife names a new life of a stream.
func NewLife() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Record is an event before it has a number.
type Record struct {
	Source string          // which tap
	At     string          // when the source says it happened, as it says it
	Place  string          // where the source had it: what the tap goes on from
	Data   json.RawMessage // a JSON object, blanked already
}

// Line is a record with its place in a stream.
type Line struct {
	Stream string
	Life   string
	N      int64
	Time   string
	Record
	Prev string
	Hash string
}

// Head is the end of a stream as somebody knows it. The zero Head is a stream
// with nothing in it.
type Head struct {
	Life string `json:"life"`
	N    int64  `json:"n"`
	Hash string `json:"hash"`
}

// Head is the place of the line itself.
func (l *Line) Head() Head { return Head{Life: l.Life, N: l.N, Hash: l.Hash} }

// Next is the line of r after h, which must be of a life. It fails for a record
// no line can hold.
func (h Head) Next(stream string, now time.Time, r Record) ([]byte, Head, error) {
	l := Line{Stream: stream, Life: h.Life, N: h.N + 1, Time: now.UTC().Format(timeFormat), Record: r, Prev: h.Hash}
	if h.N == 0 {
		l.Prev = NoHash
	}
	l.At, l.Place = strings.ToValidUTF8(l.At, "\uFFFD"), strings.ToValidUTF8(l.Place, "\uFFFD")
	b := l.body()
	l.Hash = sum(b)
	b = l.close(b)
	if _, err := Parse(b); err != nil {
		return nil, h, err
	}
	return b, l.Head(), nil
}

// body is every byte of the line the hash is over.
func (l *Line) body() []byte {
	b := make([]byte, 0, len(l.Data)+512)
	b = fmt.Appendf(b, `{"v":%d,"s":`, Version)
	b = appendString(b, l.Stream)
	b = appendString(append(b, `,"e":`...), l.Life)
	b = fmt.Appendf(b, `,"n":%d,"t":`, l.N)
	b = appendString(b, l.Time)
	b = appendString(append(b, `,"src":`...), l.Source)
	b = appendString(append(b, `,"at":`...), l.At)
	b = appendString(append(b, `,"c":`...), l.Place)
	b = append(append(b, `,"d":`...), l.Data...)
	return appendString(append(b, `,"p":`...), l.Prev)
}

func (l *Line) close(body []byte) []byte {
	return append(append(append(body, hashMark...), l.Hash...), '"', '}')
}

func sum(b []byte) string {
	h := sha512.Sum384(b)
	return hex.EncodeToString(h[:])
}

func appendString(dst []byte, s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return append(dst, bytes.TrimSuffix(b.Bytes(), []byte("\n"))...)
}

// ErrHash is a line whose contents do not give its hash.
var ErrHash = errors.New("the line does not give its hash")

// Parse reads one line without its newline. There is one spelling of a line:
// anything else that would read the same is refused, so what a person sees in
// the file is what was hashed. It does not know what comes before the line
// (Head.Judge).
func Parse(b []byte) (*Line, error) {
	if len(b) >= MaxLine {
		return nil, fmt.Errorf("a line of %d bytes; the most is %d", len(b), MaxLine-1)
	}
	var w struct {
		V   int             `json:"v"`
		S   string          `json:"s"`
		E   string          `json:"e"`
		N   int64           `json:"n"`
		T   string          `json:"t"`
		Src string          `json:"src"`
		At  string          `json:"at"`
		C   string          `json:"c"`
		D   json.RawMessage `json:"d"`
		P   string          `json:"p"`
		H   string          `json:"h"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("no line: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("no line: something after it")
	}
	l := &Line{Stream: w.S, Life: w.E, N: w.N, Time: w.T, Record: Record{Source: w.Src, At: w.At, Place: w.C, Data: w.D}, Prev: w.P, Hash: w.H}
	switch {
	case w.V != Version:
		return nil, fmt.Errorf("version %d; this program knows %d", w.V, Version)
	case !ValidStream(l.Stream):
		return nil, errors.New("no name of a stream")
	case !ValidLife(l.Life):
		return nil, errors.New("no name of a life")
	case l.N < 1 || l.N > maxNumber:
		return nil, errors.New("numbers go from 1 to 2^53")
	case !sourceRE.MatchString(l.Source):
		return nil, errors.New("no name of a source")
	case !hashRE.MatchString(l.Prev), !hashRE.MatchString(l.Hash):
		return nil, errors.New("no hash")
	case (l.N == 1) != (l.Prev == NoHash):
		return nil, errors.New("only line 1 follows none")
	case len(l.Data) == 0 || l.Data[0] != '{':
		return nil, errors.New("the data is no JSON object")
	}
	if t, err := time.Parse(timeFormat, l.Time); err != nil || t.Format(timeFormat) != l.Time {
		return nil, errors.New("no time")
	}
	var c bytes.Buffer
	if err := json.Compact(&c, l.Data); err != nil || !bytes.Equal(c.Bytes(), l.Data) {
		return nil, errors.New("the data is not compact")
	}
	body := l.body()
	hash := sum(body)
	if !bytes.Equal(l.close(body), b) {
		return nil, errors.New("another spelling of a line")
	}
	if hash != l.Hash {
		return nil, ErrHash
	}
	return l, nil
}

// Verdict is how a line stands to the end of its stream.
type Verdict string

// The verdicts of Head.Judge.
const (
	Next   Verdict = "next"   // it follows
	Same   Verdict = "same"   // it is the newest one again
	Old    Verdict = "old"    // its number is taken: the same line again, or another in its place
	Fork   Verdict = "fork"   // the next number, but it follows another line
	Gap    Verdict = "gap"    // numbers are missing before it
	Begins Verdict = "begins" // the first line of another life
)

// Judge says how l stands to h. It does not look at l's own hash: Parse did.
func (h Head) Judge(l *Line) Verdict {
	switch {
	case l.Life != h.Life && l.N == 1:
		return Begins
	case l.Life != h.Life:
		return Gap
	case l.N > h.N+1:
		return Gap
	case l.N == h.N && l.Hash == h.Hash:
		return Same
	case l.N <= h.N:
		return Old
	case h.N > 0 && l.Prev != h.Hash:
		return Fork
	}
	return Next
}

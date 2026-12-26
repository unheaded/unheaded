// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auditstream

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Kinds of the sender's own lines (source SourceStream).
const (
	KindStart   = "start"
	KindBeat    = "beat"
	KindLost    = "lost"
	KindDropped = "dropped"
	KindGoodbye = "goodbye"
	KindWaiting = "waiting" // a tap has begun to wait: the spool is full
)

// Reasons of a goodbye.
const (
	WhyHost    = "host"    // the host is going down
	WhyProgram = "program" // only the program is
)

// Own is the data of a line the sender writes about itself. Which fields it has
// follows from the kind.
type Own struct {
	Kind string `json:"k"`

	// start
	Before *Head  `json:"before,omitempty"` // the end of the life that went before, as the sender had it
	Had    *Head  `json:"had,omitempty"`    // and as the receiver said it had it, where that began this life
	Why    string `json:"why,omitempty"`    // why a life or a goodbye
	Again  int64  `json:"again,omitempty"`  // lines of the old life numbered again after this one
	Clean  *bool  `json:"clean,omitempty"`  // whether a goodbye went before
	Booted string `json:"booted,omitempty"` // when the host started
	// Table is the SHA-384 of what says which words of a command line are shown;
	// TableError is why the author's file is not part of it.
	Table      string `json:"table,omitempty"`
	TableError string `json:"table_error,omitempty"`

	// beat
	Backlog int64             `json:"backlog,omitempty"` // lines not acknowledged
	Waiting []string          `json:"waiting,omitempty"` // taps held up by a full spool
	Failing map[string]string `json:"failing,omitempty"` // taps that cannot read, and why
	Lost    map[string]int64  `json:"lost,omitempty"`    // events lost since the program began, by source
	Places  map[string]string `json:"places,omitempty"`  // how far each tap has read
	Other   *Named            `json:"other,omitempty"`   // the newest line of the other stream

	// lost, dropped
	Source string `json:"source,omitempty"`
	Count  int64  `json:"count,omitempty"` // -1: nobody can say
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`

	// goodbye
	Signature []byte `json:"sig,omitempty"`
}

// Named is the end of a named stream.
type Named struct {
	Stream string `json:"stream"`
	Head
}

// Record is o as a record.
func (o Own) Record(now time.Time) Record {
	b, err := marshal(o)
	if err != nil { // no field of Own can fail
		b = []byte(`{"k":"lost","why":"the line could not be written"}`)
	}
	return Record{Source: SourceStream, At: now.UTC().Format(timeFormat), Data: b}
}

// Own reads the data of one of the sender's own lines; nil for any other.
func (l *Line) Own() *Own {
	if l.Source != SourceStream {
		return nil
	}
	var o Own
	if json.Unmarshal(l.Data, &o) != nil {
		return &Own{}
	}
	return &o
}

func marshal(v any) ([]byte, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return []byte(strings.TrimSuffix(b.String(), "\n")), nil
}

// Marshal is v as the compact JSON a line's data is.
func Marshal(v any) (json.RawMessage, error) { return marshal(v) }

// goodbyeText is what a goodbye's signature is over: the line it follows, so it
// is good for one place of one life only.
func goodbyeText(stream string, after Head, why string) []byte {
	return []byte("unheaded audit stream v1 goodbye\n" + stream + "\n" + after.Life + "\n" + strconv.FormatInt(after.N, 10) + "\n" + after.Hash + "\n" + why + "\n")
}

// Goodbye is the last record of a stream that ends on purpose after h.
func (k *Key) Goodbye(stream string, h Head, why string, now time.Time) (Record, error) {
	sig, err := k.sign(goodbyeText(stream, h, why))
	if err != nil {
		return Record{}, err
	}
	return Own{Kind: KindGoodbye, Why: why, Signature: sig}.Record(now), nil
}

// CheckGoodbye verifies the signature of the goodbye l against the sender's
// certificate, and gives its reason.
func (c *Cert) CheckGoodbye(l *Line) (why string, err error) {
	o := l.Own()
	if o == nil || o.Kind != KindGoodbye {
		return "", errors.New("no goodbye")
	}
	if o.Why != WhyHost && o.Why != WhyProgram {
		return "", fmt.Errorf("a goodbye for %q", o.Why)
	}
	return o.Why, c.verify(goodbyeText(l.Stream, Head{Life: l.Life, N: l.N - 1, Hash: l.Prev}, o.Why), o.Signature)
}

// Of names a line of another stream, as the place of a line made from it.
func (h Head) Of() string { return h.Life + ":" + strconv.FormatInt(h.N, 10) + ":" + h.Hash }

// ParseOf reads what Head.Of wrote.
func ParseOf(s string) (Head, error) {
	p := strings.Split(s, ":")
	if len(p) != 3 || !ValidLife(p[0]) || !hashRE.MatchString(p[2]) {
		return Head{}, errors.New("no place of a line")
	}
	n, err := strconv.ParseInt(p[1], 10, 64)
	if err != nil || n < 1 {
		return Head{}, errors.New("no place of a line")
	}
	return Head{Life: p[0], N: n, Hash: p[2]}, nil
}

// SourceAuditEvents is the source of the Well's audit_events: the data is a
// chain.Row, or a Withheld.
const SourceAuditEvents = "audit_events"

// Withheld stands for a row of audit_events that must not leave as it is: its
// place in the Well's chain, without its contents.
type Withheld struct {
	Withheld string `json:"withheld"` // why
	Seq      int64  `json:"chain_seq"`
	Previous string `json:"previous_hash"`
	Hash     string `json:"chain_hash"`
}

// PartFull is the part of a sender's name for the stream that has everything;
// the lines of its other streams are made from it.
const PartFull = "full"

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"bufio"
	"os"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auditstream"
)

// TestMeasure reads a real log of auditd's and says what it would make of the
// stream: AUDIT_STREAM_MEASURE=/var/log/audit/audit.log.1. It prints counts and
// sizes, never a line.
func TestMeasure(t *testing.T) {
	name := os.Getenv("AUDIT_STREAM_MEASURE")
	if name == "" {
		t.Skip("AUDIT_STREAM_MEASURE names no log")
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	e, j := &Exec{}, &joiner{}
	head := auditstream.Head{Life: auditstream.NewLife()}
	kinds := map[string]int{}
	var first, last eventID
	var bytes, unread, blankings, long int
	began := time.Now()
	take := func(all bool) {
		for _, ev := range j.take(all) {
			r, err := e.record(ev)
			if err != nil {
				t.Fatal(err)
			}
			b, next, err := head.Next("west/full", time.Now(), r)
			if err != nil {
				t.Fatalf("no line: %v", err)
			}
			head = next
			bytes += len(b) + 1
			long = max(long, len(b))
			blankings += strings.Count(string(b), "[REDACTED:")
			kinds[ev.recs[0].kind]++
			if first == (eventID{}) {
				first = ev.id
			}
			last = ev.id
		}
	}
	r := bufio.NewScanner(f)
	r.Buffer(nil, 4<<20)
	for r.Scan() {
		rec, ok := parseRecord(r.Text())
		if !ok {
			unread++
			continue
		}
		j.add(rec)
		take(false)
	}
	take(true)
	took, span := time.Since(began), time.Duration(last.ms-first.ms)*time.Millisecond
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d MiB of log over %s: %d lines, %d MiB (%d bytes a line, the longest %d), %.1f lines a second, %.0f MiB a day; %d blankings, %d records not read; %.0f lines a second here",
		st.Size()>>20, span.Round(time.Second), head.N, bytes>>20, bytes/int(head.N), long, float64(head.N)/span.Seconds(), float64(bytes)/span.Seconds()*86400/(1<<20), blankings, unread, float64(head.N)/took.Seconds())
	t.Logf("first records: %v", kinds)
}

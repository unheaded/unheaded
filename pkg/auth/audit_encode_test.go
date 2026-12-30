// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sameAsEncodingJSON fails unless the audit line of e is, byte for byte, what
// encoding/json writes for it, and so parses back to the same event.
func sameAsEncodingJSON(t *testing.T, e AuditEvent) {
	t.Helper()
	want, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	got := appendAuditEvent(nil, &e)
	if !bytes.Equal(got, want) {
		t.Fatalf("the audit line is not what encoding/json writes\n got: %s\nwant: %s", got, want)
	}
	var back, backWant AuditEvent
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatalf("the audit line does not parse: %v\n%s", err, got)
	}
	if err := json.Unmarshal(want, &backWant); err != nil {
		t.Fatal(err)
	}
	if back != backWant {
		t.Fatalf("the audit line parses to another event\n got: %+v\nwant: %+v", back, backWant)
	}
	if bytes.Count(got, []byte("\n")) != 1 {
		t.Fatalf("an event is not one line: %q", got)
	}
}

// auditNasties are the strings that an encoder gets wrong: what must be
// escaped, what must not, and what is not text at all.
var auditNasties = []string{
	"", "plain", `quote " inside`, `back\slash`, `\"`, `\\`, `\u0041 not an escape`,
	"new\nline", "carriage\rreturn", "tab\there", "back\bspace", "form\ffeed", "nul\x00byte", "escape\x1b[31m", "unit\x1fsep",
	"del\x7fete", "<script>alert(1)</script>", "a&b", "a<b>c", "'single'", "/api/v1/x?y=1&z=<2>",
	"line\u2028separator", "paragraph\u2029separator", "\u2027 and \u202a are their neighbours", "replacement \ufffd itself",
	"é", "日本語", "🙂", "mixed é\x00\"\\<🙂>\u2028",
	"\xff", "\xfe\xff", "cut \xc3", "cut \xe2\x82", "cut \xf0\x9f\x99", "\x80 lone continuation", "overlong \xc0\xaf",
	"surrogate \xed\xa0\x80", "too high \xf4\x90\x80\x80", "\xe2\x80", "ends in \xe2\x80\xa8", "\xe2\x80\xa9 starts",
	strings.Repeat("a", 600), strings.Repeat("\"", 300), strings.Repeat("\xff", 300), strings.Repeat("\u2028", 200),
}

func init() {
	var all strings.Builder
	for b := 0; b < 256; b++ {
		auditNasties = append(auditNasties, string([]byte{byte(b)}), "x"+string([]byte{byte(b)})+"y")
		all.WriteByte(byte(b))
	}
	auditNasties = append(auditNasties, all.String())
}

// Every field takes every nasty string, alone and with the others empty or
// set, and the line is what encoding/json writes: escapes, omitted empty
// fields, field order and all.
func TestAuditLine_IsWhatEncodingJSONWrites(t *testing.T) {
	set := func(e *AuditEvent, field int, s string) {
		*[]*string{&e.Timestamp, &e.EventType, &e.Result, &e.Subject, &e.Service, &e.Endpoint, &e.Method, &e.IP, &e.Client, &e.Via, &e.Reason, &e.StatusClass}[field] = s
	}
	for _, s := range auditNasties {
		for field := 0; field < 12; field++ {
			var alone AuditEvent
			set(&alone, field, s)
			sameAsEncodingJSON(t, alone)
			full := AuditEvent{"2026-12-25T00:00:00Z", AuditUnauthorized, "denied", "sub", "svc", "/x", "GET", "192.0.2.1", "198.51.100.7", "trusted", "why", 401, "4xx"}
			set(&full, field, s)
			sameAsEncodingJSON(t, full)
		}
		sameAsEncodingJSON(t, AuditEvent{s, s, s, s, s, s, s, s, s, s, s, -1, s})
	}
	// Every pattern of empty and set optional fields.
	for mask := 0; mask < 1<<12; mask++ {
		var e AuditEvent
		for field := 0; field < 12; field++ {
			if mask&(1<<field) != 0 {
				set(&e, field, fmt.Sprintf("f%d", field))
			}
		}
		sameAsEncodingJSON(t, e)
	}
}

// The same for strings nobody thought of: bytes drawn from the classes an
// encoder treats differently, cut and joined at random. The seed is fixed,
// so a failure is the same failure every run.
func TestAuditLine_RandomFieldsAreWhatEncodingJSONWrites(t *testing.T) {
	rng := rand.New(rand.NewSource(20261225))
	pieces := append([]string{}, auditNasties...)
	random := func() string {
		var b strings.Builder
		for n := rng.Intn(6); n > 0; n-- {
			switch rng.Intn(4) {
			case 0:
				b.WriteString(pieces[rng.Intn(len(pieces))])
			case 1:
				b.WriteByte(byte(rng.Intn(256)))
			case 2:
				b.WriteRune(rune(rng.Intn(0x110000)))
			default:
				p := pieces[rng.Intn(len(pieces))]
				b.WriteString(p[:rng.Intn(len(p)+1)]) // cut anywhere, inside a rune too
			}
		}
		return b.String()
	}
	for i := 0; i < 20000; i++ {
		sameAsEncodingJSON(t, AuditEvent{random(), random(), random(), random(), random(), random(), random(), random(), random(), random(), random(), rng.Intn(3) * rng.Intn(600), random()})
	}
}

// FuzzAuditLine: go test runs the seeds; `go test -fuzz FuzzAuditLine
// ./pkg/auth/` looks for more.
func FuzzAuditLine(f *testing.F) {
	for i, s := range auditNasties {
		o := auditNasties[(i*7+3)%len(auditNasties)]
		f.Add(s, o, "denied", s, "svc", o, "GET", s, o, s, o, 100*(i%6), s)
	}
	f.Fuzz(func(t *testing.T, ts, typ, result, subject, service, endpoint, method, ip, client, via, reason string, status int, class string) {
		sameAsEncodingJSON(t, AuditEvent{ts, typ, result, subject, service, endpoint, method, ip, client, via, reason, status, class})
	})
}

// countingWriter keeps every Write apart.
type countingWriter struct{ writes [][]byte }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.writes = append(c.writes, append([]byte(nil), p...))
	return len(p), nil
}

// Log hands the writer one event in one Write, whole, before it returns, and
// what it writes is what encoding/json writes for the event with the stamp,
// the service and the caps applied.
func TestAuditLogger_OneWriteAnEventWholeAndInOrder(t *testing.T) {
	var w countingWriter
	l := NewAuditLogger(&w, "svc")
	long := strings.Repeat("p", maxAuditField+50)
	events := []AuditEvent{
		{Timestamp: "2026-12-25T10:00:00Z", EventType: AuditAuthenticated, Result: resultAllowed, Subject: `who "quoted" <b>`, Endpoint: "/a\nb", Method: "GET", IP: "192.0.2.1"},
		{Timestamp: "2026-12-25T10:00:01Z", EventType: AuditUnauthorized, Result: "denied", Endpoint: long, Method: long, Reason: "bad \xff bytes \u2028"},
		{Timestamp: "2026-12-25T10:00:02Z", EventType: AuditRBACDenied, Result: "denied", Service: "other", Subject: long},
	}
	for i, e := range events {
		l.Log(e)
		if len(w.writes) != i+1 {
			t.Fatalf("after event %d the writer has had %d writes: not one write an event, made before Log returns", i, len(w.writes))
		}
		want := e
		if want.Service == "" {
			want.Service = "svc"
		}
		want.Endpoint, want.Method = capAuditField(want.Endpoint), capAuditField(want.Method)
		line, _ := json.Marshal(want)
		if got := w.writes[i]; !bytes.Equal(got, append(line, '\n')) {
			t.Fatalf("event %d was written as\n%s\nwant\n%s", i, got, line)
		}
	}
}

// The stamp is the second the event was logged in, UTC, RFC 3339, and it is
// right in every second the clock shows, also when the clock steps back.
func TestAuditLogger_StampsTheSecond(t *testing.T) {
	saved := auditTimeNow
	t.Cleanup(func() { auditTimeNow = saved })
	var now atomic.Pointer[time.Time]
	auditTimeNow = func() time.Time { return *now.Load() }
	var w countingWriter
	l := NewAuditLogger(&w, "svc")
	// Not on the second: a stamp is to the second, with no fraction.
	start := time.Date(2026, 12, 25, 23, 59, 58, 123456789, time.FixedZone("east", 3*3600))
	for i, step := range []time.Duration{0, 300 * time.Millisecond, 999 * time.Millisecond, time.Second, 2 * time.Second, 2*time.Second + 1, time.Second, -time.Hour, 0, 86400 * time.Second} {
		at := start.Add(step)
		now.Store(&at)
		l.Log(AuditEvent{EventType: "test"})
		var e AuditEvent
		if err := json.Unmarshal(w.writes[i], &e); err != nil {
			t.Fatal(err)
		}
		if want := at.UTC().Format(time.RFC3339); e.Timestamp != want {
			t.Fatalf("step %v stamped %s, want %s", step, e.Timestamp, want)
		}
		if len(e.Timestamp) != len("2026-12-25T20:59:58Z") || strings.Contains(e.Timestamp, ".") {
			t.Fatalf("step %v stamped %s: not a whole second", step, e.Timestamp)
		}
	}
	// A stamp the caller gives is kept.
	l.Log(AuditEvent{Timestamp: "given", EventType: "test"})
	if !bytes.Contains(w.writes[len(w.writes)-1], []byte(`"timestamp":"given"`)) {
		t.Fatalf("the caller's stamp was replaced: %s", w.writes[len(w.writes)-1])
	}
}

// A line costs no allocation once the logger is warm: not to the writer of a
// test, and not to a file.
func TestAuditLogger_ALineAllocatesNothing(t *testing.T) {
	if raceDetector {
		t.Skip("the race detector empties sync.Pool on purpose")
	}
	e := benchAuditEvent
	e.Subject, e.Reason = `needs "escaping" <too>`, "and a reason"
	discard := NewAuditLogger(io.Discard, "svc")
	if n := testing.AllocsPerRun(2000, func() { discard.Log(e) }); n != 0 {
		t.Errorf("%v allocations a line to io.Discard, want 0", n)
	}
	f, err := openRotatingFile(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 2)
	if err != nil {
		t.Fatal(err)
	}
	file := NewAuditLogger(f, "svc")
	defer file.Close()
	if n := testing.AllocsPerRun(2000, func() { file.Log(e) }); n != 0 {
		t.Errorf("%v allocations a line to a file, want 0", n)
	}
}

// overlapWriter notes when two Writes are inside it at once.
type overlapWriter struct {
	inside   atomic.Int32
	overlaps atomic.Int32
	writes   atomic.Int32
}

func (o *overlapWriter) Write(p []byte) (int, error) {
	if o.inside.Add(1) > 1 {
		o.overlaps.Add(1)
	}
	time.Sleep(20 * time.Microsecond)
	o.inside.Add(-1)
	o.writes.Add(1)
	return len(p), nil
}

// A writer that does not order its own writes gets them one at a time from
// the logger: only a rotating file, which locks for itself, is written
// without the logger's lock.
func TestAuditLogger_OrdersWritesToAPlainWriter(t *testing.T) {
	var w overlapWriter
	l := NewAuditLogger(&w, "svc")
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				l.Log(AuditEvent{EventType: "test"})
			}
		}()
	}
	wg.Wait()
	if w.writes.Load() != 800 || w.overlaps.Load() != 0 {
		t.Fatalf("%d writes, %d of them while another was inside the writer", w.writes.Load(), w.overlaps.Load())
	}
}

// A line longer than a buffer worth keeping is written whole, and its buffer
// does not go back to the pool to be held for ever.
func TestAuditLogger_ALongLinesBufferIsNotKept(t *testing.T) {
	if raceDetector {
		t.Skip("the race detector empties sync.Pool on purpose")
	}
	var w countingWriter
	l := NewAuditLogger(&w, "svc")
	long := strings.Repeat("s", 4*auditBufferKeep)
	l.Log(AuditEvent{Timestamp: "t", EventType: "test", Subject: long})
	if len(w.writes) != 1 || !bytes.Contains(w.writes[0], []byte(long)) {
		t.Fatal("a long line was not written whole in one write")
	}
	// What this goroutine put back last is what it gets first.
	buf := auditBuffers.Get().(*[]byte)
	defer auditBuffers.Put(buf)
	if cap(*buf) > auditBufferKeep {
		t.Fatalf("the pool holds a buffer of %d bytes after one long line, want at most %d", cap(*buf), auditBufferKeep)
	}
	// And a line of ordinary length does go back.
	l.Log(AuditEvent{Timestamp: "t", EventType: "test", Subject: strings.Repeat("s", 1024)})
	kept := auditBuffers.Get().(*[]byte)
	defer auditBuffers.Put(kept)
	if cap(*kept) < 1024 {
		t.Fatalf("the buffer of an ordinary line did not go back to the pool (got one of %d bytes)", cap(*kept))
	}
}

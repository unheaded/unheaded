// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"bytes"
	"errors"
	"net"
	"net/textproto"
	"path"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
	"unheaded/pkg/auditstream/disk/memdisk"
)

// badSector is a disk that cannot read one place of the files whose name has
// suffix: tries times, or for ever when tries is negative.
type badSector struct {
	disk.FS
	suffix string
	at     int64
	tries  int
	asked  int
}

type badSectorFile struct {
	disk.File
	d *badSector
}

func (d *badSector) Open(name string) (disk.File, error) {
	f, err := d.FS.Open(name)
	if err != nil || !strings.HasSuffix(name, d.suffix) {
		return f, err
	}
	return badSectorFile{f, d}, nil
}

func (f badSectorFile) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) <= f.d.at || off > f.d.at || f.d.tries == 0 {
		return f.File.ReadAt(p, off)
	}
	f.d.tries--
	if f.d.asked++; f.d.asked > 1000 {
		panic("the same bad place was read a thousand times")
	}
	n, err := f.File.ReadAt(p[:f.d.at-off], off)
	if err != nil {
		return n, err
	}
	return n, syscall.EIO
}

// A place the disk cannot read ends a look at the files with that error. It is
// no bad line: the next read fails at the same place, without an end.
func TestSweep_VerifyEndsAtABadSector(t *testing.T) {
	data := memdisk.New()
	s, _ := testStore(t, data, memdisk.New())
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 4)
	if _, _, err := s.append(ls); err != nil {
		t.Fatal(err)
	}
	bad := func() *badSector {
		return &badSector{FS: data, suffix: ".jsonl", at: int64(len(ls[0])) + 10, tries: -1}
	}
	if _, err := Verify(bad(), "west/full", nil); !errors.Is(err, syscall.EIO) {
		t.Errorf("verify: %v", err)
	}
	if _, err := Told(bad(), "west/zhen", func(auditstream.Named) error { return nil }); err != nil {
		t.Errorf("a stream without files: %v", err)
	}
}

// Lines after a place that could not be read once were acknowledged: they stay
// in the file and are read at the next load.
func TestSweep_AReadErrorCutsNoLine(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	s, _ := testStore(t, data, state)
	ls, end := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 4)
	if _, _, err := s.append(ls); err != nil {
		t.Fatal(err)
	}
	file := path.Join("west/full", s.kept.File)
	whole := data.Read(file)
	s, said := testStore(t, &badSector{FS: data, suffix: ".jsonl", at: int64(len(ls[0])) + 10, tries: 1}, state)
	if err := s.load(); !errors.Is(err, syscall.EIO) {
		t.Errorf("the load: %v", err)
	}
	if !bytes.Equal(data.Read(file), whole) {
		t.Errorf("the file was cut from %d to %d bytes", len(whole), len(data.Read(file)))
	}
	if err := s.load(); err != nil || s.kept.Head != end || len(*said) != 0 {
		t.Errorf("again: %v, at line %d of %d, %v", err, s.kept.Head.N, end.N, *said)
	}
}

// A load that fails leaves the end of the stream as it was known. look writes it
// to seen.json, and a lower one there hides a cut from the next start.
func TestSweep_AFailedLoadKeepsTheEnd(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	s, _ := testStore(t, data, state)
	ls, end := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 9)
	for _, l := range ls { // over more than one file
		if _, _, err := s.append([][]byte{l}); err != nil {
			t.Fatal(err)
		}
	}
	s.kept.Mode = away
	s.close()
	data.FailSync(1)
	if err := s.load(); err == nil {
		t.Fatal("a load whose sync failed, and no error")
	}
	if s.kept.Head != end || s.kept.Mode != away {
		t.Errorf("after a failed load the stream ends at %d (%q), it had %d", s.kept.Head.N, s.kept.Mode, end.N)
	}
	s.data = &badSector{FS: data, suffix: s.kept.File, at: 10, tries: 1}
	if err := s.load(); !errors.Is(err, syscall.EIO) || s.kept.Head != end {
		t.Errorf("after one that could not read the newest file: %v at %d of %d", err, s.kept.Head.N, end.N)
	}
	if err := s.load(); err != nil || s.kept.Head != end {
		t.Errorf("again: %v at %d", err, s.kept.Head.N)
	}
}

// State that is there and cannot be read is an alarm: without it a cut, or a
// mail that waited, is gone and nobody hears of it. State that was never written
// is none.
func TestSweep_StateThatCannotBeRead(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	s, _ := testStore(t, data, state)
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 3)
	if _, _, err := s.append(ls); err != nil {
		t.Fatal(err)
	}
	s, said := testStore(t, data, state)
	if err := s.load(); err != nil || len(*said) != 0 {
		t.Fatalf("without seen.json: %v %v", err, *said)
	}
	if err := s.saveSeen(); err != nil {
		t.Fatal(err)
	}
	state.Write("west_full.seen.json", []byte(`{"head":`))
	s, said = testStore(t, data, state)
	if err := s.load(); err != nil || len(*said) != 1 || (*said)[0].Kind != KindReceiver {
		t.Errorf("seen.json: %v %v", err, *said)
	}

	a, c := newTestAlarms(nil)
	if len(a.q.Urgent) != 0 {
		t.Errorf("without mail.json: %+v", a.q.Urgent)
	}
	a.Raise(Alarm{Kind: KindGap, Stream: "west/full", Text: "g"})
	a.state.(*memdisk.Disk).Write(mailFile, []byte(`{"queue":[{"subject":"x"`))
	a = newAlarms(&alarms{data: a.data, state: a.state, name: "box", again: time.Hour, aDay: 5, now: c.now, log: func(string) {}})
	if len(a.q.Urgent) != 1 || !strings.Contains(a.q.Urgent[0].Subject, KindReceiver) || len(a.q.Queue) != 0 {
		t.Errorf("mail.json: %+v", a.q)
	}
}

// What was raised while the clock was ahead is ended by a look, as anything
// else; what came after the look is not.
func TestSweep_LookedAfterAClockThatWasAhead(t *testing.T) {
	a, c := newTestAlarms(nil)
	right := c.t
	c.t = right.AddDate(1, 0, 0)
	a.Raise(Alarm{Kind: KindGap, Stream: "west/full", Text: "g"})
	c.t = right.Add(time.Minute)
	if err := Looked(a.state, c.t); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(20 * time.Second)
	a.Raise(Alarm{Kind: KindFork, Stream: "west/zhen", Text: "after the look"})
	_ = a.deliver()
	if a.Lasts(classGap, "west/full") {
		t.Error("the gap lasts for a year")
	}
	if !a.Lasts(classBroken, "west/zhen") {
		t.Error("a look ended what came after it")
	}
}

// An alarm written after one that stopped inside its line is a line of its own.
func TestSweep_AnAlarmAfterATornOne(t *testing.T) {
	a, _ := newTestAlarms(nil)
	a.Raise(Alarm{Kind: KindGap, Stream: "west/full", Text: "one"})
	data := a.data.(*memdisk.Disk)
	name := data.Files()[0]
	data.Write(name, append(data.Read(name), `{"at":"2026-1`...))
	a.Raise(Alarm{Kind: KindFork, Stream: "west/full", Text: "two"})
	ls := strings.Split(strings.TrimSuffix(string(data.Read(name)), "\n"), "\n")
	if len(ls) != 3 || !strings.HasPrefix(ls[2], `{"at":`) || !strings.HasSuffix(ls[2], "}") {
		t.Errorf("%q", ls)
	}
	// The day's file is there after a power loss, and so is what stands in it.
	for _, l := range memdisk.Losses() {
		if got := string(data.After(l).Read(name)); !strings.Contains(got, "two") {
			t.Errorf("after %+v: %q", l, got)
		}
	}
}

// One address the relay does not take keeps the mail from no other, and those
// are told of it. With none left the mail waits.
func TestSweep_OneAddressIsRefused(t *testing.T) {
	for _, c := range []struct {
		no   map[string]int // the relay's answer to an address; 250 to the rest
		sent bool
	}{
		{nil, true},
		{map[string]int{"a@example.org": 550}, true},
		{map[string]int{"b@example.org": 550}, true},
		{map[string]int{"a@example.org": 550, "b@example.org": 550}, false},
		{map[string]int{"b@example.org": 451}, false},
	} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan string, 1)
		go func() {
			body := ""
			defer func() { got <- body }()
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
			p := textproto.NewConn(conn)
			_ = p.PrintfLine("220 x")
			for {
				s, err := p.ReadLine()
				if err != nil {
					return
				}
				code := 250
				for a, no := range c.no {
					if s == "RCPT TO:<"+a+">" {
						code = no
					}
				}
				if s == "DATA" {
					_ = p.PrintfLine("354 go")
					ls, _ := p.ReadDotLines()
					body = strings.Join(ls, "\n")
				}
				_ = p.PrintfLine("%d x", code)
			}
		}()
		m := Mail{Relay: l.Addr().String(), From: "x@example.org", To: []string{"a@example.org", "b@example.org"}, Plain: true}
		err = m.Send(Message{Subject: "s", Body: "text\n"})
		body := <-got
		_ = l.Close()
		if (err == nil) != c.sent || strings.Contains(body, "text") != c.sent {
			t.Errorf("%v: %v, the relay got %q", c.no, err, body)
		}
		_, after, _ := strings.Cut(body, "text")
		if !c.sent {
			continue
		}
		for _, a := range m.To {
			if strings.Contains(after, a) != (c.no[a] != 0) {
				t.Errorf("%v: the mail says %q", c.no, after)
			}
		}
	}
}

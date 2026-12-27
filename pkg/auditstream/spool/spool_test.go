// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package spool

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
	"unheaded/pkg/auditstream/disk/memdisk"
)

func rec(i int) auditstream.Record {
	return auditstream.Record{Source: "exec", At: "t", Place: fmt.Sprint(i), Data: fmt.Appendf(nil, `{"i":%d}`, i)}
}

func small() Options {
	return Options{Stream: "west/full", Max: 1 << 20, File: 900} // two or three lines a file
}

func open(t *testing.T, fs disk.FS, opt Options) *Spool {
	t.Helper()
	s, err := Open(fs, opt)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func appendN(t *testing.T, s *Spool, from, to int) {
	t.Helper()
	for i := from; i <= to; i++ {
		if err := s.Append(false, rec(i)); err != nil {
			t.Fatal(err)
		}
	}
}

// all reads what is there, which checks every line and the chain.
func all(t *testing.T, s *Spool) []Read {
	t.Helper()
	var got []Read
	for c := s.Oldest(); ; {
		more, err := c.Next(1000)
		if err != nil {
			t.Fatal(err)
		}
		if len(more) == 0 {
			return got
		}
		got = append(got, more...)
	}
}

// events is the i of every record of the test's.
func events(rs []Read) (is []string) {
	for _, r := range rs {
		if r.Source == "exec" {
			is = append(is, r.Place)
		}
	}
	return is
}

func upTo(n int) (is []string) {
	for i := 1; i <= n; i++ {
		is = append(is, fmt.Sprint(i))
	}
	return is
}

func TestSpool_AppendReadReopen(t *testing.T) {
	fs := memdisk.New()
	s := open(t, fs, small())
	appendN(t, s, 1, 10)
	head := s.State().Head
	s = open(t, fs, small())
	if st := s.State(); st.Head != head || head.N != 11 || st.Oldest != 1 || st.Backlog != 11 {
		t.Fatalf("%+v, was %+v", st, head)
	}
	appendN(t, s, 11, 12)
	got := all(t, s)
	if !slices.Equal(events(got), upTo(12)) || got[0].Own().Why != "first" {
		t.Fatalf("read %v", events(got))
	}
	if s.Places()["exec"] != "12" {
		t.Errorf("places %v", s.Places())
	}
	if len(fs.Files()) < 6 {
		t.Errorf("one file: %v", fs.Files())
	}
}

func TestSpool_RealDisk(t *testing.T) {
	fs, err := disk.Dir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := open(t, fs, small())
	appendN(t, s, 1, 10)
	if err := s.Renew("test", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Ack(6); err != nil {
		t.Fatal(err)
	}
	s = open(t, fs, small())
	appendN(t, s, 11, 11)
	if got := events(all(t, s)); got[len(got)-1] != "11" || len(got) >= 11 {
		t.Errorf("read %v", got)
	}
}

// The power goes before every single change the disk sees, and what was not
// synced is lost in each way there is. What Append said is there is there, the
// chain is whole, and the taps go on from the last line.
func TestSpool_PowerLossAtEveryStep(t *testing.T) {
	type said struct {
		n     int  // events reported safe
		renew bool // Renew returned
	}
	run := func(fs *memdisk.Disk) (d said) {
		s, err := Open(fs, small())
		if err != nil {
			return d
		}
		for i := 1; i <= 14; i++ {
			if s.Append(false, rec(i)) != nil {
				return d
			}
			d.n = i
			switch i {
			case 8:
				// The receiver has the first four files' worth.
				if s.Ack(6) != nil {
					return d
				}
			case 11:
				if s.Renew("test", nil) != nil {
					return d
				}
				d.renew = true
			}
		}
		return d
	}
	whole := memdisk.New()
	if d := run(whole); d.n != 14 {
		t.Fatalf("only %d without a power loss", d.n)
	}
	steps := whole.Steps()
	t.Logf("%d steps", steps)
	if steps < 60 {
		t.Fatalf("%d steps are too few to be this test", steps)
	}
	for k := range steps {
		fs := memdisk.New()
		fs.PowerAfter(k)
		d := run(fs)
		for _, loss := range memdisk.Losses() {
			after := fs.After(loss)
			s, err := Open(after, small())
			if err != nil {
				t.Fatalf("step %d, %+v: %v", k, loss, err)
			}
			got := events(all(t, s))
			// Everything from the first that is still here, without a hole.
			want := upTo(14)
			if len(got) > 0 {
				i := slices.Index(want, got[0])
				if i > 5 || !slices.Equal(got, want[i:i+len(got)]) || i+len(got) < d.n {
					t.Fatalf("step %d, %+v: %d reported safe, found %v", k, loss, d.n, got)
				}
			} else if d.n > 0 {
				t.Fatalf("step %d, %+v: %d reported safe, found none", k, loss, d.n)
			}
			// The tap goes on where the lines end.
			last := s.Places()["exec"]
			if len(got) > 0 && last != got[len(got)-1] || len(got) == 0 && last != "" {
				t.Fatalf("step %d, %+v: the tap goes on from %q after %v", k, loss, last, got)
			}
			next := 1
			_, _ = fmt.Sscan(last, &next)
			if last != "" {
				next++
			}
			appendN(t, s, next, 15)
			if got := events(all(t, open(t, after, small()))); got[len(got)-1] != "15" {
				t.Fatalf("step %d, %+v: then %v", k, loss, got)
			}
			if lives := dirs(after); len(lives) != 1 {
				t.Fatalf("step %d, %+v: lives %v", k, loss, lives)
			}
		}
	}
}

func dirs(fs *memdisk.Disk) []string {
	names, _ := fs.List(".")
	return names
}

func TestSpool_FullDisk(t *testing.T) {
	fs := memdisk.New()
	s := open(t, fs, small())
	appendN(t, s, 1, 3)
	used := uint64(0)
	for _, f := range fs.Files() {
		used += uint64(len(fs.Read(f)))
	}
	for extra := range uint64(900) { // every place in the next lines and files where it can be full
		c := fs.Copy()
		c.SetSize(used + extra)
		s := open(t, c, small())
		n := 3
		for s.Append(false, rec(n+1)) == nil {
			n++
		}
		if err := s.Append(false, rec(n+1)); err == nil || errors.Is(err, ErrFull) {
			t.Fatalf("%d more bytes: %v", extra, err)
		}
		c.SetSize(0)
		appendN(t, s, n+1, 6)
		for _, s := range []*Spool{s, open(t, c, small())} {
			if got := events(all(t, s)); !slices.Equal(got, upTo(6)) {
				t.Fatalf("%d more bytes: %v", extra, got)
			}
		}
	}
}

// Lines whose sync failed were not taken: the next ones do not stand behind
// them, here or after a new start.
func TestSpool_ASyncThatFails(t *testing.T) {
	for before := range 8 { // also where a new file begins
		for fails := 1; fails <= 4; fails++ {
			fs := memdisk.New()
			s := open(t, fs, small())
			appendN(t, s, 1, before)
			fs.FailSync(fails)
			for range fails {
				if err := s.Append(false, rec(99)); err == nil {
					t.Fatalf("after %d lines, sync %d failed and the line was taken", before, fails)
				}
			}
			appendN(t, s, before+1, before+4)
			for _, s := range []*Spool{s, open(t, fs, small())} {
				if got := events(all(t, s)); !slices.Equal(got, upTo(before+4)) {
					t.Fatalf("after %d lines and %d failed syncs: %v", before, fails, got)
				}
			}
		}
	}
}

func TestSpool_Bounds(t *testing.T) {
	opt := small()
	opt.Max, opt.Reserve = 6000, 2000
	s := open(t, memdisk.New(), opt)
	n := 1
	for ; s.Append(false, rec(n)) == nil; n++ {
	}
	if err := s.Append(false, rec(n)); !errors.Is(err, ErrFull) || s.State().Bytes > 4000 || s.State().Bytes < 3000 {
		t.Fatalf("%v with %+v", err, s.State())
	}
	head := s.State().Head
	for ; s.Append(true, rec(n)) == nil; n++ {
	}
	if err := s.Append(true, rec(n)); !errors.Is(err, ErrFull) || s.State().Bytes > 6000 || s.State().Head.N <= head.N {
		t.Fatalf("the reserve: %v with %+v", err, s.State())
	}
	// Room again once the receiver has some of it.
	if err := s.Ack(int64(n - 4)); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(false, rec(n)); err != nil {
		t.Fatal(err)
	}
}

func TestSpool_KeepAndHold(t *testing.T) {
	opt := small()
	opt.Keep = 2500
	s := open(t, memdisk.New(), opt)
	appendN(t, s, 1, 40)
	size := s.State().Bytes
	s.Hold(0)
	if err := s.Ack(30); err != nil || s.State().Bytes != size {
		t.Fatalf("held lines went: %v %+v", err, s.State())
	}
	s.Hold(20)
	if err := s.Ack(30); err != nil {
		t.Fatal(err)
	}
	held := s.State()
	if held.Oldest < 5 || held.Oldest > 21 {
		t.Fatalf("held from 20: %+v", held)
	}
	s.Hold(1000)
	if err := s.Ack(30); err != nil {
		t.Fatal(err)
	}
	st := s.State()
	if st.Oldest <= held.Oldest || st.Oldest > 26 || st.Backlog != 41-30 {
		t.Errorf("kept %+v", st)
	}
	if err := s.Ack(42); !errors.Is(err, ErrAhead) {
		t.Errorf("a line nobody wrote is acknowledged: %v", err)
	}
	if got := all(t, s); got[0].N != st.Oldest {
		t.Errorf("the oldest is %d, not %d", got[0].N, st.Oldest)
	}
}

// An older acknowledgement that comes late takes nothing back.
func TestSpool_AckNeverGoesBack(t *testing.T) {
	s := open(t, memdisk.New(), small())
	appendN(t, s, 1, 6)
	for _, n := range []int64{5, 3} {
		if err := s.Ack(n); err != nil {
			t.Fatal(err)
		}
	}
	if st := s.State(); st.Acked != 5 {
		t.Errorf("acknowledged to %d, want 5", st.Acked)
	}
}

// A line meant for one place in the stream, as a signed goodbye is, is put at
// no other.
func TestSpool_AppendAfter(t *testing.T) {
	s := open(t, memdisk.New(), small())
	h := s.State().Head
	appendN(t, s, 1, 1)
	now := s.State().Head
	if err := s.AppendAfter(h, rec(2)); !errors.Is(err, ErrMoved) || s.State().Head != now {
		t.Errorf("after a line that is not the last: %v, the end %+v", err, s.State().Head)
	}
	if err := s.AppendAfter(now, rec(2)); err != nil {
		t.Error(err)
	}
	if got := events(all(t, s)); !slices.Equal(got, upTo(2)) {
		t.Errorf("the stream has %v", got)
	}
}

func TestSpool_After(t *testing.T) {
	s := open(t, memdisk.New(), small())
	appendN(t, s, 1, 20)
	lines := all(t, s)
	at := func(n int) auditstream.Head { return lines[n-1].Head() }
	for n := 0; n <= 21; n++ {
		h := auditstream.Head{Life: at(1).Life}
		if n > 0 {
			h = at(n)
		}
		c, err := s.After(h)
		if err != nil {
			t.Fatalf("after %d: %v", n, err)
		}
		got, err := c.Next(1)
		if err != nil || n < 21 && (len(got) != 1 || got[0].N != int64(n+1)) || n == 21 && len(got) != 0 {
			t.Fatalf("after %d: %v %v", n, got, err)
		}
		if n > 0 {
			h.Hash = at(21 - n/2).Hash
			if n == 21-n/2 {
				h.Hash = at(1).Hash
			}
			if _, err := s.After(h); !errors.Is(err, ErrDiffers) {
				t.Errorf("after another %d: %v", n, err)
			}
		}
	}
	if _, err := s.After(auditstream.Head{Life: at(1).Life, N: 22, Hash: at(1).Hash}); !errors.Is(err, ErrAhead) {
		t.Errorf("ahead: %v", err)
	}
	if _, err := s.After(auditstream.Head{Life: auditstream.NewLife()}); !errors.Is(err, ErrDiffers) {
		t.Errorf("another life: %v", err)
	}
	if err := s.Ack(15); err != nil {
		t.Fatal(err)
	}
	oldest := s.State().Oldest
	if oldest < 5 {
		t.Fatalf("nothing went: %d", oldest)
	}
	if _, err := s.After(at(2)); !errors.Is(err, ErrGone) {
		t.Errorf("gone: %v", err)
	}
	// Just before the oldest: the oldest line says what it follows.
	if c, err := s.After(at(int(oldest) - 1)); err != nil || c.Head() != at(int(oldest)-1) {
		t.Errorf("before the oldest: %v", err)
	}
	h := at(int(oldest) - 1)
	h.Hash = at(1).Hash
	if _, err := s.After(h); !errors.Is(err, ErrDiffers) {
		t.Errorf("before the oldest, another: %v", err)
	}
}

func TestSpool_CursorFollows(t *testing.T) {
	s := open(t, memdisk.New(), small())
	c := s.Oldest()
	next := int64(1)
	for i := 1; i <= 12; i++ {
		grown := s.Grown()
		appendN(t, s, i, i)
		select {
		case <-grown:
		default:
			t.Fatal("nobody is told of a new line")
		}
		for {
			got, err := c.Next(1)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) == 0 {
				break
			}
			if got[0].N != next {
				t.Fatalf("%d, want %d", got[0].N, next)
			}
			next++
		}
	}
	if next != 14 {
		t.Errorf("read to %d", next)
	}
	if err := s.Renew("test", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Next(1); !errors.Is(err, ErrDiffers) {
		t.Errorf("a cursor goes on into another life: %v", err)
	}
}

// The file a cursor has read to its end is taken away before it goes on.
func TestSpool_CursorOverATrim(t *testing.T) {
	s := open(t, memdisk.New(), small())
	appendN(t, s, 1, 3)
	c := s.Oldest()
	if _, err := c.Next(1 << 20); err != nil {
		t.Fatal(err)
	}
	for i := 4; i <= 20; i++ {
		if err := s.Ack(c.Head().N); err != nil {
			t.Fatal(err)
		}
		appendN(t, s, i, i)
		for {
			got, err := c.Next(1)
			if err != nil {
				t.Fatalf("after %d: %v", c.Head().N, err)
			}
			if len(got) == 0 {
				break
			}
		}
		if c.Head() != s.State().Head {
			t.Fatalf("stands at %d", c.Head().N)
		}
	}
	if s.State().Oldest < 10 {
		t.Error("nothing was taken away")
	}
}

func TestSpool_Renew(t *testing.T) {
	fs := memdisk.New()
	s := open(t, fs, small())
	appendN(t, s, 1, 10)
	if err := s.Append(true, auditstream.Own{Kind: auditstream.KindBeat, Places: map[string]string{"journal": "j9"}}.Record(s.opt.Now())); err != nil {
		t.Fatal(err)
	}
	if err := s.Ack(5); err != nil { // the start line and events 1 to 4
		t.Fatal(err)
	}
	before := s.State().Head
	had := auditstream.Head{Life: before.Life, N: 99, Hash: before.Hash}
	if err := s.Renew("the receiver has more", &had); err != nil {
		t.Fatal(err)
	}
	got := all(t, s)
	own := got[0].Own()
	if own == nil || own.Kind != auditstream.KindStart || *own.Before != before || *own.Had != had || own.Again != 6 {
		t.Fatalf("begins with %s", got[0].Data)
	}
	if !slices.Equal(events(got), []string{"5", "6", "7", "8", "9", "10"}) || len(got) != 7 {
		t.Errorf("numbered again: %v of %d", events(got), len(got))
	}
	if got[0].Life == before.Life || got[0].N != 1 {
		t.Errorf("the life is %+v", got[0].Head())
	}
	for _, s := range []*Spool{s, open(t, fs, small())} {
		if p := s.Places(); p["exec"] != "10" || p["journal"] != "j9" {
			t.Errorf("places %v", p)
		}
	}
}

func TestSpool_Damaged(t *testing.T) {
	fs := memdisk.New()
	s := open(t, fs, small())
	appendN(t, s, 1, 20)
	var files []string
	for _, f := range fs.Files() {
		if strings.HasSuffix(f, ".jsonl") {
			files = append(files, f)
		}
	}
	b := fs.Read(files[2])
	b[len(b)/2] ^= 1
	fs.Write(files[2], b)
	c := s.Oldest()
	var err error
	for err == nil {
		_, err = c.Next(1)
	}
	if !errors.Is(err, ErrDamaged) {
		t.Fatalf("read as %v", err)
	}
	if err := s.Renew("damaged", nil); err != nil {
		t.Fatal(err)
	}
	got := all(t, s)
	var lost int64
	for _, r := range got {
		if o := r.Own(); o != nil && o.Kind == auditstream.KindLost {
			lost += o.Count
		}
	}
	if lost != 1 || len(events(got)) != 19 {
		t.Errorf("%d lost, %d carried over", lost, len(events(got)))
	}
}

func TestSpool_TornMiddleOfTheEnd(t *testing.T) {
	fs := memdisk.New()
	opt := small()
	opt.File = 1 << 20
	s := open(t, fs, opt)
	appendN(t, s, 1, 6)
	name := fs.Files()[0]
	b := fs.Read(name)
	lines := strings.SplitAfter(string(b), "\n")
	fs.Write(name, []byte(strings.Join(lines[:4], "")+"garbage\n"+strings.Join(lines[5:], "")))
	s = open(t, fs, opt)
	if s.State().Head.N != 4 || s.Places()["exec"] != "3" {
		t.Fatalf("%+v %v", s.State(), s.Places())
	}
	appendN(t, s, 4, 5)
	if got := events(all(t, open(t, fs, opt))); !slices.Equal(got, upTo(5)) {
		t.Errorf("then %v", got)
	}
}

// A line that is whole and has the right number, and follows another one.
func TestSpool_AForeignLine(t *testing.T) {
	for _, last := range []bool{true, false} {
		fs := memdisk.New()
		s := open(t, fs, small())
		appendN(t, s, 1, 20)
		lines := func(f string) []string { return strings.SplitAfter(string(fs.Read(f)), "\n") }
		var files []string
		for _, f := range fs.Files() {
			if strings.HasSuffix(f, ".jsonl") {
				files = append(files, f)
			}
		}
		at := files[2]
		if last {
			at = files[len(files)-1]
			if len(lines(at)) < 3 {
				t.Fatal("the last file has one line")
			}
		}
		ls := lines(at)
		l, err := auditstream.Parse([]byte(strings.TrimSuffix(ls[1], "\n")))
		if err != nil {
			t.Fatal(err)
		}
		other, _, err := auditstream.Head{Life: l.Life, N: l.N - 1, Hash: strings.Repeat("a", 96)}.Next("west/full", s.opt.Now(), l.Record)
		if err != nil {
			t.Fatal(err)
		}
		ls[1] = string(other) + "\n"
		fs.Write(at, []byte(strings.Join(ls, "")))
		s = open(t, fs, small())
		if last {
			if s.State().Head.N != l.N-1 {
				t.Errorf("taken as the end: %+v, the line is %d", s.State().Head, l.N)
			}
			continue
		}
		c := s.Oldest()
		for err == nil {
			_, err = c.Next(1)
		}
		if !errors.Is(err, ErrDamaged) || c.Head().N != l.N-1 {
			t.Errorf("read to %d: %v", c.Head().N, err)
		}
	}
}

// ordered writes down the order of what makes a hole possible.
type ordered struct {
	*memdisk.Disk
	did []string
}

func (o *ordered) Remove(name string) error {
	if strings.HasSuffix(name, ".jsonl") {
		o.did = append(o.did, "remove")
	}
	return o.Disk.Remove(name)
}

func (o *ordered) SyncDir(dir string) error {
	o.did = append(o.did, "sync")
	return o.Disk.SyncDir(dir)
}

// A disk may keep a later removal and lose an earlier one, unless each is
// synced before the next.
func TestSpool_TrimLeavesNoHole(t *testing.T) {
	o := &ordered{Disk: memdisk.New()}
	s := open(t, o, small())
	appendN(t, s, 1, 20)
	o.did = nil
	if err := s.Ack(20); err != nil {
		t.Fatal(err)
	}
	if len(o.did) < 6 || strings.Contains(strings.Join(o.did, " "), "remove remove") || o.did[len(o.did)-1] != "sync" {
		t.Errorf("%v", o.did)
	}
}

// The program is killed between a write and its sync, and the sync before that
// had failed: what the next one finds is made sure of before it is sent.
func TestSpool_KilledBeforeItsSync(t *testing.T) {
	fs := memdisk.New()
	opt := small()
	opt.File = 1 << 20
	s := open(t, fs, opt)
	appendN(t, s, 1, 3)
	b, _, err := s.w.lines([]auditstream.Record{rec(4)})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.w.cur.Write(b)
	fs.FailSync(1)
	_ = s.w.cur.Sync()
	head := open(t, fs, opt).State().Head
	if after := open(t, fs.After(memdisk.Loss{Names: true, Data: memdisk.KeptAll}), opt).State().Head; after != head {
		t.Errorf("it stood at %d, and after a power loss at %d", head.N, after.N)
	}
}

func TestSpool_Clean(t *testing.T) {
	fs := memdisk.New()
	s := open(t, fs, small())
	if s.State().Clean {
		t.Error("a goodbye nobody said")
	}
	if err := s.Append(true, auditstream.Own{Kind: auditstream.KindGoodbye, Why: auditstream.WhyHost}.Record(s.opt.Now())); err != nil {
		t.Fatal(err)
	}
	if !s.State().Clean || !open(t, fs, small()).State().Clean {
		t.Error("the goodbye is not seen")
	}
	appendN(t, s, 1, 1)
	if s.State().Clean || open(t, fs, small()).State().Clean {
		t.Error("a goodbye in the middle")
	}
}

func TestSpool_PlaceOf(t *testing.T) {
	opt := small()
	opt.PlaceOf = "full"
	fs := memdisk.New()
	s := open(t, fs, opt)
	appendN(t, s, 1, 3)
	r := rec(4)
	r.Source = "journal"
	if err := s.Append(false, r); err != nil {
		t.Fatal(err)
	}
	if p := open(t, fs, opt).Places(); !maps.Equal(p, map[string]string{"full": "4"}) {
		t.Errorf("places %v", p)
	}
}

func TestSpool_ARecordNoLineHolds(t *testing.T) {
	s := open(t, memdisk.New(), small())
	bad := rec(2)
	bad.Data = []byte(`{"a":1`)
	if err := s.Append(false, rec(1), bad); err == nil || s.State().Head.N != 1 {
		t.Fatalf("%v, head %+v", err, s.State().Head)
	}
	appendN(t, s, 1, 1)
}

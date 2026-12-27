// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package hub_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
	"unheaded/pkg/auditstream/disk/memdisk"
	"unheaded/pkg/auditstream/hub"
	"unheaded/pkg/auditstream/receive"
	"unheaded/pkg/auditstream/send"
	"unheaded/pkg/auditstream/spool"
	"unheaded/pkg/auditstream/tap"
	"unheaded/pkg/testport"
)

// Both programs together, over loopback, each on a disk in memory.

const (
	full = "west/full"
	zhen = "west/zhen"
)

func key(t *testing.T) *auditstream.Key {
	t.Helper()
	k, c, err := auditstream.NewKey("test")
	if err != nil {
		t.Fatal(err)
	}
	key, err := auditstream.ParseKey(k, c)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// box is a receiver that can be stopped, started and put on another disk.
type box struct {
	t           *testing.T
	key         *auditstream.Key
	sender      *auditstream.Cert
	data, state *memdisk.Disk
	limits      receive.Limits
	streams     []string
	port        *testport.Port // of addr
	addr        string
	stop        func()

	mu     sync.Mutex
	mails  []receive.Message
	now    func() time.Time
	steady func() time.Time
}

func newBox(t *testing.T, sender *auditstream.Cert, streams ...string) *box {
	b := &box{t: t, key: key(t), sender: sender, data: memdisk.New(), state: memdisk.New(), limits: receive.DefaultLimits(), streams: streams, now: time.Now}
	b.limits.Silent = receive.Duration(time.Hour)
	b.limits.Idle = receive.Duration(30 * time.Minute)
	b.limits.MinFree = 0
	b.port = testport.Hold(t)
	b.addr = b.port.Addr
	t.Cleanup(func() { b.down() })
	return b
}

func (b *box) up() {
	b.t.Helper()
	s, err := receive.New(receive.Options{Name: "box", Data: b.data, State: b.state, Key: b.key, Limits: b.limits, Tick: 20 * time.Millisecond, Now: b.now, Steady: b.steady,
		Senders: []receive.Sender{{Name: "west", Cert: b.sender, Streams: b.streams}},
		Send: func(m receive.Message) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.mails = append(b.mails, m)
			return nil
		}})
	if err != nil {
		b.t.Fatal(err)
	}
	l, err := b.port.Listen()
	if err != nil {
		b.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, l); close(done) }()
	b.stop = func() { cancel(); <-done }
}

func (b *box) down() {
	if b.stop != nil {
		b.stop()
		b.stop = nil
	}
}

// kinds is the subject of every mail, without what they share.
func (b *box) kinds() (out []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.mails {
		out = append(out, strings.TrimPrefix(m.Subject, "audit stream, box: "))
	}
	return out
}

func (b *box) mailed(what string) bool { return slices.Contains(b.kinds(), what) }

func (b *box) verify(stream string, told []auditstream.Named) *receive.Report {
	b.t.Helper()
	r, err := receive.Verify(b.data, stream, told)
	if err != nil {
		b.t.Fatal(err)
	}
	return r
}

// lines is every line of a stream in the box's files.
func (b *box) lines(stream string) (out []*auditstream.Line) {
	b.t.Helper()
	for _, f := range b.data.Files() {
		if !strings.HasPrefix(f, stream+"/") || !strings.HasSuffix(f, ".jsonl") {
			continue
		}
		for raw := range bytes.SplitSeq(bytes.TrimSuffix(b.data.Read(f), []byte("\n")), []byte("\n")) {
			if len(raw) == 0 {
				continue
			}
			l, err := auditstream.Parse(raw)
			if err != nil {
				b.t.Fatalf("%s: %v", f, err)
			}
			out = append(out, l)
		}
	}
	return out
}

// numbers is the i of the test's events in a stream.
func numbers(ls []*auditstream.Line) (out []int) {
	for _, l := range ls {
		var d struct{ I int }
		if l.Source != auditstream.SourceStream && json.Unmarshal(l.Data, &d) == nil {
			out = append(out, d.I)
		}
	}
	return out
}

// source is a tap over a slice: it keeps every event, as the real ones do.
type source struct {
	name string
	mu   sync.Mutex
	n    int
	pad  string
}

func (s *source) Name() string { return s.name }

func (s *source) more(n int) { s.mu.Lock(); s.n += n; s.mu.Unlock() }

func (s *source) Run(ctx context.Context, place string, put tap.Put) error {
	at := 0
	_, _ = fmt.Sscan(place, &at)
	for ctx.Err() == nil {
		s.mu.Lock()
		n := s.n
		s.mu.Unlock()
		if at == n {
			time.Sleep(time.Millisecond)
			continue
		}
		at++
		if err := put(ctx, []auditstream.Record{{Source: s.name, At: "t", Place: fmt.Sprint(at), Data: fmt.Appendf(nil, `{"i":%d,"pad":%q}`, at, s.pad)}}, fmt.Sprint(at)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// west is a sender that can be stopped, killed and started.
type west struct {
	t           *testing.T
	key         *auditstream.Key
	fullDisk    *memdisk.Disk
	partDisk    *memdisk.Disk
	box, orion  *box
	exec, asked *source
	hostEnding  bool
	booted      time.Time
	tableError  string
	opt         spool.Options
	partMax     int64
	dial        func(ctx context.Context, network, addr string) (net.Conn, error)

	hub  *hub.Hub
	stop func()
}

func newWest(t *testing.T) *west {
	w := &west{t: t, key: key(t), fullDisk: memdisk.New(), partDisk: memdisk.New(), exec: &source{name: "exec"}, asked: &source{name: "audit"}, booted: time.Now().Add(-time.Hour)}
	w.opt = spool.Options{Max: 10 << 20, Keep: 1 << 20, File: 4096}
	w.partMax = 10 << 20
	w.box = newBox(t, w.key.Cert(), full)
	w.orion = newBox(t, w.key.Cert(), zhen)
	t.Cleanup(func() { w.down() })
	return w
}

func (w *west) up() {
	w.t.Helper()
	road := func(d *memdisk.Disk, stream string, b *box, max int64) hub.Road {
		opt := w.opt
		opt.Stream, opt.Max = stream, max
		if stream == zhen {
			opt.PlaceOf = "full"
			opt.Reserve = 0
		}
		s, err := spool.Open(d, opt)
		if err != nil {
			w.t.Fatal(err)
		}
		return hub.Road{Spool: s, Send: &send.Sender{Spool: s, Stream: stream, Addr: b.addr, Key: w.key, Receiver: b.key.Cert(), Log: func(s string) { w.logf(s) }, Wait: 5 * time.Millisecond, MaxWait: 20 * time.Millisecond, Dial: w.dial}}
	}
	part := road(w.partDisk, zhen, w.orion, w.partMax)
	w.hub = &hub.Hub{Sender: "west", Table: "the table", TableError: w.tableError, Taps: []tap.Tap{w.exec, w.asked}, Slow: map[string]bool{"exec": true},
		Full: road(w.fullDisk, full, w.box, w.opt.Max), Part: &part, Filter: hub.Filter{Sources: []string{"audit"}},
		Key: w.key, Log: func(s string) { w.logf(s) }, Booted: w.booted, HostEnding: func() bool { return w.hostEnding },
		Beat: 10 * time.Millisecond, Farewell: 2 * time.Second, Pause: 2 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	h := w.hub
	go func() {
		if err := h.Run(ctx); err != nil && !errors.Is(err, memdisk.ErrPower) {
			w.t.Error(err)
		}
		close(done)
	}()
	w.stop = func() { cancel(); <-done }
}

// down is a clean stop.
func (w *west) down() {
	if w.stop != nil {
		w.stop()
		w.stop = nil
	}
}

// power takes the power from the sender: what was not synced is lost.
func (w *west) power(l memdisk.Loss) {
	w.fullDisk.PowerAfter(0)
	w.partDisk.PowerAfter(0)
	f, p := w.fullDisk.After(l), w.partDisk.After(l)
	w.down()
	w.fullDisk, w.partDisk = f, p
}

func upTo(n int) (out []int) {
	for i := 1; i <= n; i++ {
		out = append(out, i)
	}
	return out
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("not in time: %s", what)
}

func (w *west) arrived(execs, asked int) {
	w.t.Helper()
	eventually(w.t, fmt.Sprintf("%d exec and %d asked", execs, asked), func() bool {
		return len(only(w.box.lines(full), "exec")) >= execs && len(only(w.orion.lines(zhen), "audit")) >= asked
	})
}

func only(ls []*auditstream.Line, source string) (out []*auditstream.Line) {
	for _, l := range ls {
		if l.Source == source {
			out = append(out, l)
		}
	}
	return out
}

// told is what orion was told of full, by way of the file the author carries.
func (w *west) told() []auditstream.Named {
	w.t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	n := 0
	if damaged, err := receive.Told(w.orion.data, zhen, func(h auditstream.Named) error { n++; return enc.Encode(h) }); err != nil || damaged != 0 {
		w.t.Fatal(damaged, err)
	}
	_ = enc.Encode(receive.End{End: true, Lines: n})
	told, err := receive.ReadTold(&b)
	if err != nil {
		w.t.Fatal(err)
	}
	return told
}

// whole holds both receivers' files to be whole, with nothing twice, and to
// match each other.
func (w *west) whole(execs, asked int) {
	w.t.Helper()
	for _, c := range []struct {
		b      *box
		stream string
		source string
		n      int
	}{{w.box, full, "exec", execs}, {w.box, full, "audit", asked}, {w.orion, zhen, "audit", asked}} {
		if got := numbers(only(c.b.lines(c.stream), c.source)); !slices.Equal(got, upTo(c.n)) {
			w.t.Errorf("%s has of %s %v, want 1 to %d", c.stream, c.source, got, c.n)
		}
		if r := c.b.verify(c.stream, nil); len(r.Breaks) != 0 {
			w.t.Errorf("%s: %v", c.stream, r.Breaks)
		}
	}
	told := w.told()
	if r := w.box.verify(full, told); len(r.Breaks) != 0 || r.Matched == 0 {
		w.t.Errorf("what orion was told: %d match, %v", r.Matched, r.Breaks)
	}
	if got := numbers(only(w.orion.lines(zhen), "exec")); len(got) != 0 {
		w.t.Errorf("orion has commands: %v", got)
	}
}

func (w *west) both() { w.box.up(); w.orion.up(); w.up() }

func TestStream_ADay(t *testing.T) {
	w := newWest(t)
	w.both()
	w.exec.more(50)
	w.asked.more(20)
	w.arrived(50, 20)
	w.hostEnding = true
	w.down()
	last := w.box.lines(full)
	if why, err := w.key.Cert().CheckGoodbye(last[len(last)-1]); err != nil || why != auditstream.WhyHost {
		t.Errorf("the last line: %q %v", why, err)
	}
	last = w.orion.lines(zhen)
	if _, err := w.key.Cert().CheckGoodbye(last[len(last)-1]); err != nil {
		t.Errorf("orion's last line: %v", err)
	}
	w.booted = time.Now()
	w.up()
	w.exec.more(5)
	w.asked.more(5)
	w.arrived(55, 25)
	w.down()
	w.whole(55, 25)
	if k := append(w.box.kinds(), w.orion.kinds()...); len(k) != 0 {
		t.Errorf("mails on a day like any other: %v", k)
	}
	starts := 0
	for _, l := range w.box.lines(full) {
		if o := l.Own(); o != nil && o.Kind == auditstream.KindStart && o.Clean != nil {
			starts++
			if o.Table != "the table" || o.TableError != "" {
				t.Errorf("start %d says of its table: %q %q", starts, o.Table, o.TableError)
			}
			if *o.Clean != (starts > 1) {
				t.Errorf("start %d says clean is %v", starts, *o.Clean)
			}
		}
	}
	if starts != 2 {
		t.Errorf("%d starts", starts)
	}
}

// The connection is cut again and again in the middle of the lines.
func TestStream_Cuts(t *testing.T) {
	w := newWest(t)
	var cuts atomic.Int64
	w.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, addr)
		if err != nil || cuts.Add(1) > 40 {
			return c, err
		}
		return &shortLived{Conn: c, left: 14000 + 700*cuts.Load()}, nil
	}
	w.exec.pad = strings.Repeat("x", 300)
	w.both()
	w.exec.more(300)
	w.asked.more(100)
	w.arrived(300, 100)
	w.down()
	w.whole(300, 100)
	if cuts.Load() < 5 {
		t.Errorf("%d connections: nothing was cut", cuts.Load())
	}
	if k := append(w.box.kinds(), w.orion.kinds()...); len(k) != 0 {
		t.Errorf("a cut is mailed: %v", k)
	}
}

// shortLived dies after so many bytes, in the middle of what it writes.
type shortLived struct {
	net.Conn
	left int64
}

func (c *shortLived) Write(b []byte) (int, error) {
	if n := atomic.AddInt64(&c.left, -int64(len(b))); n < 0 {
		k, _ := c.Conn.Write(b[:max(0, int64(len(b))+n)])
		_ = c.Close()
		return k, net.ErrClosed
	}
	return c.Conn.Write(b)
}

func TestStream_ReceiverAwayForHours(t *testing.T) {
	w := newWest(t)
	w.orion.up()
	w.up()
	w.exec.more(40)
	w.asked.more(10)
	w.arrived(0, 10) // orion goes on without the box
	eventually(t, "the backlog", func() bool { return w.hub.Full.Spool.State().Backlog > 50 })
	w.box.up()
	w.arrived(40, 10)
	w.down()
	w.whole(40, 10)
	if k := w.box.kinds(); len(k) != 0 {
		t.Errorf("mails: %v", k)
	}
}

func TestStream_PowerLossOfTheSender(t *testing.T) {
	for i, loss := range memdisk.Losses() {
		w := newWest(t)
		w.both()
		n := 0
		for range 3 {
			n += 25
			w.exec.more(25)
			w.asked.more(25)
			time.Sleep(time.Duration(3+5*i) * time.Millisecond) // somewhere in the middle
			w.power(loss)
			w.up()
		}
		w.arrived(n, n)
		w.down()
		w.whole(n, n)
		if k := append(w.box.kinds(), w.orion.kinds()...); len(k) != 0 {
			t.Errorf("%+v: mails: %v", loss, k)
		}
	}
}

func TestStream_PowerLossOfTheReceiver(t *testing.T) {
	for i, loss := range memdisk.Losses() {
		w := newWest(t)
		w.box.limits.MaxFile = 3000
		w.both()
		n := 0
		for k := range 4 {
			n += 25
			w.exec.more(25)
			w.asked.more(5)
			w.box.data.PowerAfter(3 + 2*i + 5*k)
			w.box.state.PowerAfter(3 + 2*i + 3*k)
			time.Sleep(20 * time.Millisecond)
			w.box.data.PowerAfter(0)
			w.box.state.PowerAfter(0)
			data, state := w.box.data.After(loss), w.box.state.After(loss)
			w.box.down()
			w.box.data, w.box.state = data, state
			w.box.up()
		}
		w.arrived(n, 20)
		w.down()
		w.whole(n, 20)
		for _, k := range w.box.kinds() {
			if !strings.HasSuffix(k, "disk") { // it did have no disk for a moment
				t.Errorf("%+v: mail: %v", loss, k)
			}
		}
	}
}

func TestStream_NightOff(t *testing.T) {
	w := newWest(t)
	for _, b := range []*box{w.box, w.orion} {
		// Wide for a beat of 10 ms, as in TestStream_Silence.
		b.limits.Silent = receive.Duration(1500 * time.Millisecond)
		b.limits.Idle = receive.Duration(time.Second)
		b.limits.Restart = receive.Duration(9 * time.Second)
		b.limits.MaxAway = receive.Duration(6 * time.Second)
	}
	w.both()
	w.exec.more(3)
	w.asked.more(3)
	w.arrived(3, 3)
	w.hostEnding = true
	w.down()
	time.Sleep(2500 * time.Millisecond)
	if k := w.box.kinds(); len(k) != 0 {
		t.Fatalf("a night off is mailed: %v", k)
	}
	eventually(t, "too long a night", func() bool { return w.box.mailed("west/full: silent") && w.orion.mailed("west/zhen: silent") })
	w.booted = time.Now()
	w.hostEnding = false
	w.up()
	eventually(t, "back", func() bool { return w.box.mailed("west/full: back") })
	if w.box.mailed("west/full: stayed up") {
		t.Error("a host that was off is said to have stayed up")
	}

	// The program alone is stopped.
	w.box.mails = nil
	w.down()
	time.Sleep(2500 * time.Millisecond)
	if alarmsOf(w.box, "silent") != 1 {
		t.Error("a restart is an alarm at once")
	}
	// The first silence was mailed: this one is written down.
	eventually(t, "a program that stays down", func() bool { return alarmsOf(w.box, "silent") == 2 })
}

func alarmsOf(b *box, kind string) (n int) {
	for _, f := range b.data.Files() {
		if path.Dir(f) == "alarms" {
			n += bytes.Count(b.data.Read(f), []byte(`"kind":"`+kind+`"`))
		}
	}
	return n
}

// The host says it goes down and does not.
func TestStream_FalseGoodbye(t *testing.T) {
	w := newWest(t)
	w.both()
	w.exec.more(1)
	w.asked.more(1)
	w.arrived(1, 1)
	w.hostEnding = true
	w.down()
	w.up() // booted an hour ago, as before
	eventually(t, "the mail", func() bool { return w.box.mailed("west/full: stayed up") })
}

func TestStream_Silence(t *testing.T) {
	w := newWest(t)
	// A beat is 10 ms; a loaded machine holds one back for some hundred.
	w.box.limits.Silent = receive.Duration(1500 * time.Millisecond)
	w.box.limits.Idle = receive.Duration(time.Second)
	w.both()
	w.arrived(0, 0)
	time.Sleep(2500 * time.Millisecond)
	if k := w.box.kinds(); len(k) != 0 {
		t.Fatalf("beats are no sign of life: %v", k)
	}
	w.power(memdisk.Loss{}) // and it does not come back
	eventually(t, "the mail", func() bool { return w.box.mailed("west/full: silent") })
	w.up()
	eventually(t, "back", func() bool { return w.box.mailed("west/full: back") })
}

// The box is put back from a copy. A young one is filled up from what the sender
// kept; an old one has a gap, which is mailed.
func TestStream_ReceiverFromAnOldCopy(t *testing.T) {
	for _, young := range []bool{true, false} {
		w := newWest(t)
		if !young {
			w.opt.Keep = 1
		}
		w.both()
		w.exec.more(10)
		w.arrived(10, 0)
		w.box.down()
		data, state := w.box.data.Copy(), w.box.state.Copy()
		w.box.up()
		w.exec.more(50)
		w.arrived(60, 0)
		w.asked.more(1) // orion is told of a line in the middle
		w.arrived(60, 1)
		w.exec.more(50)
		w.arrived(110, 1)
		w.box.down()
		w.box.data = data
		if young {
			w.box.state = state
		} // else what it knew of itself is newer than its files
		w.box.mails = nil
		w.box.up()
		w.exec.more(1)
		eventually(t, "the next line", func() bool {
			got := numbers(only(w.box.lines(full), "exec"))
			return len(got) > 0 && got[len(got)-1] == 111
		})
		w.asked.more(1)
		w.arrived(0, 2)
		w.down()
		if young {
			w.whole(111, 2)
			if k := w.box.kinds(); len(k) != 0 {
				t.Errorf("mails: %v", k)
			}
			continue
		}
		if !w.box.mailed("west/full: gap") || !w.box.mailed("west/full: cut") {
			t.Errorf("mails: %v", w.box.kinds())
		}
		r := w.box.verify(full, w.told())
		missing := 0
		for _, b := range r.Breaks {
			if strings.Contains(b, "are missing") {
				missing++
			}
		}
		if missing != 1 || r.Matched == 0 || !strings.Contains(strings.Join(r.Breaks, "\n"), "is not here") {
			t.Errorf("found %v", r.Breaks)
		}
	}
}

// The sender is put back from a copy: its numbers go back, the lines do not.
func TestStream_SenderFromAnOldCopy(t *testing.T) {
	w := newWest(t)
	w.both()
	w.exec.more(10)
	w.asked.more(10)
	w.arrived(10, 10)
	w.down()
	f, p := w.fullDisk.Copy(), w.partDisk.Copy()
	w.up()
	w.exec.more(10)
	w.asked.more(10)
	w.arrived(20, 20)
	w.down()
	w.fullDisk, w.partDisk = f, p
	w.up()
	eventually(t, "a new life", func() bool { return w.box.mailed("west/full: new life") && w.orion.mailed("west/zhen: new life") })
	w.exec.more(1)
	w.asked.more(1)
	eventually(t, "the next lines", func() bool {
		a, b := numbers(only(w.box.lines(full), "exec")), numbers(w.orion.lines(zhen))
		return a[len(a)-1] == 21 && b[len(b)-1] == 21
	})
	w.down()
	for i := range 21 {
		if !slices.Contains(numbers(only(w.box.lines(full), "exec")), i+1) || !slices.Contains(numbers(w.orion.lines(zhen)), i+1) {
			t.Errorf("event %d is lost", i+1)
		}
	}
	if r := w.box.verify(full, nil); len(r.Breaks) != 0 || r.Lives != 2 {
		t.Errorf("%d lives, %v", r.Lives, r.Breaks)
	}
	// Orion was told of lines the box never took, in the old life alone: the
	// numbers the sender gave twice.
	old := w.box.lines(full)[0].Life
	for _, b := range w.box.verify(full, w.told()).Breaks {
		if !strings.Contains(b, old) || !strings.Contains(b, "told") {
			t.Error(b)
		}
	}
}

// The box itself is changed, and written again so that its own chain is whole.
func TestStream_TheBoxIsRewritten(t *testing.T) {
	w := newWest(t)
	w.both()
	w.exec.more(20)
	w.asked.more(20)
	w.arrived(20, 20)
	w.down()
	w.box.down()
	lines := w.box.lines(full)
	var name string
	for _, f := range w.box.data.Files() {
		if strings.HasPrefix(f, full+"/") {
			name = f
		}
	}
	head := auditstream.Head{Life: lines[0].Life}
	var out []byte
	for _, l := range lines {
		if l.Source == "exec" && bytes.Contains(l.Data, []byte(`"i":7,`)) {
			l.Data = []byte(`{"i":7,"pad":"it was not me"}`)
		}
		at, err := time.Parse(time.RFC3339, l.Time)
		if err != nil {
			t.Fatal(err)
		}
		b, next, err := head.Next(full, at, l.Record)
		if err != nil {
			t.Fatal(err)
		}
		out, head = append(append(out, b...), '\n'), next
	}
	w.box.data.Write(name, out)
	if r := w.box.verify(full, nil); len(r.Breaks) != 0 {
		t.Fatalf("the test's own chain is broken: %v", r.Breaks)
	}
	r := w.box.verify(full, w.told())
	if len(r.Breaks) == 0 || !strings.Contains(r.Breaks[0], "is not the one the other receiver was told of") {
		t.Errorf("not seen: %v", r.Breaks)
	}
}

func TestStream_FullDisks(t *testing.T) {
	w := newWest(t)
	w.exec.pad = strings.Repeat("x", 500)
	w.box.limits.MinFree = 4000
	w.both()
	w.exec.more(5)
	w.arrived(5, 0)
	w.box.data.SetSize(12000)
	w.exec.more(50)
	w.asked.more(5)
	w.arrived(0, 5)
	eventually(t, "the mail", func() bool { return w.box.mailed("west/full: disk") })
	w.box.data.SetSize(0)
	w.arrived(55, 5)

	// The sender's own disk: nothing is lost, the tap waits.
	w.fullDisk.SetSize(1)
	w.exec.more(20)
	w.asked.more(5)
	eventually(t, "a tap that waits", func() bool {
		var b bytes.Buffer
		if err := w.hub.Metrics(&b); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(b.String(), `audit_stream_tap_waiting{tap="exec"} 1`)
	})
	w.fullDisk.SetSize(0)
	w.arrived(75, 10)

	// The second spool's alone: its lines come once there is room.
	w.partDisk.SetSize(1)
	w.asked.more(5)
	eventually(t, "the box", func() bool { return len(only(w.box.lines(full), "audit")) == 15 })
	w.partDisk.SetSize(0)
	w.arrived(75, 15)
	w.down()
	w.whole(75, 15)
}

// The spool is full: commands wait first, the rest has the reserve.
func TestStream_FullSpool(t *testing.T) {
	w := newWest(t)
	w.opt.Max, w.opt.Reserve, w.opt.Keep = 60000, 20000, 1
	w.exec.pad = strings.Repeat("x", 500)
	w.orion.up()
	w.up()
	w.exec.more(300)
	eventually(t, "commands that wait", func() bool { return w.hub.Full.Spool.State().Bytes > 38000 })
	// It is told as it begins, on the road that is open.
	eventually(t, "the mail", func() bool { return w.orion.mailed("west/zhen: waiting") })
	w.asked.more(10)
	w.arrived(0, 10)
	if st := w.hub.Full.Spool.State(); st.Bytes > 60000 {
		t.Errorf("%+v", st)
	}
	w.box.up()
	w.arrived(300, 10)
	w.down()
	w.whole(300, 10)
	told := 0
	for _, l := range w.box.lines(full) {
		if o := l.Own(); o != nil && o.Kind == auditstream.KindWaiting && o.Source == "exec" {
			told++
		}
	}
	if told != 1 {
		t.Errorf("the box was told %d times", told)
	}
}

// Orion is away for so long that its spool is full. The box misses nothing, and
// orion is told what it misses.
func TestStream_FullSecondSpool(t *testing.T) {
	w := newWest(t)
	w.partMax = 9000
	w.opt.Keep = 1
	w.box.up()
	w.up()
	w.asked.more(60)
	eventually(t, "the box", func() bool { return len(only(w.box.lines(full), "audit")) == 60 })
	eventually(t, "drops", func() bool {
		var b bytes.Buffer
		_ = w.hub.Metrics(&b)
		return !strings.Contains(b.String(), "audit_stream_dropped_total 0")
	})
	w.orion.up()
	eventually(t, "orion", func() bool { return w.hub.Part.Spool.State().Backlog == 0 })
	w.asked.more(1)
	eventually(t, "the next line", func() bool {
		got := numbers(w.orion.lines(zhen))
		return got[len(got)-1] == 61
	})
	w.down()
	got := numbers(w.orion.lines(zhen))
	var dropped int64
	for _, l := range w.orion.lines(zhen) {
		if o := l.Own(); o != nil && o.Kind == auditstream.KindDropped {
			dropped += o.Count
		}
	}
	if len(got)+int(dropped) != 61 || dropped == 0 {
		t.Errorf("%d there, %d dropped, of 61", len(got), dropped)
	}
	if r := w.orion.verify(zhen, nil); len(r.Breaks) != 0 {
		t.Errorf("orion's chain: %v", r.Breaks)
	}
}

// A damaged spool is a new life with every other line in it, on both roads.
func TestStream_DamagedSpool(t *testing.T) {
	w := newWest(t)
	w.box.t = t
	w.orion.up()
	w.up()
	w.exec.more(100)
	w.asked.more(10)
	w.arrived(0, 10)
	w.down()
	for _, f := range w.fullDisk.Files() {
		if b := w.fullDisk.Read(f); strings.HasSuffix(f, ".jsonl") && bytes.Contains(b, []byte(`"src":"exec"`)) {
			i := bytes.Index(b, []byte(`"src":"exec"`))
			b[i+7] = 'X'
			w.fullDisk.Write(f, b)
			break
		}
	}
	w.box.up()
	w.up()
	eventually(t, "all but one", func() bool { return len(only(w.box.lines(full), "exec")) == 99 })
	w.down()
	var lost int64
	for _, l := range w.box.lines(full) {
		if o := l.Own(); o != nil && o.Kind == auditstream.KindLost {
			lost += o.Count
		}
	}
	if lost != 1 {
		t.Errorf("%d said to be lost", lost)
	}
	if r := w.box.verify(full, nil); r.Lines == 0 || r.Head.N == 0 {
		t.Errorf("%+v", r)
	}
}

// A new life of full brings nothing to the second stream twice.
func TestStream_ANewLifeOfFull(t *testing.T) {
	w := newWest(t)
	w.orion.up()
	w.up()
	w.asked.more(10)
	w.arrived(0, 10) // the box has none of them
	if err := w.hub.Renew("test", nil); err != nil {
		t.Fatal(err)
	}
	w.asked.more(5)
	w.arrived(0, 15)
	// And the same where the program ends right after it.
	w.down()
	w.up()
	w.asked.more(1)
	w.arrived(0, 16)
	w.box.up()
	eventually(t, "the box", func() bool { return len(only(w.box.lines(full), "audit")) == 16 })
	w.down()
	if got := numbers(w.orion.lines(zhen)); !slices.Equal(got, upTo(16)) {
		t.Errorf("orion has %v", got)
	}
	if got := numbers(only(w.box.lines(full), "audit")); !slices.Equal(got, upTo(16)) {
		t.Errorf("the box has %v", got)
	}
}

func TestReceiver_TwoSenders(t *testing.T) {
	west, east := key(t), key(t)
	b := newBox(t, west.Cert(), full)
	opt := receive.Options{Name: "box", Data: b.data, State: b.state, Key: b.key, Limits: b.limits,
		Senders: []receive.Sender{{Name: "west", Cert: west.Cert(), Streams: []string{full}}, {Name: "east", Cert: east.Cert(), Streams: []string{"east/full"}}}}
	s, err := receive.New(opt)
	if err != nil {
		t.Fatal(err)
	}
	l, err := b.port.Listen()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx, l); close(done) }()
	defer func() { cancel(); <-done }()
	for _, c := range []struct {
		k      *auditstream.Key
		stream string
		no     auditstream.Refusal
	}{{west, full, ""}, {east, "east/full", ""}, {east, full, auditstream.NoBad}, {west, "east/full", auditstream.NoBad}} {
		cl, err := dial(t, b, c.k)
		if err != nil {
			t.Fatal(err)
		}
		if a, err := cl.hello(c.stream, auditstream.NewLife()); err != nil || a.No != c.no {
			t.Errorf("%s: %+v %v, want %q", c.stream, a, err, c.no)
		}
	}
	opt.Senders[1].Cert = west.Cert()
	if _, err := receive.New(opt); err == nil {
		t.Error("two senders with one certificate")
	}
	opt.Senders[1] = receive.Sender{Name: "east", Cert: east.Cert(), Streams: []string{full}}
	if _, err := receive.New(opt); err == nil {
		t.Error("two senders of one stream")
	}
}

// Whoever says nothing, before or after it has shown who it is, loses its place.
func TestReceiver_SaysNothing(t *testing.T) {
	k := key(t)
	b := newBox(t, k.Cert(), full)
	b.limits.Handshake = receive.Duration(2 * time.Second)
	b.limits.Idle = receive.Duration(300 * time.Millisecond)
	b.up()
	raw, err := net.Dial("tcp", b.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	_ = raw.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := raw.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a connection without a handshake stays: %v", err)
	}
	c, err := dial(t, b, k)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := c.hello(full, auditstream.NewLife()); err != nil || a.No != "" {
		t.Fatal(a, err)
	}
	_ = c.c.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := c.c.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a stream that says nothing stays: %v", err)
	}
}

// A connection that has shown who it is no longer counts as a stranger's.
func TestReceiver_ManyStreamsOfOneAddress(t *testing.T) {
	k := key(t)
	streams := []string{full, zhen, "west/a", "west/b", "west/c", "west/d"}
	b := newBox(t, k.Cert(), streams...)
	b.up()
	for _, s := range streams {
		c, err := dial(t, b, k)
		if err != nil {
			t.Fatal(err)
		}
		if a, err := c.hello(s, auditstream.NewLife()); err != nil || a.No != "" {
			t.Fatalf("%s: %+v %v", s, a, err)
		}
	}
}

// Room is left for the alarms and the receiver's own state.
func TestReceiver_KeepsSomeRoom(t *testing.T) {
	k := key(t)
	b := newBox(t, k.Cert(), full)
	b.limits.MinFree = 50000
	b.data.SetSize(60000)
	b.up()
	c, err := dial(t, b, k)
	if err != nil {
		t.Fatal(err)
	}
	head := auditstream.Head{Life: auditstream.NewLife()}
	if _, err := c.hello(full, head.Life); err != nil {
		t.Fatal(err)
	}
	l, head := line(t, head, 1)
	if a, err := c.say(l); err != nil || a.N != 1 {
		t.Fatal(a, err)
	}
	b.data.SetSize(50100)
	l, _ = line(t, head, 2)
	if a, err := c.say(l); err != nil || a.No != auditstream.NoFull {
		t.Errorf("%+v %v", a, err)
	}
	eventually(t, "the mail", func() bool { return b.mailed("west/full: disk") })
}

func TestReceiver_DiskNearlyFull(t *testing.T) {
	w := newWest(t)
	w.exec.pad = strings.Repeat("x", 500)
	w.box.data.SetSize(200000)
	w.both()
	w.exec.more(20)
	w.arrived(20, 0)
	time.Sleep(50 * time.Millisecond)
	if k := w.box.kinds(); len(k) != 0 {
		t.Fatalf("mails: %v", k)
	}
	used := uint64(0)
	for _, f := range w.box.data.Files() {
		used += uint64(len(w.box.data.Read(f)))
	}
	w.box.data.SetSize(used * 10 / 9)
	eventually(t, "the mail", func() bool { return w.box.mailed("disk") })
}

// client speaks to a receiver by hand.
type client struct {
	t *testing.T
	c *tls.Conn
}

func dial(t *testing.T, b *box, k *auditstream.Key) (*client, error) {
	t.Helper()
	c, err := tls.Dial("tcp", b.addr, k.ClientConfig(b.key.Cert()))
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	return &client{t, c}, nil
}

func (c *client) say(b []byte) (auditstream.Answer, error) {
	var a auditstream.Answer
	if _, err := c.c.Write(append(slices.Clone(b), '\n')); err != nil {
		return a, err
	}
	err := auditstream.ReadMessage(auditstream.NewReader(c.c), &a)
	return a, err
}

func (c *client) hello(stream, life string) (auditstream.Answer, error) {
	b, _ := json.Marshal(auditstream.Hello{Hello: auditstream.Version, Stream: stream, Life: life})
	return c.say(b)
}

func line(t *testing.T, h auditstream.Head, i int) ([]byte, auditstream.Head) {
	t.Helper()
	b, next, err := h.Next(full, time.Now(), auditstream.Record{Source: "exec", At: "t", Place: "p", Data: fmt.Appendf(nil, `{"i":%d}`, i)})
	if err != nil {
		t.Fatal(err)
	}
	return b, next
}

func TestReceiver_ByHand(t *testing.T) {
	k := key(t)
	b := newBox(t, k.Cert(), full)
	b.up()
	head := auditstream.Head{Life: auditstream.NewLife()}
	open := func() *client {
		t.Helper()
		for range 100 {
			c, err := dial(t, b, k)
			if err != nil {
				t.Fatal(err)
			}
			a, err := c.hello(full, head.Life)
			if err != nil {
				t.Fatal(err)
			}
			if a.No == auditstream.NoBusy {
				time.Sleep(10 * time.Millisecond) // the last one is not gone yet
				continue
			}
			if a.No != "" || a.N != head.N || a.Hash != head.Hash {
				t.Fatalf("hello: %+v, want %+v", a, head)
			}
			return c
		}
		t.Fatal("busy")
		return nil
	}
	c := open()
	l1, h1 := line(t, head, 1)
	l2, h2 := line(t, h1, 2)
	l3, h3 := line(t, h2, 3)
	for i, l := range [][]byte{l1, l2, l3} {
		if a, err := c.say(l); err != nil || a.N != int64(i+1) {
			t.Fatalf("line %d: %+v %v", i+1, a, err)
		}
	}
	head = h3
	// A replay of what it has is dropped in silence.
	for _, l := range [][]byte{l3, l1, l2} {
		if a, err := c.say(l); err != nil || a.N != 3 || a.No != "" {
			t.Fatalf("a replay: %+v %v", a, err)
		}
	}
	if n := b.verify(full, nil).Lines; n != 3 || len(b.kinds()) != 0 {
		t.Fatalf("%d lines after the replay, mails %v", n, b.kinds())
	}

	other2, _ := line(t, h1, 99)
	h3x := h3
	h3x.Hash = h1.Hash
	forked, _ := line(t, h3x, 4)
	l4, _ := line(t, h3, 4)
	forged := bytes.Replace(l4, []byte(`"i":4`), []byte(`"i":5`), 1)
	zhens, _, _ := h3.Next(zhen, time.Now(), auditstream.Record{Source: "exec", Data: []byte("{}")})
	for _, bad := range []struct {
		name string
		line []byte
		no   auditstream.Refusal
		mail string
	}{
		{"another line 2", other2, auditstream.NoFork, "west/full: rewritten"},
		{"a line that follows another", forked, auditstream.NoFork, "west/full: fork"},
		{"a forged line", forged, auditstream.NoBad, "west/full: bad line"},
		{"another stream's line", zhens, auditstream.NoBad, "west/full: bad line"},
		{"no line", []byte(`{"list":"files"}`), auditstream.NoBad, "west/full: bad line"},
	} {
		if a, err := c.say(bad.line); err != nil || a.No != bad.no {
			t.Errorf("%s: %+v %v", bad.name, a, err)
		}
		eventually(t, bad.name, func() bool { return b.mailed(bad.mail) })
		if _, err := c.say(l4); err == nil {
			t.Errorf("%s: the connection goes on", bad.name)
		}
		c = open()
	}
	if r := b.verify(full, nil); r.Lines != 3 || len(r.Breaks) != 0 {
		t.Errorf("the files: %+v", r)
	}

	// A gap is taken, and mailed.
	_, h4 := line(t, h3, 4)
	l5, h5 := line(t, h4, 5)
	if a, err := c.say(l5); err != nil || a.N != 5 {
		t.Errorf("after a gap: %+v %v", a, err)
	}
	eventually(t, "the gap", func() bool { return b.mailed("west/full: gap") })
	head = h5
	for _, m := range b.mails {
		if strings.Contains(m.Body, `"i"`) || strings.Contains(m.Body, "exec") {
			t.Errorf("a mail with a line in it: %s", m.Body)
		}
	}
}

// A line longer than any can be is mailed as a bad one, and nothing of it is
// kept. Its answer may be lost with the connection.
func TestReceiver_LineTooLong(t *testing.T) {
	k := key(t)
	b := newBox(t, k.Cert(), full)
	b.up()
	c, err := dial(t, b, k)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := c.hello(full, auditstream.NewLife()); err != nil || a.No != "" {
		t.Fatal(a, err)
	}
	if _, err := c.c.Write(bytes.Repeat([]byte("x"), auditstream.MaxLine+10)); err == nil {
		var a auditstream.Answer
		if err := auditstream.ReadMessage(auditstream.NewReader(c.c), &a); err == nil && a.No != auditstream.NoBad {
			t.Errorf("a long line: %+v", a)
		}
	}
	eventually(t, "the mail", func() bool { return b.mailed("west/full: bad line") })
	if n := b.verify(full, nil).Lines; n != 0 {
		t.Errorf("%d lines are kept", n)
	}
}

func TestReceiver_WhoMayWhat(t *testing.T) {
	k, stranger := key(t), key(t)
	b := newBox(t, k.Cert(), full)
	b.up()
	if c, err := dial(t, b, stranger); err == nil {
		if a, err := c.hello(full, auditstream.NewLife()); err == nil {
			t.Errorf("a stranger is answered %+v", a)
		}
	}
	for _, bad := range []struct{ stream, life string }{{"east/full", auditstream.NewLife()}, {full, "x"}, {"../x", auditstream.NewLife()}} {
		c, err := dial(t, b, k)
		if err != nil {
			t.Fatal(err)
		}
		if a, err := c.hello(bad.stream, bad.life); err != nil || a.No != auditstream.NoBad {
			t.Errorf("%+v: %+v %v", bad, a, err)
		}
	}
	c, err := dial(t, b, k)
	if err != nil {
		t.Fatal(err)
	}
	hello, err := json.Marshal(auditstream.Hello{Hello: auditstream.Version + 1, Stream: full, Life: auditstream.NewLife()})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := c.say(hello); err != nil || a.No != auditstream.NoBad {
		t.Errorf("another version of the protocol: %+v %v", a, err)
	}
	for _, f := range b.data.Files() {
		t.Errorf("a file nobody was let in to write: %s", f)
	}
}

func TestReceiver_SecondSender(t *testing.T) {
	k := key(t)
	b := newBox(t, k.Cert(), full)
	b.up()
	head := auditstream.Head{Life: auditstream.NewLife()}
	first, err := dial(t, b, k)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := first.hello(full, head.Life); err != nil || a.No != "" {
		t.Fatal(a, err)
	}
	second, err := dial(t, b, k)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := second.hello(full, head.Life); err != nil || a.No != auditstream.NoBusy {
		t.Fatalf("a second sender is let in: %+v %v", a, err)
	}
	l, h := line(t, head, 1)
	if _, err := first.say(l); err != nil {
		t.Fatal(err)
	}
	if b.mailed("west/full: second sender") {
		t.Error("mailed for a line that was on its way")
	}
	time.Sleep(receive.SecondAfter + 100*time.Millisecond)
	l, _ = line(t, h, 2)
	if _, err := first.say(l); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the mail", func() bool { return b.mailed("west/full: second sender") })
}

func TestReceiver_ConnectionsOfNobody(t *testing.T) {
	k := key(t)
	b := newBox(t, k.Cert(), full)
	b.up()
	var idle []net.Conn
	for range 10 {
		c, err := net.Dial("tcp", b.addr)
		if err != nil {
			t.Fatal(err)
		}
		idle = append(idle, c)
		defer func() { _ = c.Close() }()
	}
	// Four of them wait for a handshake, the rest is closed at once.
	closed := 0
	for _, c := range idle {
		_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if _, err := c.Read(make([]byte, 1)); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			var ne net.Error
			if !errors.As(err, &ne) || !ne.Timeout() {
				closed++
			}
		}
	}
	if closed != 6 {
		t.Errorf("%d of 10 were closed", closed)
	}
	for _, c := range idle {
		_ = c.Close()
	}
	eventually(t, "room again", func() bool {
		c, err := dial(t, b, k)
		if err != nil {
			return false
		}
		a, err := c.hello(full, auditstream.NewLife())
		return err == nil && a.No == ""
	})
}

func TestReceiver_FilesByDay(t *testing.T) {
	k := key(t)
	b := newBox(t, k.Cert(), full)
	var clock atomic.Int64
	day := func(s string) {
		at, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		clock.Store(at.Add(12 * time.Hour).UnixNano())
	}
	day("2026-12-26")
	b.now = func() time.Time { return time.Unix(0, clock.Load()) }
	b.limits.MaxFile = 900
	b.up()
	c, err := dial(t, b, k)
	if err != nil {
		t.Fatal(err)
	}
	head := auditstream.Head{Life: auditstream.NewLife()}
	if _, err := c.hello(full, head.Life); err != nil {
		t.Fatal(err)
	}
	say := func() {
		t.Helper()
		var l []byte
		l, head = line(t, head, int(head.N+1))
		if a, err := c.say(l); err != nil || a.N != head.N {
			t.Fatalf("%+v %v", a, err)
		}
	}
	say()
	day("2026-12-27")
	say()
	say()
	say()
	day("2026-12-20") // the clock goes back: no closed file is opened again
	say()
	var got []string
	for _, f := range b.data.Files() {
		if strings.HasPrefix(f, full) {
			got = append(got, path.Base(f))
			if last := f == full+"/2026-12-27.0002.jsonl"; b.data.Sealed(f) == last {
				t.Errorf("%s sealed: %v", f, !last)
			}
		}
	}
	if !slices.Equal(got, []string{"2026-12-26.0001.jsonl", "2026-12-27.0001.jsonl", "2026-12-27.0002.jsonl"}) {
		t.Errorf("files %v", got)
	}
	if r := b.verify(full, nil); r.Lines != 5 || r.Files != 3 || len(r.Breaks) != 0 {
		t.Errorf("%+v", r)
	}
}

func TestReceiver_TooMuchInADay(t *testing.T) {
	w := newWest(t)
	w.box.limits.MaxDay = 5000
	var ahead atomic.Int64
	w.box.steady = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	w.exec.pad = strings.Repeat("x", 500)
	w.both()
	w.exec.more(100)
	eventually(t, "the mail", func() bool { return w.box.mailed("west/full: flood") })
	size := 0
	for _, l := range w.box.lines(full) {
		size += len(l.Data) + 300
	}
	if size > 200000 {
		t.Errorf("about %d bytes were taken", size)
	}
	for range 200 { // a day at a time, a little each
		ahead.Add(int64(24 * time.Hour))
		time.Sleep(5 * time.Millisecond)
		if len(only(w.box.lines(full), "exec")) == 100 {
			break
		}
	}
	w.arrived(100, 0)
}

func TestReceiver_ClockOfTheSender(t *testing.T) {
	w := newWest(t)
	w.orion.now = func() time.Time { return time.Now().Add(time.Hour) }
	w.both()
	eventually(t, "the mail", func() bool { return w.orion.mailed("west/zhen: clock") })
	if w.box.mailed("west/full: clock") {
		t.Error("a clock that is right is mailed")
	}
}

var _ disk.FS = (*memdisk.Disk)(nil)

// logf keeps the program's own words for a run with -v: there are thousands.
func (w *west) logf(s string) {
	if testing.Verbose() {
		w.t.Log(s)
	}
}

// A sender whose table of programs could not be used runs, and both receivers
// mail it.
func TestStream_WithoutItsTable(t *testing.T) {
	w := newWest(t)
	w.tableError = "why"
	w.both()
	w.exec.more(5)
	w.asked.more(5)
	w.arrived(5, 5)
	w.down()
	for name, r := range map[string]*box{"box": w.box, "orion": w.orion} {
		if k := r.kinds(); len(k) != 1 || !strings.HasSuffix(k[0], ": programs") {
			t.Errorf("%s: mails %q", name, k)
		}
	}
}

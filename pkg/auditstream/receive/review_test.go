// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

// What the security review of 2026-12-26 showed (F1, F4 to F8, F12, F13), as
// tests. Each was red on the code it reviewed.

import (
	"errors"
	"fmt"
	"math"
	"path"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
	"unheaded/pkg/auditstream/disk/memdisk"
)

// Noise spends the day's mails; then the stream goes silent.
func TestReview_SilenceIsPastTheCap(t *testing.T) {
	var got []string
	a, c := newTestAlarms(func(m Message) error { got = append(got, m.Subject); return nil })
	for i := range 9 {
		a.Raise(Alarm{Kind: fmt.Sprint("noise", i), Stream: "west/full", Text: "x"})
	}
	_ = a.deliver()
	if len(got) != 5 {
		t.Fatalf("%d mails of noise", len(got))
	}
	c.t = c.t.Add(5 * time.Minute)
	a.Raise(Alarm{Kind: KindSilent, Stream: "west/full", Text: "nothing has come"})
	_ = a.deliver()
	silent := func() (n int) {
		for _, s := range got {
			if strings.Contains(s, "silent") {
				n++
			}
		}
		return n
	}
	if silent() != 1 {
		t.Fatalf("mailed: %v", got)
	}
	for range 24 * 14 {
		c.t = c.t.Add(time.Hour)
		_ = a.deliver()
	}
	if silent() != 15 {
		t.Errorf("%d mails about two weeks of silence", silent())
	}
	held := false
	for _, s := range got {
		held = held || strings.Contains(s, "held back")
	}
	if !held {
		t.Errorf("nobody is told of what the cap kept: %v", got)
	}
}

// A short silence that ends, then the real one.
func TestReview_SecondSilence(t *testing.T) {
	var got []string
	a, c := newTestAlarms(func(m Message) error { got = append(got, m.Subject); return nil })
	a.aDay, a.again = 20, 6*time.Hour
	a.Raise(Alarm{Kind: KindSilent, Stream: "west/full", Text: "s"})
	c.t = c.t.Add(time.Minute)
	back(a)
	c.t = c.t.Add(9 * time.Minute)
	_ = a.deliver()
	n := len(got)
	a.Raise(Alarm{Kind: KindSilent, Stream: "west/full", Text: "s2"})
	_ = a.deliver()
	if n != 2 || len(got) != 3 {
		t.Errorf("not at once: %q", got)
	}
}

type badSync struct {
	disk.FS
	bad *bool
}

type badFile struct {
	disk.File
	bad  *bool
	name string
}

func (b badSync) Append(n string) (disk.File, error) {
	f, err := b.FS.Append(n)
	if err != nil {
		return nil, err
	}
	return badFile{f, b.bad, n}, nil
}

func (f badFile) Sync() error {
	if *f.bad && strings.Contains(f.name, "west/full") {
		return errors.New("EIO")
	}
	return f.File.Sync()
}

// A sync fails once: what it was for is not said to be on the disk.
func TestReview_FailedSync(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	bad := false
	s, _ := testStore(t, badSync{data, &bad}, state)
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 6)
	if h, _, err := s.append(ls[:3]); err != nil || h.N != 3 {
		t.Fatal(h, err)
	}
	bad = true
	if _, _, err := s.append(ls[3:]); err == nil {
		t.Fatal("no error")
	}
	if s.kept.Head.N != 3 {
		t.Errorf("in memory it stands at %d, and look saves that", s.kept.Head.N)
	}
	bad = false
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	said := s.kept.Head.N
	_ = s.saveSeen()
	after, alarms := testStore(t, data.After(memdisk.Loss{Names: true, Data: memdisk.KeptNone}), state)
	if err := after.load(); err != nil || after.kept.Head.N != said || len(*alarms) != 0 {
		t.Errorf("it said %d, and after a power loss has %d: %v", said, after.kept.Head.N, *alarms)
	}
}

// The program is killed between a write and its sync.
func TestReview_Killed(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	s, _ := testStore(t, data, state)
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 6)
	if _, _, err := s.append(ls[:3]); err != nil {
		t.Fatal(err)
	}
	for _, l := range ls[3:] {
		_, _ = s.cur.Write(append(append([]byte{}, l...), '\n'))
	}
	s2, _ := testStore(t, data, state)
	_ = s2.load()
	s3, _ := testStore(t, data.After(memdisk.Loss{Names: true, Data: memdisk.KeptNone}), state)
	_ = s3.load()
	if s2.kept.Head.N != s3.kept.Head.N {
		t.Errorf("a new process says %d, and after a power loss there are %d", s2.kept.Head.N, s3.kept.Head.N)
	}
}

func foreign(t *testing.T, life string, n int64) []byte {
	t.Helper()
	b, _, err := auditstream.Head{Life: life, N: n - 1, Hash: strings.Repeat("a", 96)}.Next("west/full", time.Now(), auditstream.Record{Source: "x", At: "a", Place: "b", Data: []byte(`{"a":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Lives that begin at their second line count like the others.
func TestReview_ManyLives(t *testing.T) {
	s, _ := testStore(t, memdisk.New(), memdisk.New())
	good, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 3)
	if _, _, err := s.append(good); err != nil {
		t.Fatal(err)
	}
	taken := 0
	for range 100 {
		if _, no, err := s.append([][]byte{foreign(t, auditstream.NewLife(), 2)}); err != nil {
			t.Fatal(err)
		} else if no == "" {
			taken++
		}
	}
	if taken > livesADay {
		t.Errorf("%d lives in a day", taken)
	}
}

// A whole line stays in its file at a restart, wherever it stands.
func TestReview_ARestartCutsNoLine(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	s, _ := testStore(t, data, state)
	s.maxFile = 1 << 20
	a, end := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 3)
	b, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 1)
	if _, _, err := s.append(append(a, b...)); err != nil {
		t.Fatal(err)
	}
	more, _ := lines(t, end, 2) // of the life that is over
	name := path.Join("west/full", s.kept.File)
	data.Write(name, append(data.Read(name), append(append(append(more[0], '\n'), more[1]...), '\n')...))
	size := len(data.Read(name))
	s, said := testStore(t, data, state)
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	if got := len(data.Read(name)); got != size || len(*said) == 0 {
		t.Errorf("%d bytes of %d, alarms %v", got, size, *said)
	}
}

// After the largest number an old one would be a gap, for ever.
func TestReview_LargestNumber(t *testing.T) {
	s, _ := testStore(t, memdisk.New(), memdisk.New())
	life := auditstream.NewLife()
	good, _ := lines(t, auditstream.Head{Life: life}, 5)
	if _, _, err := s.append(good); err != nil {
		t.Fatal(err)
	}
	if b, _, err := (auditstream.Head{Life: life, N: math.MaxInt64 - 1, Hash: strings.Repeat("a", 96)}).Next("west/full", time.Now(), auditstream.Record{Source: "x", Data: []byte(`{}`)}); err == nil {
		_, _, _ = s.append([][]byte{b})
	}
	if h, no, _ := s.append([][]byte{foreign(t, life, 3)}); no == "" {
		t.Errorf("a second line 3 is taken: %d", h.N)
	}
}

// After the goodbye of the host the next line says when it started.
func TestReview_GoodbyeAndNoStart(t *testing.T) {
	keyPEM, certPEM, _ := auditstream.NewKey("k")
	k, err := auditstream.ParseKey(keyPEM, certPEM)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		next auditstream.Own
		want int
	}{
		"a beat":                 {auditstream.Own{Kind: auditstream.KindBeat}, 1},
		"a start without a time": {auditstream.Own{Kind: auditstream.KindStart}, 1},
		"a start":                {auditstream.Own{Kind: auditstream.KindStart, Booted: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}, 0},
	} {
		s, said := testStore(t, memdisk.New(), memdisk.New())
		s.cert = k.Cert()
		ls, h := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 2)
		g, _ := k.Goodbye("west/full", h, auditstream.WhyHost, time.Now())
		b, h2, _ := h.Next("west/full", time.Now(), g)
		n, _, _ := h2.Next("west/full", time.Now(), c.next.Record(time.Now()))
		if _, no, err := s.append(append(ls, b, n)); err != nil || no != "" {
			t.Fatal(no, err)
		}
		if len(*said) != c.want || c.want > 0 && (*said)[0].Kind != KindStayedUp {
			t.Errorf("%s: %v", name, *said)
		}
	}
}

// The limit of a day ends after a day, whatever day the clock says it is.
func TestStore_ADayIsADay(t *testing.T) {
	s, said := testStore(t, memdisk.New(), memdisk.New())
	at := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	steady := time.Now()
	s.now = func() time.Time { return at }
	s.steady = func() time.Time { return steady }
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 40)
	put := func(i int) bool {
		t.Helper()
		if s.over(1000) {
			return false
		}
		if _, no, err := s.append(ls[i : i+1]); no != "" || err != nil {
			t.Fatal(no, err)
		}
		return true
	}
	put(0)
	at = time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	i := 1
	for put(i) {
		i++
	}
	if i > 5 {
		t.Errorf("%d lines before the limit", i)
	}
	steady = steady.Add(23 * time.Hour)
	if put(i) {
		t.Error("over the limit, and taken")
	}
	steady = steady.Add(2 * time.Hour)
	if !put(i) {
		t.Error("the next day is no new day")
	}
	if len(*said) != 1 || (*said)[0].Kind != KindClock {
		t.Errorf("the clock that was ahead: %v", *said)
	}
}

// A disk that fails, in every way and order a test can think of, and then loses
// its power: what was acknowledged is there.
func TestStore_NothingIsSaidThatIsNotThere(t *testing.T) {
	for fail := range 4 {
		for at := range 6 {
			for _, killed := range []bool{false, true} {
				data, state := memdisk.New(), memdisk.New()
				s, _ := testStore(t, data, state)
				ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 9)
				said, failed := int64(0), false
				for i := 0; i < len(ls); {
					if i == at && !failed {
						failed = true
						data.FailSync(fail)
					}
					h, _, err := s.append(ls[i : i+1])
					if err == nil {
						said = h.N
						i++
						continue
					}
					if killed {
						s, _ = testStore(t, data, state)
					}
					data.FailSync(max(0, fail-1))
					if err := s.load(); err == nil {
						said = max(said, s.kept.Head.N) // the hello says it
						i = int(s.kept.Head.N)
					}
					fail2 := data.After(memdisk.Loss{Names: true, Data: memdisk.KeptNone})
					after, _ := testStore(t, fail2, state)
					if err := after.load(); err != nil || after.kept.Head.N < said {
						t.Fatalf("%d syncs fail at line %d, killed %v: it said %d, there are %d (%v)", fail, at, killed, said, after.kept.Head.N, err)
					}
					data.FailSync(0)
				}
			}
		}
	}
}

// What a failed write or sync was for is out of the file, at once or, where the
// disk refuses that too, before it is read again.
func TestStore_AFailedBatchIsGone(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		data := memdisk.New()
		bad := false
		s, _ := testStore(t, stuckSync{badSync{data, &bad}, stuck}, memdisk.New())
		s.maxFile = 1 << 20
		ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 6)
		if _, _, err := s.append(ls[:3]); err != nil {
			t.Fatal(err)
		}
		name := "west/full/" + s.kept.File
		size := len(data.Read(name))
		bad = true
		if _, _, err := s.append(ls[3:]); err == nil {
			t.Fatal("no error")
		}
		if got := len(data.Read(name)); !stuck && got != size {
			t.Errorf("%d bytes are left of the batch", got-size)
		}
		if err := s.load(); stuck && err == nil {
			t.Error("the files are read while the rest cannot be cut off")
		}
		bad = false
		if err := s.load(); err != nil || s.kept.Head.N != 3 || len(data.Read(name)) != size {
			t.Errorf("then it stands at %d, %v", s.kept.Head.N, err)
		}
	}
}

// stuckSync fails to truncate too, while it is bad.
type stuckSync struct {
	badSync
	stuck bool
}

type stuckFile struct {
	disk.File
	s stuckSync
}

func (s stuckSync) Append(n string) (disk.File, error) {
	f, err := s.badSync.Append(n)
	return stuckFile{f, s}, err
}

func (f stuckFile) Truncate(size int64) error {
	if f.s.stuck && *f.s.bad {
		return errors.New("EIO")
	}
	return f.File.Truncate(size)
}

// After a sync that failed the kernel calls the bytes written. A new process
// must not believe it.
func TestStore_AFailedSyncAndANewProcess(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	s, _ := testStore(t, data, state)
	s.maxFile = 1 << 20
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 6)
	if _, _, err := s.append(ls[:3]); err != nil {
		t.Fatal(err)
	}
	for _, l := range ls[3:] {
		_, _ = s.cur.Write(append(append([]byte{}, l...), '\n'))
	}
	data.FailSync(1)
	if s.cur.Sync() == nil {
		t.Fatal("no error")
	}
	next, _ := testStore(t, data, state)
	if err := next.load(); err != nil {
		t.Fatal(err)
	}
	after, _ := testStore(t, data.After(memdisk.Loss{Names: true, Data: memdisk.KeptAll}), state)
	if err := after.load(); err != nil || after.kept.Head != next.kept.Head {
		t.Errorf("it said %d, there are %d (%v)", next.kept.Head.N, after.kept.Head.N, err)
	}
}

func TestStore_LivesAreForgottenInTheirOrder(t *testing.T) {
	s, _ := testStore(t, memdisk.New(), memdisk.New())
	steady := time.Now()
	s.steady = func() time.Time { return steady }
	s.maxFile = 1 << 30
	var lives []string
	for i := range maxLives + 50 {
		if i%livesADay == 0 {
			steady = steady.Add(25 * time.Hour)
		}
		ls, h := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 1)
		lives = append(lives, h.Life)
		if _, no, err := s.append(ls); no != "" || err != nil {
			t.Fatal(i, no, err)
		}
	}
	_, oldest := s.kept.Lives[lives[49]]
	_, next := s.kept.Lives[lives[50]]
	if len(s.kept.Lives) != maxLives || oldest || !next {
		t.Errorf("%d lives are known, the 50th %v, the 51st %v", len(s.kept.Lives), oldest, next)
	}
}

// More than a batch at the end of a file that is no line was written by no
// power loss: it is an alarm, and verify names it.
func TestStore_ALargeEndThatIsNoLine(t *testing.T) {
	for _, n := range []int{100, tail + 1} {
		data, state := memdisk.New(), memdisk.New()
		s, _ := testStore(t, data, state)
		ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 1)
		if _, _, err := s.append(ls); err != nil {
			t.Fatal(err)
		}
		name := "west/full/" + s.kept.File
		data.Write(name, append(data.Read(name), make([]byte, n)...))
		s, said := testStore(t, data, state)
		if err := s.load(); err != nil || (len(*said) == 1) != (n > tail) {
			t.Errorf("%d bytes: %v %v", n, err, *said)
		}
		r, err := Verify(data, "west/full", nil)
		if err != nil || len(r.Torn) != 1 || (len(r.Breaks) == 1) != (n > tail) {
			t.Errorf("%d bytes: %+v %v", n, r, err)
		}
	}
}

func TestTold_Damaged(t *testing.T) {
	data := memdisk.New()
	_ = data.MkdirAll("west/zhen")
	_, _ = data.Append("west/zhen/2026-12-26.0001.jsonl")
	h := auditstream.Head{Life: auditstream.NewLife(), N: 4, Hash: strings.Repeat("a", 96)}
	b, _, err := auditstream.Head{Life: auditstream.NewLife()}.Next("west/zhen", time.Now(), auditstream.Record{Source: "x", Place: h.Of(), Data: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	data.Write("west/zhen/2026-12-26.0001.jsonl", []byte(string(b)+"\nno line\n"))
	n := 0
	if damaged, err := Told(data, "west/zhen", func(auditstream.Named) error { n++; return nil }); err != nil || damaged != 1 || n != 1 {
		t.Errorf("%d damaged, %d told, %v", damaged, n, err)
	}
}

// Many of a kind in a minute are one line and a number.
func TestAlarms_ManyInAMinute(t *testing.T) {
	a, _ := newTestAlarms(nil)
	for range 5 {
		a.Raise(Alarm{Kind: KindGap, Stream: "west/full", Text: "x"})
	}
	files := func() string {
		data := a.data.(*memdisk.Disk)
		return string(data.Read(data.Files()[0]))
	}
	if n := strings.Count(files(), "\n"); n != 1 {
		t.Fatalf("%d are written down", n)
	}
	a.recent["gap west/full"].at = time.Now().Add(-2 * quietFor)
	_ = a.deliver()
	if got := files(); strings.Count(got, "\n") != 2 || !strings.Contains(got, `"more":3`) {
		t.Errorf("then %s", got)
	}
}

func TestServer_OneSilenceIsOne(t *testing.T) {
	keyPEM, certPEM, _ := auditstream.NewKey("k")
	k, _ := auditstream.ParseKey(keyPEM, certPEM)
	s, err := New(Options{Name: "box", Data: memdisk.New(), State: memdisk.New(), Key: k, Limits: DefaultLimits(), Senders: []Sender{{"west", k.Cert(), []string{"west/full"}}}})
	if err != nil {
		t.Fatal(err)
	}
	s.streams["west/full"].last = time.Now().Add(-time.Hour)
	for range 5 {
		s.look()
	}
	if n := s.alarms.q.Lasting["silent west/full"].Kinds[KindSilent].Count; n != 1 {
		t.Errorf("one silence is %d", n)
	}
}

// What is refused for want of room does not use up the room for its alarms.
func TestReview_AlarmsLeaveRoom(t *testing.T) {
	keyPEM, certPEM, _ := auditstream.NewKey("k")
	k, _ := auditstream.ParseKey(keyPEM, certPEM)
	data := memdisk.New()
	data.SetSize(2 << 20)
	lim := DefaultLimits()
	lim.MinFree = 3 << 19
	_, _ = data.Append("fill")
	data.Write("fill", make([]byte, 600<<10))
	s, err := New(Options{Name: "box", Data: data, State: memdisk.New(), Key: k, Limits: lim, Senders: []Sender{{"west", k.Cert(), []string{"west/full"}}}})
	if err != nil {
		t.Fatal(err)
	}
	before, _, _ := data.Space()
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 1)
	for range 3000 {
		if _, no := s.append(s.streams["west/full"], ls); no != auditstream.NoFull {
			t.Fatalf("a line with no room for it: %q", no)
		}
	}
	if after, _, _ := data.Space(); before-after > 1000 {
		t.Errorf("3000 refusals took %d bytes", before-after)
	}
}

// Lines that are refused, once a minute, are no sign of life.
func TestReview_RefusedLinesAreNoLife(t *testing.T) {
	keyPEM, certPEM, _ := auditstream.NewKey("k")
	k, _ := auditstream.ParseKey(keyPEM, certPEM)
	s, err := New(Options{Name: "box", Data: memdisk.New(), State: memdisk.New(), Key: k, Limits: DefaultLimits(), Senders: []Sender{{"west", k.Cert(), []string{"west/full"}}}})
	if err != nil {
		t.Fatal(err)
	}
	st := s.streams["west/full"]
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 3)
	if h, no := s.append(st, ls); h.N != 3 || no != "" {
		t.Fatal(h, no)
	}
	long := time.Now().Add(-time.Hour)
	for name, batch := range map[string][][]byte{"a replay": ls[1:], "a fork": {foreign(t, st.st.kept.Head.Life, 4)}, "no line": {[]byte("x")}} {
		st.last = long
		s.append(st, batch)
		if st.last != long {
			t.Errorf("%s counts as life", name)
		}
	}
}

// What had come is known after a crash too, not only after an orderly stop.
func TestReview_SeenIsSavedWithTheMark(t *testing.T) {
	keyPEM, certPEM, _ := auditstream.NewKey("k")
	k, _ := auditstream.ParseKey(keyPEM, certPEM)
	data, state := memdisk.New(), memdisk.New()
	s, err := New(Options{Name: "box", Data: data, State: state, Key: k, Limits: DefaultLimits(), Senders: []Sender{{"west", k.Cert(), []string{"west/full"}}}})
	if err != nil {
		t.Fatal(err)
	}
	st := s.streams["west/full"]
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 3)
	s.append(st, ls)
	s.look()
	data.Write("west/full/"+st.st.kept.File, nil) // and the program is gone without a word
	again, said := testStore(t, data, state)
	if err := again.load(); err != nil || len(*said) == 0 || (*said)[0].Kind != KindCut {
		t.Errorf("%v %v", err, *said)
	}
}

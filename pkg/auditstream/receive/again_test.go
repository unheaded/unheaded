// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk/memdisk"
)

// A load that failed is no load: the next hello reads the files again.
func TestStore_AFailedLoadIsNone(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	s, _ := testStore(t, data, state)
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 3)
	if _, _, err := s.append(ls); err != nil {
		t.Fatal(err)
	}
	file := "west/full/" + s.kept.File
	whole := data.Read(file)
	for _, torn := range []string{"", `{"v":1,"s":"we`} {
		data.Write(file, append(bytes.Clone(whole), torn...))
		for n := range 3 {
			s, _ = testStore(t, data, state)
			data.FailSync(n + 1)
			err := s.load()
			data.FailSync(0)
			if err == nil {
				t.Errorf("%q, %d syncs fail, and no error", torn, n+1)
			}
			if s.cur != nil {
				t.Errorf("%q, %d syncs fail: %v, and the store goes on with the file open", torn, n+1, err)
			}
			if err := s.load(); err != nil || s.kept.Head.N != 3 {
				t.Errorf("%q, again: %v", torn, err)
			}
		}
	}
	// Any order of failures: what is said is there after a power loss.
	for seed := range int64(20) {
		r := rand.New(rand.NewSource(seed))
		data, state := memdisk.New(), memdisk.New()
		s, _ := testStore(t, data, state)
		ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 30)
		said := int64(0)
		for range 25 {
			if r.Intn(3) == 0 {
				data.FailSync(1 + r.Intn(3))
			}
			if r.Intn(5) == 0 { // another process
				s, _ = testStore(t, data, state)
			}
			if s.cur == nil {
				if s.load() != nil {
					continue
				}
				said = max(said, s.kept.Head.N)
			}
			from := int(s.kept.Head.N)
			if h, no, err := s.append(ls[from:min(from+2, len(ls))]); err == nil && no == "" {
				said = max(said, h.N)
			}
			for _, l := range memdisk.Losses() {
				after, _ := testStore(t, data.After(l), state.After(l))
				if err := after.load(); err != nil || after.kept.Head.N < said {
					t.Fatalf("seed %d: it said %d, there are %d (%v)", seed, said, after.kept.Head.N, err)
				}
			}
		}
		data.FailSync(0)
	}
}

// A mail the relay does not take holds up no other, and is tried again.
func TestAlarms_ARefusedMail(t *testing.T) {
	var got []string
	tries, refuse, away := 0, true, false
	a, c := newTestAlarms(func(m Message) error {
		if away {
			return errors.New("no route to host")
		}
		if refuse && strings.HasSuffix(m.Subject, "west/zhen: gap") || refuse && strings.HasSuffix(m.Subject, "west/zhen: disk") {
			tries++
			return fmt.Errorf("the mail: %w", &RefusedMail{&textproto.Error{Code: 554, Msg: "rejected"}})
		}
		got = append(got, m.Subject)
		return nil
	})
	a.allWell = "Mon 09:00"
	a.Raise(Alarm{Kind: KindGap, Stream: "west/zhen", Text: "g"})
	a.Raise(Alarm{Kind: KindSilent, Stream: "west/full", Text: "s"})
	a.Raise(Alarm{Kind: KindDisk, Stream: "west/zhen", Text: "d"})
	a.Raise(Alarm{Kind: KindDisk, Stream: "west/full", Text: "d"})
	for range 3 {
		if err := a.deliver(); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"audit stream, box: west/full: silent", "audit stream, box: west/full: disk"}
	if !slices.Equal(got, want) || tries != 2 {
		t.Errorf("%q, %d tries; want %q and each of the refused once", got, tries, want)
	}
	got = nil
	c.t = c.t.Add(61 * time.Minute)
	_ = a.deliver()
	if tries != 4 {
		t.Errorf("%d tries after an hour", tries)
	}
	c.t = c.t.Add(72 * time.Hour) // Tuesday: the weekly mail
	_ = a.deliver()
	if !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "not well") }) {
		t.Errorf("the weekly word: %q", got)
	}
	refuse = false
	got = nil
	c.t = c.t.Add(61 * time.Minute)
	_ = a.deliver()
	if !slices.Contains(got, "audit stream, box: west/zhen: gap") || !slices.Contains(got, "audit stream, box: west/zhen: disk") || len(a.q.Urgent)+len(a.q.Queue) != 0 {
		t.Errorf("when it is taken: %q", got)
	}
	// A relay that is not there is not asked for each mail.
	away = true
	a.Raise(Alarm{Kind: KindGap, Stream: "west/full", Text: "g"})
	if a.deliver() == nil {
		t.Error("no relay, and no error")
	}
}

// What the relay may take later is tried again within ten minutes, counting the
// minute between two looks at the queue, and holds up no other either.
func TestAlarms_ADelayedMail(t *testing.T) {
	for code, soon := range map[int]bool{421: true, 451: true, 452: true, 554: false} {
		var got []string
		tries := 0
		a, c := newTestAlarms(func(m Message) error {
			if strings.HasSuffix(m.Subject, "silent") {
				tries++
				return &RefusedMail{&textproto.Error{Code: code, Msg: "x"}}
			}
			got = append(got, m.Subject)
			return nil
		})
		a.Raise(Alarm{Kind: KindSilent, Stream: "west/full", Text: "s"})
		a.Raise(Alarm{Kind: KindDisk, Stream: "west/full", Text: "d"})
		if err := a.deliver(); err != nil || len(got) != 1 {
			t.Errorf("%d: %v, %q", code, err, got)
		}
		c.t = c.t.Add(time.Minute)
		_ = a.deliver()
		if tries != 1 {
			t.Errorf("%d: %d tries in a minute", code, tries)
		}
		c.t = c.t.Add(8 * time.Minute)
		_ = a.deliver()
		if (tries == 2) != soon {
			t.Errorf("%d: %d tries in nine minutes", code, tries)
		}
	}
}

// The weekly word says that mails are refused, where nothing else is wrong.
func TestAlarms_RefusedIsNotWell(t *testing.T) {
	var got []Message
	a, c := newTestAlarms(func(m Message) error {
		if strings.Contains(m.Subject, "disk") {
			return &RefusedMail{errors.New("554")}
		}
		got = append(got, m)
		return nil
	})
	a.allWell = "Mon 09:00"
	a.Raise(Alarm{Kind: KindDisk, Stream: "west/full", Text: "d"})
	_ = a.deliver()
	c.t = c.t.Add(72 * time.Hour)
	_ = a.deliver()
	if len(got) != 1 || strings.Contains(got[0].Subject, "all is well") || !strings.Contains(got[0].Body, "1 mails") {
		t.Errorf("%+v", got)
	}
	// One that waits no more, because a newer one took its place, is not counted.
	got = nil
	a.q.Queue = nil
	c.t = c.t.Add(7 * 24 * time.Hour)
	_ = a.deliver()
	if len(got) != 1 || !strings.Contains(got[0].Subject, "all is well") {
		t.Errorf("%+v", got)
	}
}

// Only what the relay says of the mail itself is a refusal of that mail.
func TestMail_Refused(t *testing.T) {
	for at, refused := range map[string]bool{"DATA": true, ".": true, "MAIL": false, "RCPT": false, "gone at DATA": false, "gone at .": false} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
			p := textproto.NewConn(c)
			_ = p.PrintfLine("220 x")
			for {
				s, err := p.ReadLine()
				if err != nil {
					return
				}
				switch {
				case s == "DATA" && at == "gone at DATA":
					return
				case strings.HasPrefix(s, at):
					_ = p.PrintfLine("554 no")
				case s == "DATA":
					_ = p.PrintfLine("354 go")
					_, _ = p.ReadDotLines()
					if at == "gone at ." {
						return
					}
					code := 250
					if at == "." {
						code = 554
					}
					_ = p.PrintfLine("%d x", code)
				default:
					_ = p.PrintfLine("250 x")
				}
			}
		}()
		m := Mail{Relay: l.Addr().String(), From: "a@example.org", To: []string{"b@example.org"}, Plain: true}
		err = m.Send(Message{Subject: "s", Body: "b\n"})
		var r *RefusedMail
		if err == nil || errors.As(err, &r) != refused {
			t.Errorf("%s: %v", at, err)
		}
		_ = l.Close()
	}
}

// What is urgent goes before what waited longer.
func TestAlarms_UrgentFirst(t *testing.T) {
	var got []string
	a, _ := newTestAlarms(func(m Message) error { got = append(got, m.Subject); return nil })
	a.Raise(Alarm{Kind: KindDisk, Stream: "west/full", Text: "d"})
	a.Raise(Alarm{Kind: KindClock, Stream: "west/full", Text: "c"})
	a.Raise(Alarm{Kind: KindSilent, Stream: "west/full", Text: "s"})
	_ = a.deliver()
	if len(got) != 3 || got[0] != "audit stream, box: west/full: silent" {
		t.Errorf("%q", got)
	}
}

// Lines that come end a silence, so that the next one is mailed at once.
func TestServer_TheSecondSilence(t *testing.T) {
	keyPEM, certPEM, _ := auditstream.NewKey("k")
	k, _ := auditstream.ParseKey(keyPEM, certPEM)
	limits := DefaultLimits()
	limits.MinFree = 0
	var got []string
	s, err := New(Options{Name: "box", Data: memdisk.New(), State: memdisk.New(), Key: k, Limits: limits, Senders: []Sender{{"west", k.Cert(), []string{"west/full"}}},
		Send: func(m Message) error { got = append(got, m.Subject); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	st := s.streams["west/full"]
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 2)
	for i := range 2 {
		if _, no := s.append(st, ls[i:i+1]); no != "" {
			t.Fatal(no)
		}
		st.last = time.Now().Add(-time.Hour)
		s.look()
		_ = s.alarms.deliver()
	}
	silent := 0
	for _, g := range got {
		if strings.HasSuffix(g, ": silent") {
			silent++
		}
	}
	if silent != 2 {
		t.Errorf("two silences, mailed: %q", got)
	}
}

// A sender that could not read its table of programs is told of.
func TestStore_ATableThatIsNotRead(t *testing.T) {
	s, said := testStore(t, memdisk.New(), memdisk.New())
	h := auditstream.Head{Life: auditstream.NewLife()}
	for _, o := range []auditstream.Own{{Kind: auditstream.KindStart, Table: "x"}, {Kind: auditstream.KindStart, Table: "x", TableError: "secret words of a line"}} {
		b, next, err := h.Next("west/full", time.Now(), o.Record(time.Now()))
		if err != nil {
			t.Fatal(err)
		}
		h = next
		if _, no, err := s.append([][]byte{b}); err != nil || no != "" {
			t.Fatal(no, err)
		}
	}
	if len(*said) != 1 || (*said)[0].Kind != KindTable || strings.Contains((*said)[0].Text, "secret words") {
		t.Errorf("%+v", *said)
	}
}

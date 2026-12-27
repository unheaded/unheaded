// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/audit"
	"unheaded/pkg/audit/chain"
	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
	"unheaded/pkg/auditstream/disk/memdisk"
)

// The receiver is copied to a box with nothing else of this project, and
// everything in it reads what a stranger may send: it stays small.
func TestDependencies(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "unheaded/cmd/audit-receiver").Output()
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("no go tool")
	}
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	may := []string{"unheaded/cmd/audit-receiver", "unheaded/pkg/audit", "unheaded/pkg/audit/chain", "unheaded/pkg/auditstream", "unheaded/pkg/auditstream/disk", "unheaded/pkg/auditstream/receive", "unheaded/pkg/cmdline", "unheaded/pkg/tls/aes256"}
	for p := range strings.FieldsSeq(string(out)) {
		first, _, _ := strings.Cut(p, "/")
		if (strings.Contains(first, ".") || first == "unheaded") && !slices.Contains(may, p) {
			t.Errorf("the receiver needs %s", p)
		}
	}
}

// well writes rows the way the Well does.
type well struct {
	seq  int64
	hash string
}

func (w *well) row(t *testing.T, change func(*chain.Row)) *chain.Row {
	t.Helper()
	r := chain.RowOf(&audit.AuditEvent{ID: fmt.Sprint("e", w.seq+1), Timestamp: time.Now(), Type: audit.EventTypeAuthorization, Severity: audit.SeverityInfo, Action: "tool_call", Outcome: audit.OutcomeSuccess}, 0)
	if err := r.Place(w.seq+1, w.hash, time.Now().UnixMicro()); err != nil {
		t.Fatal(err)
	}
	w.seq, w.hash = *r.Seq, *r.ChainHash
	if change != nil {
		change(r)
	}
	return r
}

func rowLine(t *testing.T, r any) *auditstream.Line {
	t.Helper()
	b, err := auditstream.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return &auditstream.Line{Record: auditstream.Record{Source: auditstream.SourceAuditEvents, Data: b}}
}

func TestRows(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(t *testing.T, w *well, take func(l *auditstream.Line, again bool))
		want []string // the end of each complaint
	}{
		"in order": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			for range 3 {
				take(rowLine(t, w.row(t, nil)), false)
			}
		}, nil},
		"begins in the middle": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			w.row(t, nil)
			w.row(t, nil)
			take(rowLine(t, w.row(t, nil)), false)
			take(rowLine(t, w.row(t, nil)), false)
		}, nil},
		"after rows of version 1": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			w.hash = strings.Repeat("a", 64)
			take(rowLine(t, w.row(t, nil)), false)
			take(rowLine(t, w.row(t, nil)), false)
		}, nil},
		"who acted is changed": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			take(rowLine(t, w.row(t, nil)), false)
			take(rowLine(t, w.row(t, func(r *chain.Row) { s := "somebody else"; r.ActorName = &s })), false)
			take(rowLine(t, w.row(t, nil)), false)
		}, []string{"changed"}},
		"the first is changed": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			take(rowLine(t, w.row(t, func(r *chain.Row) { r.Action = "x" })), false)
		}, []string{"changed"}},
		"one is missing": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			take(rowLine(t, w.row(t, nil)), false)
			w.row(t, nil)
			take(rowLine(t, w.row(t, nil)), false)
			take(rowLine(t, w.row(t, nil)), false)
		}, []string{"missing"}},
		"numbered again": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			a, b := rowLine(t, w.row(t, nil)), rowLine(t, w.row(t, nil))
			take(a, false)
			take(b, false)
			take(a, true)
			take(b, true)
			take(rowLine(t, w.row(t, nil)), false)
		}, nil},
		"twice": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			a := rowLine(t, w.row(t, nil))
			take(a, false)
			take(rowLine(t, w.row(t, nil)), false)
			take(a, false)
		}, []string{"row 1 of audit_events, after row 2: "}},
		"withheld": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			take(rowLine(t, w.row(t, nil)), false)
			r := w.row(t, nil)
			take(rowLine(t, auditstream.Withheld{Withheld: "it holds a secret", Seq: *r.Seq, Previous: r.PreviousHash, Hash: *r.ChainHash}), false)
			take(rowLine(t, w.row(t, nil)), false)
		}, nil},
		"withheld, not in its place": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			take(rowLine(t, w.row(t, nil)), false)
			w.row(t, nil)
			r := w.row(t, nil)
			take(rowLine(t, auditstream.Withheld{Withheld: "it holds a secret", Seq: *r.Seq, Previous: r.PreviousHash, Hash: *r.ChainHash}), false)
			take(rowLine(t, w.row(t, nil)), false)
		}, []string{"does not follow row 1"}},
		"the Well put back": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			for range 3 {
				take(rowLine(t, w.row(t, nil)), false)
			}
			take(&auditstream.Line{Record: auditstream.Own{Kind: auditstream.KindLost, Source: auditstream.SourceAuditEvents}.Record(time.Now())}, false)
			*w = well{}
			take(rowLine(t, w.row(t, nil)), false)
		}, []string{"its rows come anew"}},
		"a key twice": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			for i := range 3 {
				l := rowLine(t, w.row(t, nil))
				if i != 1 {
					l.Data = append([]byte(`{"action":"somebody reads this",`), l.Data[1:]...)
				}
				take(l, false)
			}
		}, []string{"unreadable", "unreadable"}},
		"a key no row has": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			l := rowLine(t, w.row(t, nil))
			l.Data = append([]byte(`{"x":1,`), l.Data[1:]...)
			take(l, false)
		}, []string{"unreadable"}},
		"numbered again, and changed": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			a := w.row(t, nil)
			take(rowLine(t, a), false)
			take(rowLine(t, w.row(t, nil)), false)
			a.Action = "x"
			take(rowLine(t, a), true)
		}, []string{"changed"}},
		"withheld, with a key twice": {func(t *testing.T, w *well, take func(*auditstream.Line, bool)) {
			r := w.row(t, nil)
			l := rowLine(t, auditstream.Withheld{Withheld: "x", Seq: *r.Seq, Previous: r.PreviousHash, Hash: *r.ChainHash})
			l.Data = append([]byte(`{"chain_seq":9,`), l.Data[1:]...)
			take(l, false)
		}, []string{"unreadable"}},
		"no row": {func(t *testing.T, _ *well, take func(*auditstream.Line, bool)) {
			take(rowLine(t, map[string]int{"a": 1}), false)
		}, []string{"is none"}},
	} {
		t.Run(name, func(t *testing.T) {
			var r rows
			var got []string
			c.do(t, &well{}, func(l *auditstream.Line, again bool) { r.take(l, again, func(s string) { got = append(got, s) }) })
			if len(got) != len(c.want) {
				t.Fatalf("said %q, want %q", got, c.want)
			}
			for i := range got {
				if !strings.Contains(got[i], c.want[i]) {
					t.Errorf("said %q, want %q", got[i], c.want[i])
				}
			}
		})
	}
}

// What lasts is said again once a day until it ends or somebody has looked, and
// however often it comes it is one mail.
func TestAlarms_WhatLasts(t *testing.T) {
	var got []string
	a, c := newTestAlarms(func(m Message) error {
		got = append(got, strings.TrimPrefix(m.Subject, "audit stream, box: "))
		return nil
	})
	a.aDay = 1
	step := func(d time.Duration, kinds ...string) []string {
		t.Helper()
		got = nil
		c.t = c.t.Add(d)
		for _, k := range kinds {
			a.Raise(Alarm{Kind: k, Stream: "west/full", Text: "x"})
		}
		if err := a.deliver(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	want("at once", step(0, KindGap, KindFork, KindSilent), "west/full: gap", "west/full: fork", "west/full: silent")
	want("the same again", step(time.Hour, KindGap, KindFork, KindSilent))
	want("another break", step(time.Hour, KindRewritten), "west/full: rewritten")
	want("the next day", func() []string { g := step(25 * time.Hour); slices.Sort(g); return g }(), "west/full: broken", "west/full: gap", "west/full: still silent")
	if err := Looked(a.state, c.t.Add(-23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_ = step(0)
	if !a.Lasts(classSilent, "west/full") {
		t.Error("a look ends a silence")
	}
	a.Raise(Alarm{Kind: KindGap, Stream: "west/full", Text: "x"})
	_ = a.deliver()
	// It survives a restart.
	a = newAlarms(&alarms{data: a.data, state: a.state, name: a.name, again: a.again, remind: a.remind, aDay: a.aDay, send: a.send, now: a.now, log: a.log})
	if !a.Lasts(classGap, "west/full") || !a.End("west/full") || a.End("west/full") {
		t.Error("what lasted is forgotten")
	}
	c.t = c.t.Add(time.Minute)
	if err := Looked(a.state, c.t); err != nil {
		t.Fatal(err)
	}
	want("somebody has looked", step(48*time.Hour))
	want("a new one", step(0, KindGap), "west/full: gap")
	// What came after the look stays.
	early := c.t.Add(-time.Minute)
	if err := Looked(a.state, early); err != nil {
		t.Fatal(err)
	}
	want("looked before it", step(25*time.Hour), "west/full: gap")

	// While the relay is away nothing piles up.
	a.send = func(Message) error { return errors.New("no relay") }
	for range 30 {
		c.t = c.t.Add(25 * time.Hour)
		_ = a.deliver()
	}
	if n := len(a.q.Urgent); n != 1 {
		t.Errorf("%d mails wait", n)
	}
}

func TestAlarms_Weekly(t *testing.T) {
	var got []Message
	a, c := newTestAlarms(func(m Message) error { got = append(got, m); return nil })
	a.allWell, a.aDay = "Mon 09:00", 0
	a.status = func() string { return "west/full line 7" }
	c.t = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) // a Saturday
	at := map[string]int{}
	for range 24 * 60 {
		n := len(got)
		_ = a.deliver()
		if len(got) > n {
			at[c.t.Format("Mon 15")]++
		}
		c.t = c.t.Add(time.Hour)
	}
	if len(at) != 1 || at["Mon 09"] != 9 || got[0].Subject != "audit stream, box: all is well" || !strings.Contains(got[0].Body, "west/full line 7") {
		t.Errorf("in 60 days: %v, %+v", at, got[:min(1, len(got))])
	}
	a.Raise(Alarm{Kind: KindGap, Stream: "west/full", Text: "x"})
	got = nil
	c.t = c.t.Add(7 * 24 * time.Hour)
	_ = a.deliver()
	if last := got[len(got)-1]; strings.Contains(last.Subject, "all is well") || !strings.Contains(last.Subject, "1 things are not well") || !strings.Contains(last.Body, "gap west/full") {
		t.Errorf("with a gap: %+v", last)
	}
	// A clock that was ahead does not end it.
	a.q.Well = c.t.AddDate(50, 0, 0)
	got = nil
	for range 8 {
		_ = a.deliver()
		c.t = c.t.Add(24 * time.Hour)
	}
	if !slices.ContainsFunc(got, func(m Message) bool { return strings.Contains(m.Subject, "weekly word") }) {
		t.Errorf("no word after a clock that was ahead: %d mails", len(got))
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestAlarms(send func(Message) error) (*alarms, *clock) {
	c := &clock{time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	return newAlarms(&alarms{data: memdisk.New(), state: memdisk.New(), name: "box", again: time.Hour, aDay: 5, send: send, now: c.now, log: func(string) {}}), c
}

func TestAlarms(t *testing.T) {
	var got []Message
	var fail error
	a, c := newTestAlarms(func(m Message) error {
		if fail == nil {
			got = append(got, m)
		}
		return fail
	})
	gap := func(s string) {
		a.recent = map[string]*recently{} // a minute later
		a.Raise(Alarm{Kind: KindDisk, Stream: s, Text: "the disk is full"})
	}
	gap("west/full")
	gap("west/full")
	gap("west/full")
	gap("west/zhen")
	fail = errors.New("no relay")
	if a.deliver() == nil {
		t.Error("a relay that is not there, and no error")
	}
	// What waits survives a restart.
	a = newAlarms(&alarms{data: a.data, state: a.state, name: a.name, again: a.again, aDay: a.aDay, send: a.send, now: a.now, log: a.log})
	fail = nil
	if err := a.deliver(); err != nil || len(got) != 2 {
		t.Fatalf("%d mails, %v", len(got), err)
	}
	if got[0].Subject != "audit stream, box: west/full: disk" || !strings.Contains(got[0].Body, "the disk is full") {
		t.Errorf("%+v", got[0])
	}
	c.t = c.t.Add(61 * time.Minute)
	_ = a.deliver()
	if len(got) != 3 || !strings.Contains(got[2].Body, "and 1 more") {
		t.Fatalf("what came again: %+v", got[2:])
	}
	c.t = c.t.Add(61 * time.Minute)
	for i := range 5 {
		gap(fmt.Sprint("west/s", i))
	}
	_ = a.deliver()
	if len(got) != 5 || !strings.Contains(got[4].Body, "the last mail of its kind") {
		t.Fatalf("%d mails in a day", len(got))
	}
	c.t = c.t.Add(25 * time.Hour)
	_ = a.deliver()
	if len(got) != 6 || !strings.Contains(got[5].Body, "3 alarms were not mailed") {
		t.Fatalf("the next day: %+v", got[5:])
	}
	gap("west/late")
	n := 0
	for _, f := range a.data.(*memdisk.Disk).Files() {
		n += bytes.Count(a.data.(*memdisk.Disk).Read(f), []byte("\n"))
	}
	if n != 10 {
		t.Errorf("%d alarms are written down, of 10", n)
	}
}

func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"localhost"}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, k.Public(), k)
	if err != nil {
		t.Fatal(err)
	}
	x, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(x)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, pool
}

// relay is a mail relay that takes one mail and gives back what it was told.
func relay(t *testing.T, startTLS bool, cert tls.Certificate) (addr string, said func() string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	out := make(chan string, 1)
	go func() {
		var got strings.Builder
		defer func() { out <- got.String() }()
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		r := bufio.NewReader(c)
		say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		say("220 relay")
		data := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			got.WriteString(line)
			switch {
			case data:
				if line == ".\r\n" {
					data = false
					say("250 taken")
				}
			case strings.HasPrefix(line, "EHLO"):
				if startTLS {
					say("250-relay\r\n250-STARTTLS\r\n250 AUTH PLAIN")
				} else {
					say("250 relay")
				}
			case strings.HasPrefix(line, "STARTTLS"):
				say("220 go")
				s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
				if s.Handshake() != nil {
					return
				}
				c, r, startTLS = s, bufio.NewReader(s), true
			case strings.HasPrefix(line, "AUTH"):
				say("235 yes")
			case strings.HasPrefix(line, "DATA"):
				data = true
				say("354 go")
			case strings.HasPrefix(line, "QUIT"):
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return "localhost:" + port, func() string { return <-out }
}

func TestMail(t *testing.T) {
	cert, pool := testCert(t)
	pass := filepath.Join(t.TempDir(), "p")
	word := "not-a-real" + "-one"
	if err := os.WriteFile(pass, []byte(word+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr, said := relay(t, true, cert)
	m := Mail{Relay: addr, User: "box", PasswordFile: pass, From: "box@example.org", To: []string{"a@example.org", "b@example.org"}, tls: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	if err := m.Send(Message{Subject: "x\r\nBcc: c@example.org", Body: "one\ntwo\n"}); err != nil {
		t.Fatal(err)
	}
	got := said()
	for _, want := range []string{"STARTTLS", "AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00box\x00"+word)), "MAIL FROM:<box@example.org>", "RCPT TO:<b@example.org>", "Subject: x Bcc: c@example.org\r\n", "\r\n\r\none\r\ntwo\r\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("the relay was not told %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "STARTTLS") > strings.Index(got, "AUTH") {
		t.Error("the login goes before the encryption")
	}

	// A relay that offers no encryption gets nothing.
	addr, said = relay(t, false, cert)
	m.Relay = addr
	if err := m.Send(Message{}); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Errorf("sent without STARTTLS: %v", err)
	}
	if got := said(); strings.Contains(got, "AUTH") || strings.Contains(got, "MAIL") {
		t.Errorf("the relay was told %q", got)
	}
	// Nor one that shows another certificate.
	addr, _ = relay(t, true, cert)
	m.Relay, m.tls = addr, nil
	if err := m.Send(Message{}); err == nil {
		t.Error("sent to a relay nobody vouches for")
	}
}

const goodConfig = `{"name":"box","listen":"127.0.0.1:0","data_dir":"d","state_dir":"s","key_file":"k","cert_file":"c","senders":[{"name":"west","cert_file":"w","streams":["west/full"]}],
"mail":{"relay":"smtp.example.org:587","user":"u","password_file":"p","from":"a@example.org","to":["b@example.org"]},"limits":{"max_away":"36h"}}`

func TestConfig(t *testing.T) {
	name := filepath.Join(t.TempDir(), "c.json")
	read := func(s string) (*Config, error) {
		if err := os.WriteFile(name, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return ReadConfig(name)
	}
	c, err := read(goodConfig)
	if err != nil {
		t.Fatal(err)
	}
	if time.Duration(c.Limits.MaxAway) != 36*time.Hour || time.Duration(c.Limits.Silent) != 5*time.Minute || c.Limits.WarnUsed != 80 {
		t.Errorf("limits %+v", c.Limits)
	}
	for what, r := range map[string][2]string{
		"a key nobody knows":     {`"name":"box"`, `"name":"box","list":true`},
		"no listener":            {`"listen":"127.0.0.1:0",`, ``},
		"no relay":               {`smtp.example.org:587`, `smtp.example.org`},
		"no address":             {`b@example.org`, `b`},
		"a user and no password": {`"password_file":"p",`, ``},
		"a login in the clear":   {`"user":"u"`, `"user":"u","plain":true`},
		"idle over silent":       {`"max_away":"36h"`, `"idle":"6m"`},
		"no silence":             {`"max_away":"36h"`, `"silent":"0s"`},
		"no time":                {`"36h"`, `"36"`},
		"no weekday":             {`"max_away":"36h"`, `"all_well":"Montag 9"`},
		"two of them":            {`"36h"}}`, `"36h"}} {}`},
	} {
		if !strings.Contains(goodConfig, r[0]) {
			t.Fatal(what)
		}
		if _, err := read(strings.Replace(goodConfig, r[0], r[1], 1)); err == nil {
			t.Errorf("%s: taken", what)
		}
	}
}

func testStore(t *testing.T, data, state disk.FS) (*store, *[]Alarm) {
	t.Helper()
	_, cert, err := auditstream.NewKey("x")
	if err != nil {
		t.Fatal(err)
	}
	c, err := auditstream.ParseCert(cert)
	if err != nil {
		t.Fatal(err)
	}
	var said []Alarm
	return &store{data: data, state: state, stream: "west/full", cert: c, maxFile: 1000, now: time.Now, steady: time.Now, alarm: func(a Alarm) { said = append(said, a) }}, &said
}

func lines(t *testing.T, h auditstream.Head, n int) (out [][]byte, end auditstream.Head) {
	t.Helper()
	for i := range n {
		b, next, err := h.Next("west/full", time.Now(), auditstream.Record{Source: "exec", Data: fmt.Appendf(nil, `{"i":%d}`, i)})
		if err != nil {
			t.Fatal(err)
		}
		out, h = append(out, b), next
	}
	return out, h
}

// What is torn off the last file is kept beside it, and files that a person cut
// are an alarm.
func TestStore_TornAndCut(t *testing.T) {
	data, state := memdisk.New(), memdisk.New()
	s, _ := testStore(t, data, state)
	ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 7)
	for _, l := range ls {
		if h, no, err := s.append([][]byte{l}); err != nil || no != "" || h.N == 0 {
			t.Fatal(h, no, err)
		}
	}
	if err := s.saveSeen(); err != nil {
		t.Fatal(err)
	}
	last := "west/full/" + s.kept.File
	b := data.Read(last)

	torn := data.Copy()
	torn.Write(last, append(bytes.Clone(b), `{"v":1,"s":"we`...))
	s, said := testStore(t, torn, state.Copy())
	if err := s.load(); err != nil || s.kept.Head.N != 7 || len(*said) != 0 {
		t.Fatalf("%v at %d, %v", err, s.kept.Head.N, *said)
	}
	aside := ""
	for _, f := range torn.Files() {
		if strings.HasSuffix(f, ".torn") {
			aside = string(torn.Read(f))
		}
	}
	if aside != `{"v":1,"s":"we` || !bytes.Equal(torn.Read(last), b) {
		t.Errorf("set aside %q", aside)
	}

	short := data.Copy()
	short.Write(last, nil)
	s, said = testStore(t, short, state)
	if err := s.load(); err != nil || len(*said) != 1 || (*said)[0].Kind != KindCut {
		t.Errorf("a file that was cut: %v %v", err, *said)
	}
}

func TestStore_WithoutItsState(t *testing.T) {
	data := memdisk.New()
	s, _ := testStore(t, data, memdisk.New())
	ls, end := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 9)
	for _, l := range ls {
		if _, _, err := s.append([][]byte{l}); err != nil {
			t.Fatal(err)
		}
	}
	s, said := testStore(t, data, memdisk.New())
	if err := s.load(); err != nil || s.kept.Head != end || len(*said) != 1 || (*said)[0].Kind != KindReceiver {
		t.Errorf("%v at %+v, %v", err, s.kept.Head, *said)
	}
	// It goes on where the files end, also when the last one is closed already.
	if err := data.Seal("west/full/" + s.kept.File); err != nil {
		t.Fatal(err)
	}
	for _, state := range []disk.FS{memdisk.New(), s.state} {
		s, _ = testStore(t, data, state)
		more, next := lines(t, end, 3)
		if h, no, err := s.append(more); err != nil || no != "" || h != next {
			t.Fatalf("%+v %q %v", h, no, err)
		}
		end = next
		if r, err := Verify(data, "west/full", nil); err != nil || len(r.Breaks) != 0 || r.Head != end {
			t.Errorf("%+v %v", r, err)
		}
	}
}

func TestStore_LivesADay(t *testing.T) {
	s, said := testStore(t, memdisk.New(), memdisk.New())
	refused := 0
	for range livesADay + 5 {
		ls, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 1)
		_, no, err := s.append(ls)
		if err != nil {
			t.Fatal(err)
		}
		if no == auditstream.NoLimit {
			refused++
		}
	}
	if refused != 4 || len(*said) != livesADay+4 {
		t.Errorf("%d refused, %d alarms", refused, len(*said))
	}
	// A life that is over does not go on.
	s, said = testStore(t, memdisk.New(), memdisk.New())
	a, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 2)
	b, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 1)
	if _, no, err := s.append([][]byte{a[0], b[0], a[1]}); err != nil || no != auditstream.NoFork || len(*said) != 2 {
		t.Errorf("%q %v %v", no, err, *said)
	}
}

// A goodbye somebody else signed changes nothing of what is expected.
func TestStore_AFalseGoodbye(t *testing.T) {
	s, said := testStore(t, memdisk.New(), memdisk.New())
	k, c, err := auditstream.NewKey("thief")
	if err != nil {
		t.Fatal(err)
	}
	thief, err := auditstream.ParseKey(k, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, own := range []bool{false, true} {
		if own {
			s.cert = thief.Cert()
		}
		from := s.kept.Head
		if from.Life == "" {
			from.Life = auditstream.NewLife()
		}
		ls, h := lines(t, from, 1)
		rec, err := thief.Goodbye("west/full", h, auditstream.WhyHost, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		b, _, err := h.Next("west/full", time.Now(), rec)
		if err != nil {
			t.Fatal(err)
		}
		if _, no, err := s.append(append(ls, b)); err != nil || no != "" {
			t.Fatal(no, err)
		}
		if own != (s.kept.Mode == away) || len(*said) != 1 || (*said)[0].Kind != KindBadLine {
			t.Errorf("signed by its own %v: %q, %v", own, s.kept.Mode, *said)
		}
	}
}

// Rows of audit_events that a new life numbers again are no break of the Well's
// chain; the same rows later in the life are.
func TestStore_RowsNumberedAgain(t *testing.T) {
	s, said := testStore(t, memdisk.New(), memdisk.New())
	w := &well{}
	a, b, c := rowLine(t, w.row(t, nil)).Record, rowLine(t, w.row(t, nil)).Record, rowLine(t, w.row(t, nil)).Record
	put := func(recs ...auditstream.Record) {
		t.Helper()
		h := s.kept.Head
		if recs[0].Source == auditstream.SourceStream {
			h = auditstream.Head{Life: auditstream.NewLife()}
		}
		var raw [][]byte
		for _, r := range recs {
			l, next, err := h.Next("west/full", time.Now(), r)
			if err != nil {
				t.Fatal(err)
			}
			raw, h = append(raw, l), next
		}
		if _, no, err := s.append(raw); err != nil || no != "" {
			t.Fatal(no, err)
		}
	}
	first := auditstream.Own{Kind: auditstream.KindStart}.Record(time.Now())
	put(first, a, b)
	put(auditstream.Own{Kind: auditstream.KindStart, Before: &s.kept.Head, Again: 2}.Record(time.Now()), a, b, c)
	if len(*said) != 1 || (*said)[0].Kind != KindBegins {
		t.Errorf("%v", *said)
	}
	put(a)
	if len(*said) != 2 || (*said)[1].Kind != KindRows {
		t.Errorf("%v", *said)
	}
}

func TestReadTold(t *testing.T) {
	good := auditstream.Named{Stream: "west/full", Head: auditstream.Head{Life: auditstream.NewLife(), N: 3, Hash: strings.Repeat("a", 96)}}
	b, _ := json.Marshal(good)
	if got, err := ReadTold(strings.NewReader(string(b) + string(b) + `{"end":true,"lines":2}`)); err != nil || len(got) != 2 || got[0] != good {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{`{}`, `x`, `{"stream":"west/full"}`, string(b), string(b) + `{"end":true,"lines":2}`, `{"end":true,"lines":0}` + string(b)} {
		if _, err := ReadTold(strings.NewReader(bad)); err == nil {
			t.Errorf("%s is taken", bad)
		}
	}
}

func TestVerify_FindsEachBreak(t *testing.T) {
	life := auditstream.NewLife()
	ls, _ := lines(t, auditstream.Head{Life: life}, 6)
	other, _ := lines(t, auditstream.Head{Life: life}, 6)
	next, _ := lines(t, auditstream.Head{Life: auditstream.NewLife()}, 2)
	for name, c := range map[string]struct {
		lines [][]byte
		want  string
	}{
		"whole":               {ls, ""},
		"one gone":            {slices.Concat(ls[:2], ls[3:]), "lines 3 to 3 of life"},
		"swapped":             {[][]byte{ls[0], ls[2], ls[1], ls[3], ls[4], ls[5]}, "are missing"},
		"changed":             {slices.Concat(ls[:2], [][]byte{bytes.Replace(ls[2], []byte(`"i":2`), []byte(`"i":3`), 1)}, ls[3:]), "line 3: no line"},
		"from anew":           {slices.Concat(ls[:2], other[2:]), "does not follow"},
		"twice":               {slices.Concat(ls[:2], ls[1:]), "stands after line 2"},
		"first gone":          {ls[1:], "lines 1 to 1"},
		"two lives":           {slices.Concat(ls, next), ""},
		"the old one goes on": {slices.Concat(ls[:3], next, ls[3:]), "stands after another life"},
	} {
		d := memdisk.New()
		if err := d.MkdirAll("west/full"); err != nil {
			t.Fatal(err)
		}
		f, err := d.Append("west/full/2026-12-26.0001.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(append(bytes.Join(c.lines, []byte("\n")), '\n'))
		r, err := Verify(d, "west/full", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(r.Breaks, "\n"); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func back(a *alarms) {
	if a.End("west/full") {
		a.Raise(Alarm{Kind: KindBack, Stream: "west/full", Text: "b"})
	}
}

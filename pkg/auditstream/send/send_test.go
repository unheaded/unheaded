// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package send

import (
	"bufio"
	"context"
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk/memdisk"
	"unheaded/pkg/auditstream/spool"
)

func key(t *testing.T) *auditstream.Key {
	t.Helper()
	k, c, err := auditstream.NewKey("x")
	if err != nil {
		t.Fatal(err)
	}
	key, err := auditstream.ParseKey(k, c)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// against runs a sender with n lines of size bytes against a receiver that says
// hello as it should and then does what the test wants.
func against(t *testing.T, n, size int, does func(c net.Conn, r *bufio.Reader)) *Sender {
	t.Helper()
	k, rk := key(t), key(t)
	s, err := spool.Open(memdisk.New(), spool.Options{Stream: "west/full", Max: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	for range n {
		if err := s.Append(true, auditstream.Record{Source: "exec", Data: []byte(`{"a":"` + strings.Repeat("x", size) + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			tc := tls.Server(c, rk.ServerConfig([]*auditstream.Cert{k.Cert()}))
			r := auditstream.NewReader(tc)
			var h auditstream.Hello
			if auditstream.ReadMessage(r, &h) == nil && auditstream.WriteMessage(tc, auditstream.Answer{}) == nil {
				does(tc, r)
			}
			_ = tc.Close()
		}
	}()
	snd := &Sender{Spool: s, Stream: "west/full", Addr: l.Addr().String(), Key: k, Receiver: rk.Cert(), Log: func(string) {}, Wait: time.Millisecond, MaxWait: 10 * time.Millisecond, Answer: 200 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { snd.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; _ = l.Close() })
	return snd
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("not in time: %s", what)
}

// A receiver that acknowledges what it was not sent makes the sender forget
// nothing.
func TestSender_AFalseAcknowledgement(t *testing.T) {
	s := against(t, 5, 10, func(c net.Conn, r *bufio.Reader) {
		_, _ = auditstream.ReadLine(r)
		_ = auditstream.WriteMessage(c, auditstream.Answer{N: 3, Hash: strings.Repeat("a", 96)})
		_, _ = auditstream.ReadLine(r)
	})
	eventually(t, "connections that end", func() bool { return s.State().Failures > 5 })
	if st := s.Spool.State(); st.Acked != 0 || st.Backlog != 6 {
		t.Errorf("%+v", st)
	}
}

// One that says fork every time gets a new life, though its hello showed no
// other history.
func TestSender_Fork(t *testing.T) {
	s := against(t, 5, 10, func(c net.Conn, r *bufio.Reader) {
		_, _ = auditstream.ReadLine(r)
		_ = auditstream.WriteMessage(c, auditstream.Answer{No: auditstream.NoFork})
	})
	eventually(t, "a new life", func() bool { return s.State().Renewals > 0 })
	eventually(t, "the count", func() bool { return s.State().Failures > 0 })
}

// One that reads and never answers is sent so much and no more, and is left
// after a while.
func TestSender_NoAnswer(t *testing.T) {
	got := make(chan int, 100)
	s := against(t, 100, 100<<10, func(_ net.Conn, r *bufio.Reader) {
		n := 0
		for {
			b, err := auditstream.ReadLine(r)
			if err != nil {
				got <- n
				return
			}
			n += len(b) + 1
		}
	})
	select {
	case n := <-got:
		if n < Window || n > Window+chunk+200<<10 {
			t.Errorf("%d bytes were sent without an answer", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the sender waits for ever")
	}
	if st := s.Spool.State(); st.Acked != 0 {
		t.Errorf("%+v", st)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package names

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// dns is a resolver on loopback that answers each question with what reply
// makes of it.
func dns(t *testing.T, reply func(m *dnsmessage.Message) []*dnsmessage.Message) string {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil {
				continue
			}
			for _, r := range reply(&m) {
				if b, err := r.Pack(); err == nil {
					_, _ = c.WriteTo(b, from)
				}
			}
		}
	}()
	return c.LocalAddr().String()
}

func answerTo(m *dnsmessage.Message, change func(*dnsmessage.Message), ptrs ...string) *dnsmessage.Message {
	r := &dnsmessage.Message{Header: dnsmessage.Header{ID: m.ID, Response: true}, Questions: m.Questions}
	for _, p := range ptrs {
		r.Answers = append(r.Answers, dnsmessage.Resource{
			Header: dnsmessage.ResourceHeader{Name: m.Questions[0].Name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET},
			Body:   &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(p)},
		})
	}
	if change != nil {
		change(r)
	}
	return r
}

func TestReverseAsksAndReads(t *testing.T) {
	asked, ids := make(chan string, 4), make(chan uint16, 4)
	server := dns(t, func(m *dnsmessage.Message) []*dnsmessage.Message {
		ids <- m.ID
		asked <- m.Questions[0].Name.String() + " " + m.Questions[0].Type.String()
		other := answerTo(m, func(r *dnsmessage.Message) {
			r.Questions = []dnsmessage.Question{{Name: dnsmessage.MustNewName("other."), Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}}
		}, "other.net.")
		return []*dnsmessage.Message{
			answerTo(m, func(r *dnsmessage.Message) { r.ID++ }, "late.net."), other,
			answerTo(m, func(r *dnsmessage.Message) { r.Response = false }, "echo.net."),
			answerTo(m, nil, "unheaded-wotan.unheaded-dev_data."),
		}
	})
	for addr, name := range map[string]string{
		"172.28.1.5":     "5.1.28.172.in-addr.arpa. TypePTR",
		"fd00:d0c0::1:f": "f.0.0.0.1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.c.0.d.0.0.d.f.ip6.arpa. TypePTR",
	} {
		got, err := reverse(server)(t.Context(), netip.MustParseAddr(addr))
		if q := <-asked; err != nil || strings.Join(got, ",") != "unheaded-wotan.unheaded-dev_data." || q != name {
			t.Errorf("%s: %v %v, asked for %s", addr, got, err, q)
		}
	}
	// Two questions, two ids: one that can be foreseen can be answered by others.
	if a, b := <-ids, <-ids; a == b {
		t.Errorf("both questions have the id %d", a)
	}
}

func TestReverseWithoutAnAnswer(t *testing.T) {
	a := netip.MustParseAddr("172.28.1.5")
	for name, change := range map[string]func(*dnsmessage.Message){
		"no such name": func(r *dnsmessage.Message) { r.RCode = dnsmessage.RCodeNameError },
		"cut off":      func(r *dnsmessage.Message) { r.Truncated = true },
	} {
		server := dns(t, func(m *dnsmessage.Message) []*dnsmessage.Message {
			return []*dnsmessage.Message{answerTo(m, change, "a.net.")}
		})
		if got, err := reverse(server)(t.Context(), a); err == nil || got != nil {
			t.Errorf("%s: %v", name, got)
		}
	}
	// "No such name" is an answer; a server that could not say is not.
	for code, none := range map[dnsmessage.RCode]bool{dnsmessage.RCodeNameError: true, dnsmessage.RCodeServerFailure: false, dnsmessage.RCodeRefused: false} {
		server := dns(t, func(m *dnsmessage.Message) []*dnsmessage.Message {
			return []*dnsmessage.Message{answerTo(m, func(r *dnsmessage.Message) { r.RCode = code })}
		})
		if _, err := reverse(server)(t.Context(), a); err == nil || errors.Is(err, errNoName) != none {
			t.Errorf("%s: %v", code, err)
		}
	}
	silent := dns(t, func(*dnsmessage.Message) []*dnsmessage.Message { return nil })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got, err := reverse(silent)(ctx, a); err == nil || got != nil || time.Since(start) > time.Second {
		t.Errorf("silent: %v %v after %s", got, err, time.Since(start))
	}
}

// Only where Docker's resolver is the one in use: any other would be asked
// about addresses that are nobody's business but ours.
func TestDockerLookupOnlyInDocker(t *testing.T) {
	if DockerLookup([]byte("# Docker\nnameserver 127.0.0.11\nsearch .\n")) == nil {
		t.Error("not in Docker")
	}
	for _, text := range []string{"", "nameserver 1.1.1.1\n", "# nameserver 127.0.0.11\n", "nameserver 127.0.0.53\n"} {
		if DockerLookup([]byte(text)) != nil {
			t.Errorf("%q is Docker", text)
		}
	}
}

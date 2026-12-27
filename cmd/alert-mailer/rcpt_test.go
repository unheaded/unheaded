// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"
)

// rcptRelay answers one mail, each address with its line of answers (250
// without one), and hands over what it was given after DATA, or "".
func rcptRelay(t *testing.T, answers map[string]string) (string, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan string, 1)
	go func() {
		var body strings.Builder
		defer func() { got <- body.String() }()
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		r := bufio.NewReader(c)
		say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		say("220 relay")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch line = strings.TrimSpace(line); {
			case strings.HasPrefix(line, "RCPT TO:"):
				a := answers[strings.Trim(strings.TrimPrefix(line, "RCPT TO:"), "<>")]
				if a == "" {
					a = "250 ok"
				}
				say(a)
			case line == "DATA":
				say("354 go on")
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" {
						break
					}
					body.WriteString(l)
				}
				say("250 taken")
			case line == "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	return ln.Addr().String(), got
}

// One address the relay refuses for good does not keep the mail from the
// others. Nobody left, or a refusal for now, is an error, and it is tried again.
func TestSend_OneAddressRefused(t *testing.T) {
	const a, b = "a@example.org", "b@example.org"
	for name, tt := range map[string]struct {
		answers map[string]string
		sent    bool
	}{
		"the first for good": {map[string]string{a: "550 no such user"}, true},
		"the last for good":  {map[string]string{b: "550 no such user"}, true},
		"both for good":      {map[string]string{a: "550 no", b: "550 no"}, false},
		"one for now":        {map[string]string{a: "451 later"}, false},
		"one each":           {map[string]string{a: "550 no", b: "451 later"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			addr, got := rcptRelay(t, tt.answers)
			s := &smtpSender{addr: addr, host: "127.0.0.1", from: "x@example.org", to: []string{a, b}, timeout: 10 * time.Second}
			err := s.Send(Message{Subject: "s", Body: "an intrusion\n"})
			if (err == nil) != tt.sent {
				t.Fatalf("Send: %v, want sent %v", err, tt.sent)
			}
			body := <-got
			if strings.Contains(body, "an intrusion") != tt.sent {
				t.Errorf("the relay got %q", body)
			}
			if tt.sent {
				for who := range tt.answers {
					if !strings.Contains(body, "refused to take this mail for "+who) {
						t.Errorf("the refused address is not named: %q", body)
					}
				}
			}
		})
	}
}

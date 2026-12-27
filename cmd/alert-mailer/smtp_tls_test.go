// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/metrics"
	"unheaded/pkg/tls/pqtest"
)

// The relay chooses its TLS (S-CNSA-NOW Step 114): one that stops at TLS 1.2
// is still talked to. The test relay's certificate is nobody's, so the mailer
// refuses it after that, and no handshake is counted: the observer's own error
// count is the series that is there from the start.
func TestStartTLSOutboundProfile(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	version := make(chan uint16, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(30 * time.Second))
		r := bufio.NewReader(c)
		say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		say("220 relay")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(line, "EHLO"):
				say("250-relay")
				say("250 STARTTLS")
			case strings.HasPrefix(line, "STARTTLS"):
				say("220 go ahead")
				var offered uint16
				_ = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, MaxVersion: tls.VersionTLS12,
					GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
						for _, v := range h.SupportedVersions {
							if v == tls.VersionTLS12 {
								offered = v
							}
						}
						return nil, nil
					}}).Handshake()
				version <- offered
				return
			}
		}
	}()
	host, _, _ := net.SplitHostPort(ln.Addr().String())
	s := &smtpSender{addr: ln.Addr().String(), host: host, from: "a@b.example", to: []string{"c@d.example"}, startTLS: true, timeout: 30 * time.Second}
	if err := s.Send(Message{}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("a relay nobody vouches for: %v", err)
	}
	if v := <-version; v != tls.VersionTLS12 {
		t.Fatal("the mailer no longer offers TLS 1.2 to a relay")
	}
	var b bytes.Buffer
	if err := metrics.DefaultRegistry.Gather(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "unheaded_tls_observer_errors_total 0") {
		t.Error("the mailer's registry has no TLS series")
	}
}

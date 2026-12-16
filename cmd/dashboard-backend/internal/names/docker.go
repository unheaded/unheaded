// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package names

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

// dockerDNS is Docker's embedded resolver, the only one whose reverse answers
// name containers.
const dockerDNS = "127.0.0.11"

// DockerLookup asks Docker's embedded resolver, or is nil when the process
// does not use it (resolvConf: what /etc/resolv.conf says).
//
// It does not go through net.Resolver: that one reads /etc/hosts first, where
// Docker writes the container's own addresses under its short id, and
// extra_hosts writes whatever it is told.
func DockerLookup(resolvConf []byte) Lookup {
	for line := range strings.Lines(string(resolvConf)) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "nameserver" && f[1] == dockerDNS {
			return reverse(net.JoinHostPort(dockerDNS, "53"))
		}
	}
	return nil
}

// errNoName is the answer that nothing has the address. Any other error leaves
// that open.
var errNoName = errors.New("no such name")

// reverse is a Lookup that asks server for an address's PTR records, once,
// over UDP. An answer that does not fit, or is of another question, is none.
func reverse(server string) Lookup {
	return func(ctx context.Context, addr netip.Addr) ([]string, error) {
		name, err := dnsmessage.NewName(arpa(addr))
		if err != nil {
			return nil, fmt.Errorf("the name of %s: %w", addr, err)
		}
		question := dnsmessage.Question{Name: name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}
		var random [2]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, err
		}
		id := binary.BigEndian.Uint16(random[:])
		query, err := (&dnsmessage.Message{Header: dnsmessage.Header{ID: id, RecursionDesired: true}, Questions: []dnsmessage.Question{question}}).Pack()
		if err != nil {
			return nil, err
		}
		var d net.Dialer
		conn, err := d.DialContext(ctx, "udp", server)
		if err != nil {
			return nil, err
		}
		defer func() { _ = conn.Close() }()
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()
		if _, err := conn.Write(query); err != nil {
			return nil, err
		}
		buf := make([]byte, 1232)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return nil, err
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || m.ID != id || !m.Response || len(m.Questions) != 1 || !strings.EqualFold(m.Questions[0].Name.String(), name.String()) {
				continue // another question's answer; ours may still come
			}
			if m.RCode == dnsmessage.RCodeNameError {
				return nil, errNoName
			}
			if m.Truncated || m.RCode != dnsmessage.RCodeSuccess {
				return nil, errors.New("no answer: " + m.RCode.String())
			}
			var out []string
			for _, a := range m.Answers {
				if p, ok := a.Body.(*dnsmessage.PTRResource); ok && strings.EqualFold(a.Header.Name.String(), name.String()) {
					out = append(out, p.PTR.String())
				}
			}
			return out, nil
		}
	}
}

// arpa is the name an address's PTR record stands under.
func arpa(a netip.Addr) string {
	var b strings.Builder
	if a.Is4() {
		v := a.As4()
		return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa.", v[3], v[2], v[1], v[0])
	}
	v := a.As16()
	for i := len(v) - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "%x.%x.", v[i]&15, v[i]>>4)
	}
	return b.String() + "ip6.arpa."
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"net/netip"
	"testing"
)

// A declared proxy whose own client is a proxy nobody declared.
func TestRoad_UndeclaredProxyBehindDeclared(t *testing.T) {
	inside := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12")}
	for _, c := range []struct {
		name, list, hdr string
		lines           []string
	}{
		{"proxy appends (nginx, haproxy)", "172.28.1.9", "", []string{"X-Forwarded-For: 203.0.113.9, 172.28.1.1"}},
		{"proxy appends, loopback hop", "172.28.1.9", "", []string{"X-Forwarded-For: 203.0.113.9, 127.0.0.1"}},
		{"proxy appends a line (haproxy)", "172.28.1.9", "", []string{"X-Forwarded-For: 203.0.113.9", "X-Forwarded-For: 172.28.1.1"}},
		{"proxy overwrites, tunnel's marks stay", "172.28.1.9", "", []string{"X-Forwarded-For: 172.28.1.1", "Cf-Connecting-Ip: 203.0.113.9", "Cf-Ray: 1", "Cdn-Loop: cloudflare"}},
	} {
		a := ClientAddr(asked("172.28.1.9:1", c.lines...), proxies(t, c.list, c.hdr))
		if a.In(inside) {
			t.Errorf("%s: %+v is inside", c.name, a)
		}
	}
}

// What a request says once a declared proxy has handled it: the proxy's own
// headers are no sign of another proxy, and whatever else a tunnel left is.
func TestRoad_RelayedOrTrusted(t *testing.T) {
	const proxy, local, visitor = "172.28.1.9", "172.28.1.1", "203.0.113.9"
	xff := func(v string) string { return "X-Forwarded-For: " + v }
	for _, c := range []struct {
		name, header, client string
		via                  Via
		lines                []string
	}{
		// Trusted: only the declared proxy's own writing.
		{"Traefik", "", visitor, ViaTrusted, []string{xff(visitor), "X-Real-Ip: " + visitor, "X-Forwarded-Host: board.test", "X-Forwarded-Port: 443", "X-Forwarded-Proto: https", "X-Forwarded-Server: traefik"}},
		{"Traefik, a local client", "", local, ViaTrusted, []string{xff(local), "X-Real-Ip: " + local, "X-Forwarded-Host: 192.0.2.1:8443", "X-Forwarded-Port: 443", "X-Forwarded-Proto: wss", "X-Forwarded-Server: traefik"}},
		{"Caddy", "", local, ViaTrusted, []string{xff(local), "X-Forwarded-Host: x", "X-Forwarded-Proto: https", "Via: 2.0 Caddy"}},
		{"HAProxy's Forwarded", "", local, ViaTrusted, []string{xff(local), "Forwarded: proto=http;for=" + local}},
		{"Forwarded with a port", "", local, ViaTrusted, []string{xff(local), `Forwarded: for="` + local + `:4711";by=10.0.0.1`}},
		{"two declared proxies", "", local, ViaTrusted, []string{xff(local + ", 172.28.1.10"), "Via: 1.1 a, 1.1 b", "X-Real-Ip: 172.28.1.10", "X-Forwarded-Proto: https, http"}},
		{"the client named twice", "", local, ViaTrusted, []string{xff(local + ", " + local)}},
		{"a declared tunnel", "CF-Connecting-IP", visitor, ViaTrusted, []string{xff(visitor), "Cf-Connecting-Ip: " + visitor, "Cf-Ray: 1", "Cf-Ipcountry: NL", "Cf-Visitor: {\"scheme\":\"https\"}", "Cdn-Loop: cloudflare; loops=1"}},
		{"a declared tailnet proxy", "", "100.64.0.7", ViaTrusted, []string{xff("100.64.0.7"), "Tailscale-User-Login: a@b", "X-Forwarded-Host: x", "X-Forwarded-Proto: https"}},

		{"a declared tailnet proxy, IPv6", "", "fd7a:115c:a1e0::7", ViaTrusted, []string{xff("fd7a:115c:a1e0::7"), "Tailscale-User-Login: a@b"}},

		// Relayed.
		{"a further hop", "", local, ViaRelayed, []string{xff(visitor + ", " + local)}},
		{"a further hop in a second line", "", local, ViaRelayed, []string{xff(visitor), xff(local)}},
		{"a further hop that is no address", "", local, ViaRelayed, []string{xff("unknown, " + local)}},
		{"a hop left of a declared proxy", "", local, ViaRelayed, []string{xff(visitor + ", 172.28.1.10, " + local)}},
		{"a chain in underscores beside the proxy's", "", local, ViaRelayed, []string{xff(local), "x_forwarded_for: " + visitor}},
		{"CF-Connecting-IP names another", "", local, ViaRelayed, []string{xff(local), "Cf-Connecting-Ip: " + visitor}},
		{"the same in odd spelling", "", local, ViaRelayed, []string{xff(local), "cf_connecting_ip: " + visitor}},
		{"True-Client-IP names another", "", local, ViaRelayed, []string{xff(local), "True-Client-Ip: " + visitor}},
		{"X-Real-IP names another", "", local, ViaRelayed, []string{xff(local), "X-Real-Ip: " + visitor}},
		{"X-Real-IP is no address", "", local, ViaRelayed, []string{xff(local), "X-Real-Ip: x"}},
		{"ingress-nginx's copy of the old chain", "", local, ViaRelayed, []string{xff(local), "X-Original-Forwarded-For: " + visitor}},
		{"Forwarded names another", "", local, ViaRelayed, []string{xff(local), "Forwarded: for=" + visitor}},
		{"Forwarded names another first", "", local, ViaRelayed, []string{xff(local), "Forwarded: for=" + visitor + ", for=" + local}},
		{"Forwarded names nobody", "", local, ViaRelayed, []string{xff(local), "Forwarded: proto=https"}},
		{"Forwarded hides its name", "", local, ViaRelayed, []string{xff(local), "Forwarded: for=_hidden"}},
		{"more in Via than there are declared proxies", "", local, ViaRelayed, []string{xff(local), "Via: 1.1 tunnel, 1.1 nginx"}},
		{"more in X-Forwarded-Host", "", local, ViaRelayed, []string{xff(local), "X-Forwarded-Host: public.test, inner"}},
		{"more in X-Forwarded-Proto", "", local, ViaRelayed, []string{xff(local), "X-Forwarded-Proto: https", "X-Forwarded-Proto: http"}},
		{"only Cf-Ray is left", "", local, ViaRelayed, []string{xff(local), "Cf-Ray: 1"}},
		{"only Cdn-Loop is left", "", "127.0.0.1", ViaRelayed, []string{xff("127.0.0.1"), "Cdn-Loop: cloudflare"}},
		{"only a tailnet mark is left", "", "127.0.0.1", ViaRelayed, []string{xff("127.0.0.1"), "Tailscale-User-Login: a@b"}},
		{"the visitor vouches for the tunnel's mark", "", "127.0.0.1", ViaRelayed, []string{xff("127.0.0.1"), "Cf-Ray: 1", "X-Client-Ip: 127.0.0.1", "True-Client-Ip: 127.0.0.1"}},
		{"a named header, the chain goes on", "Edge-Client", local, ViaRelayed, []string{"Edge-Client: " + local, xff(visitor + ", " + local)}},
		{"a named header and no chain", "Edge-Client", local, ViaRelayed, []string{"Edge-Client: " + local, "Cf-Connecting-Ip: " + visitor}},
		{"the named header is the tunnel's, the proxy says otherwise", "CF-Connecting-IP", proxy, ViaUnknown, []string{xff(local), "Cf-Connecting-Ip: " + visitor}},
	} {
		p := proxies(t, proxy+",172.28.1.10", c.header)
		a := ClientAddr(asked(proxy+":1", c.lines...), p)
		if a.Client != c.client || a.Via != c.via {
			t.Errorf("%s: client %s via %s, want %s %s", c.name, a.Client, a.Via, c.client, c.via)
		}
		outside := c.via != ViaTrusted
		if a.ThroughUnknownProxy() != outside {
			t.Errorf("%s: ThroughUnknownProxy %v", c.name, !outside)
		}
		if in := a.In([]netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}); in == outside {
			t.Errorf("%s: In %v", c.name, in)
		}
	}
}

// The further names by which some proxy or tunnel writes the client.
func TestRoad_AddressNamesAreMarks(t *testing.T) {
	for _, n := range []string{"X-Proxyuser-Ip", "Proxy-Client-Ip", "Wl-Proxy-Client-Ip", "X-Vercel-Forwarded-For", "X-Nf-Client-Connection-Ip",
		"Do-Connecting-Ip", "X-Ms-Client-Ip", "X-Remote-Address", "Incap-Client-Ip", "X-Sucuri-Clientip", "Ali-Cdn-Real-Ip", "X-Azure-Socketip"} {
		if a := ClientAddr(asked("127.0.0.1:1", n+": 203.0.113.9"), Proxies{}); a.Via != ViaUnknown {
			t.Errorf("%s from an undeclared peer: %s", n, a.Via)
		}
		if a := ClientAddr(asked("172.28.1.9:1", "X-Forwarded-For: 127.0.0.1", n+": 203.0.113.9"), proxies(t, "172.28.1.9", "")); a.Via != ViaRelayed {
			t.Errorf("%s behind the declared proxy: %s", n, a.Via)
		}
	}
}

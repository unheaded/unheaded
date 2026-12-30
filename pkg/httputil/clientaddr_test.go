// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// proxies is the trusted list of a test, with the named header if any.
func proxies(t testing.TB, list, header string) Proxies {
	t.Helper()
	p, err := ParseTrustedProxies(list)
	if err != nil {
		t.Fatal(err)
	}
	if header != "" {
		if p, err = p.WithClientHeader(header); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// asked is a request from remote with header lines "Name: value", put in the
// map as they are written: nothing makes the name canonical.
func asked(remote string, lines ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = remote
	for _, l := range lines {
		name, value, _ := strings.Cut(l, ":")
		r.Header[name] = append(r.Header[name], strings.TrimSpace(value))
	}
	return r
}

func TestClientAddr(t *testing.T) {
	const peer = "192.0.2.1:4000"
	hops := func(n int) string { return strings.Repeat("198.51.100.7, ", n-1) + "198.51.100.7" }
	for _, c := range []struct {
		name    string
		trusted string
		header  string
		remote  string
		lines   []string
		client  string
		via     Via
	}{
		// Nobody declared.
		{"no header", "", "", peer, nil, "192.0.2.1", ViaDirect},
		{"X-Forwarded-For", "", "", peer, []string{"X-Forwarded-For: 10.0.0.5"}, "192.0.2.1", ViaUnknown},
		{"Forwarded", "", "", peer, []string{"Forwarded: for=10.0.0.5"}, "192.0.2.1", ViaUnknown},
		{"X-Real-IP", "", "", peer, []string{"X-Real-Ip: 10.0.0.5"}, "192.0.2.1", ViaUnknown},
		{"CF-Connecting-IP", "", "", peer, []string{"Cf-Connecting-Ip: 10.0.0.5"}, "192.0.2.1", ViaUnknown},
		{"True-Client-IP", "", "", peer, []string{"True-Client-Ip: 10.0.0.5"}, "192.0.2.1", ViaUnknown},
		{"only a tunnel's own mark", "", "", peer, []string{"Cf-Ray: 8f00"}, "192.0.2.1", ViaUnknown},
		{"only Via", "", "", peer, []string{"Via: 1.1 squid"}, "192.0.2.1", ViaUnknown},
		{"only X-Forwarded-Proto", "", "", peer, []string{"X-Forwarded-Proto: https"}, "192.0.2.1", ViaUnknown},
		{"an empty value is still a header", "", "", peer, []string{"X-Forwarded-For:"}, "192.0.2.1", ViaUnknown},
		{"a name in another case", "", "", peer, []string{"x-fOrWaRdEd-fOr: 10.0.0.5"}, "192.0.2.1", ViaUnknown},
		{"a name with underscores", "", "", peer, []string{"X_Forwarded_For: 10.0.0.5"}, "192.0.2.1", ViaUnknown},
		{"a forwarding header named hop-by-hop", "", "", peer, []string{"Connection: close, x-forwarded-for"}, "192.0.2.1", ViaUnknown},
		{"an ordinary Connection", "", "", peer, []string{"Connection: keep-alive, Upgrade", "Upgrade: websocket"}, "192.0.2.1", ViaDirect},
		{"the header this host names", "", "Edge-Client", peer, []string{"Edge-Client: 10.0.0.5"}, "192.0.2.1", ViaUnknown},
		{"a peer beside the trusted one", "192.0.2.2/32", "", peer, []string{"X-Forwarded-For: 10.0.0.5"}, "192.0.2.1", ViaUnknown},

		// A declared proxy.
		{"trusted, one hop", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 198.51.100.7"}, "198.51.100.7", ViaTrusted},
		{"trusted, a chain past another proxy", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 203.0.113.1, 198.51.100.7, 192.0.2.9"}, "198.51.100.7", ViaRelayed},
		{"trusted, a spoofed leftmost hop", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 127.0.0.1, 198.51.100.7"}, "198.51.100.7", ViaRelayed},
		{"trusted, a spoofed leftmost hop that names a proxy", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 192.0.2.1, 198.51.100.7"}, "198.51.100.7", ViaTrusted},
		{"trusted, two lines are one chain", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 127.0.0.1", "X-Forwarded-For: 198.51.100.7"}, "198.51.100.7", ViaRelayed},
		{"trusted, two spellings of the name have no order", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 198.51.100.7", "x-forwarded-for: 127.0.0.1"}, "192.0.2.1", ViaUnknown},
		{"trusted, no header", "192.0.2.0/24", "", peer, nil, "192.0.2.1", ViaDirect},
		{"trusted, every hop is a proxy", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 192.0.2.9"}, "192.0.2.1", ViaTrusted},
		{"trusted, a hop that does not parse", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 198.51.100.7, nonsense"}, "192.0.2.1", ViaUnknown},
		{"trusted, a bad hop behind a proxy", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 198.51.100.7, nonsense, 192.0.2.9"}, "192.0.2.1", ViaUnknown},
		{"trusted, a bad hop past the client is not reached", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: nonsense, 198.51.100.7"}, "198.51.100.7", ViaRelayed},
		{"trusted, an empty chain", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For:"}, "192.0.2.1", ViaUnknown},
		{"trusted, an empty nearest hop", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 198.51.100.7,"}, "192.0.2.1", ViaUnknown},
		{"trusted, a hop with a zone", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: fe80::1%eth0"}, "192.0.2.1", ViaUnknown},
		{"trusted, 32 hops", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: " + hops(32)}, "198.51.100.7", ViaTrusted},
		{"trusted, 33 hops", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: " + hops(33)}, "192.0.2.1", ViaUnknown},
		{"trusted, over 4 KiB", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: " + strings.Repeat("x", 4096) + ", 198.51.100.7"}, "192.0.2.1", ViaUnknown},
		{"trusted, only headers that name no chain", "192.0.2.0/24", "", peer, []string{"X-Real-Ip: 127.0.0.1"}, "192.0.2.1", ViaUnknown},
		{"trusted, only Forwarded", "192.0.2.0/24", "", peer, []string{"Forwarded: for=127.0.0.1"}, "192.0.2.1", ViaUnknown},
		{"trusted, the chain named hop-by-hop", "192.0.2.0/24", "", peer, []string{"Connection: X-Forwarded-For", "X-Forwarded-For: 198.51.100.7"}, "192.0.2.1", ViaUnknown},
		{"trusted, a mapped hop is IPv4", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: ::ffff:198.51.100.7"}, "198.51.100.7", ViaTrusted},
		{"trusted, a mapped hop that is a proxy", "192.0.2.0/24", "", peer, []string{"X-Forwarded-For: 198.51.100.7, ::ffff:192.0.2.9"}, "198.51.100.7", ViaTrusted},

		// Peers of other shapes.
		{"a mapped peer matches an IPv4 network", "192.0.2.0/24", "", "[::ffff:192.0.2.1]:4000", []string{"X-Forwarded-For: 198.51.100.7"}, "198.51.100.7", ViaTrusted},
		{"a mapped network matches an IPv4 peer", "::ffff:192.0.2.0/120", "", peer, []string{"X-Forwarded-For: 198.51.100.7"}, "198.51.100.7", ViaTrusted},
		{"an address without a length is that address", "192.0.2.1", "", peer, []string{"X-Forwarded-For: 198.51.100.7"}, "198.51.100.7", ViaTrusted},
		{"an IPv6 peer with a zone", "fe80::/10", "", "[fe80::1%eth0]:4000", []string{"X-Forwarded-For: 2001:db8::7"}, "2001:db8::7", ViaTrusted},
		{"a peer without a port", "", "", "192.0.2.1", nil, "192.0.2.1", ViaDirect},
		{"a peer that is no address", "192.0.2.0/24", "", "@", nil, "@", ViaDirect},
		{"a peer that is no address, with a header", "192.0.2.0/24", "", "@", []string{"X-Forwarded-For: 127.0.0.1"}, "@", ViaUnknown},

		// HTTP_CLIENT_ADDR_HEADER.
		{"named header", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip: 198.51.100.7"}, "198.51.100.7", ViaTrusted},
		{"named header beside a chain that agrees", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip: 198.51.100.7", "X-Forwarded-For: 127.0.0.1, 198.51.100.7"}, "198.51.100.7", ViaRelayed},
		{"named header the client sent, passed on by a proxy that adds a chain", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip: 127.0.0.1", "X-Forwarded-For: 198.51.100.7"}, "192.0.2.1", ViaUnknown},
		{"named header beside a bad chain", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip: 198.51.100.7", "X-Forwarded-For: nonsense"}, "192.0.2.1", ViaUnknown},
		{"named header twice", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip: 127.0.0.1", "Cf-Connecting-Ip: 198.51.100.7"}, "192.0.2.1", ViaUnknown},
		{"named header in two spellings", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip: 127.0.0.1", "cf-connecting-ip: 198.51.100.7"}, "192.0.2.1", ViaUnknown},
		{"named header with a list", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip: 127.0.0.1, 198.51.100.7"}, "192.0.2.1", ViaUnknown},
		{"named header empty", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip:"}, "192.0.2.1", ViaUnknown},
		{"named header that names a proxy", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"Cf-Connecting-Ip: 192.0.2.9"}, "192.0.2.1", ViaUnknown},
		{"named header absent, a chain present", "192.0.2.0/24", "CF-Connecting-IP", peer, []string{"X-Forwarded-For: 198.51.100.7"}, "192.0.2.1", ViaUnknown},
		{"named header absent, nothing else", "192.0.2.0/24", "CF-Connecting-IP", peer, nil, "192.0.2.1", ViaDirect},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := ClientAddr(asked(c.remote, c.lines...), proxies(t, c.trusted, c.header))
			if got.Client != c.client || got.Via != c.via {
				t.Errorf("client %q via %q, want %q via %q", got.Client, got.Via, c.client, c.via)
			}
		})
	}
}

// The names reach the server over a socket in whatever case the peer chose.
func TestClientAddr_AsTheServerReadsIt(t *testing.T) {
	r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(
		"GET / HTTP/1.1\r\nHost: x\r\nx-forwarded-FOR: 127.0.0.1\r\nX-Forwarded-For: 198.51.100.7\r\n\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	r.RemoteAddr = "192.0.2.1:4000"
	if got := ClientAddr(r, Proxies{}); got.Via != ViaUnknown || got.Client != "192.0.2.1" {
		t.Errorf("undeclared: %+v", got)
	}
	if got := ClientAddr(r, proxies(t, "192.0.2.1", "")); got.Via != ViaRelayed || got.Client != "198.51.100.7" {
		t.Errorf("declared: %+v", got)
	}
}

func TestClientAddr_PeerStaysThePeer(t *testing.T) {
	got := ClientAddr(asked("[::ffff:192.0.2.1]:4000", "X-Forwarded-For: 198.51.100.7"), proxies(t, "192.0.2.0/24", ""))
	if got.Peer != "192.0.2.1" || got.Client != "198.51.100.7" {
		t.Errorf("%+v", got)
	}
}

func TestClientAddr_Unit(t *testing.T) {
	wide, err := Proxies{}.WithIPv6Prefix(56)
	if err != nil {
		t.Fatal(err)
	}
	one, err := Proxies{}.WithIPv6Prefix(128)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		remote string
		p      Proxies
		want   string
	}{
		{"192.0.2.1:4000", Proxies{}, "192.0.2.1"},
		{"[::ffff:192.0.2.1]:4000", Proxies{}, "192.0.2.1"},
		{"[2001:db8:1:2:3:4:5:6]:4000", Proxies{}, "2001:db8:1:2::/64"},
		{"[2001:db8:1:2:ffff::1]:4000", Proxies{}, "2001:db8:1:2::/64"},
		{"[2001:db8:1:2ff::1]:4000", wide, "2001:db8:1:200::/56"},
		{"[2001:db8::1]:4000", one, "2001:db8::1/128"},
		{"[fe80::1%eth0]:4000", Proxies{}, "fe80::/64"},
		{"@", Proxies{}, "@"},
	} {
		if got := ClientAddr(asked(c.remote), c.p).Unit; got != c.want {
			t.Errorf("%s: unit %q, want %q", c.remote, got, c.want)
		}
	}
	got := ClientAddr(asked("192.0.2.1:1", "X-Forwarded-For: 2001:db8:1:2::9"), proxies(t, "192.0.2.1", ""))
	if got.Unit != "2001:db8:1:2::/64" {
		t.Errorf("the unit is the client's, not the peer's: %+v", got)
	}
}

// In is what opens a route to a network: the client's own address, and never
// one that only a proxy's stands for.
func TestAddr_In(t *testing.T) {
	inside := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12")}
	const gw = "172.28.1.1:4000"
	for _, c := range []struct {
		name    string
		trusted string
		remote  string
		lines   []string
		want    bool
	}{
		{"direct, inside", "", gw, nil, true},
		{"direct, outside", "", "198.51.100.7:1", nil, false},
		{"undeclared proxy inside", "", gw, []string{"Cf-Connecting-Ip: 127.0.0.1"}, false},
		{"declared proxy, client inside", "172.28.1.1", gw, []string{"X-Forwarded-For: 172.28.3.4"}, true},
		{"declared proxy, client outside", "172.28.1.1", gw, []string{"X-Forwarded-For: 198.51.100.7"}, false},
		// A client can name X-Forwarded-For in Connection, and a proxy that
		// then drops the header it has just written forwards a bare request.
		{"declared proxy, no header", "172.28.1.1", gw, nil, false},
		// ... and one that names the client where nobody was told to look.
		{"declared proxy, only X-Real-IP", "172.28.1.1", gw, []string{"X-Real-Ip: 172.28.3.4"}, false},
		{"declared proxies only", "172.28.1.0/24", gw, []string{"X-Forwarded-For: 172.28.1.9"}, false},
		{"no address", "", "@", nil, false},
		{"mapped", "", "[::ffff:172.28.1.9]:1", nil, true},
	} {
		if got := ClientAddr(asked(c.remote, c.lines...), proxies(t, c.trusted, "")).In(inside); got != c.want {
			t.Errorf("%s: in = %v, want %v", c.name, got, c.want)
		}
	}
	if (Addr{}).In(inside) {
		t.Error("the zero Addr is inside")
	}
}

func TestParseTrustedProxies(t *testing.T) {
	for _, s := range []string{"", "  "} {
		if p, err := ParseTrustedProxies(s); err != nil || p.Declared() {
			t.Errorf("%q: declared %v, %v; want none", s, p.Declared(), err)
		}
	}
	if p, err := ParseTrustedProxies(" 10.0.0.0/8 , fc00::/7,192.0.2.1 "); err != nil || !p.Declared() {
		t.Errorf("a good list: %v", err)
	}
	for _, bad := range []string{
		"10.0.0.0/33", "nonsense", "10.0.0.1,,10.0.0.2", "10.0.0.1,", "fe80::1%eth0", "10.0.0.1:80",
		// The whole internet, and the ways to write it.
		"0.0.0.0/0", "::/0", "0.0.0.0/1,128.0.0.0/1", "::/1,8000::/1", "2000::/3", "10.0.0.1,0.0.0.0/0",
		"0.0.0.0/7", "::/6", "::ffff:0:0/96", "::ffff:0.0.0.0/97", "::ffff:10.0.0.0/95",
	} {
		if _, err := ParseTrustedProxies(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestProxiesFromEnv(t *testing.T) {
	t.Setenv(EnvTrustedProxies, "")
	t.Setenv(EnvClientAddrHeader, "")
	t.Setenv(EnvClientIPv6Prefix, "")
	p, err := ProxiesFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if p.Declared() {
		t.Error("nothing set, a proxy declared")
	}
	if got := ClientAddr(asked("[2001:db8::1]:1"), p); got.Unit != "2001:db8::/64" || got.Via != ViaDirect {
		t.Errorf("defaults: %+v", got)
	}
	t.Setenv(EnvTrustedProxies, "192.0.2.1")
	t.Setenv(EnvClientAddrHeader, "CF-Connecting-IP")
	t.Setenv(EnvClientIPv6Prefix, "48")
	if p, err = ProxiesFromEnv(); err != nil {
		t.Fatal(err)
	}
	if got := ClientAddr(asked("192.0.2.1:1", "Cf-Connecting-Ip: 2001:db8:1:2::3"), p); got.Unit != "2001:db8:1::/48" || got.Via != ViaTrusted {
		t.Errorf("all three set: %+v", got)
	}

	for key, bads := range map[string][]string{
		EnvTrustedProxies:   {"0.0.0.0/0", "::/0", "10.0.0.0/99", "a,b"},
		EnvClientAddrHeader: {"X Real", "X_Real_IP", "X-Real-IP:", "é", "X-Forwarded-For", "x-forwarded-for", "Forwarded", "Connection", "Host", "-"},
		EnvClientIPv6Prefix: {"0", "129", "-1", "x", "64.0", "/64"},
	} {
		for _, bad := range bads {
			t.Run(key+"="+bad, func(t *testing.T) {
				t.Setenv(key, bad)
				if _, err := ProxiesFromEnv(); err == nil || !strings.Contains(err.Error(), key) {
					t.Errorf("error %v, want one that names %s", err, key)
				}
			})
		}
	}
}

func TestForwardedProto(t *testing.T) {
	p := proxies(t, "192.0.2.1", "")
	for _, c := range []struct{ remote, value, want string }{
		{"192.0.2.1:1", "https", "https"},
		{"192.0.2.1:1", "https, HTTP", "http"},
		{"192.0.2.1:1", "https, gopher", ""},
		{"203.0.113.9:1", "https", ""},
	} {
		if got := ForwardedProto(asked(c.remote, "X-Forwarded-Proto: "+c.value), p); got != c.want {
			t.Errorf("%s says %q: %q, want %q", c.remote, c.value, got, c.want)
		}
	}
}

// Whatever a client writes: with nobody declared it changes no address, and
// with a proxy declared it never makes the client one of the proxies.
func FuzzClientAddr(f *testing.F) {
	for _, s := range []string{"", "127.0.0.1", "127.0.0.1, 198.51.100.7", "192.0.2.9", "::ffff:192.0.2.9", "x,192.0.2.9", ",", "fe80::1%x", " 1.2.3.4\t"} {
		f.Add("X-Forwarded-For", s, "Cf-Connecting-Ip", s)
		f.Add("x-forwarded-for", s, "X-Forwarded-For", "198.51.100.7")
		f.Add("Connection", s, "X_Real_IP", s)
	}
	inside := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("127.0.0.0/8")}
	trusted := netip.MustParsePrefix("192.0.2.0/24")
	declared, named := proxies(f, "192.0.2.0/24", ""), proxies(f, "192.0.2.0/24", "CF-Connecting-IP")
	f.Fuzz(func(t *testing.T, n1, v1, n2, v2 string) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "192.0.2.1:4000"
		r.Header[n1] = append(r.Header[n1], v1)
		r.Header[n2] = append(r.Header[n2], v2)
		got := ClientAddr(r, Proxies{})
		if got.Client != got.Peer || got.Peer != "192.0.2.1" || got.Via == ViaTrusted {
			t.Fatalf("nobody declared: %+v", got)
		}
		for _, p := range []Proxies{declared, named} {
			got := ClientAddr(r, p)
			if got.Client == got.Peer {
				if got.In(inside) {
					t.Fatalf("a proxy's own address is inside: %+v", got)
				}
				continue
			}
			a, err := netip.ParseAddr(got.Client)
			if err != nil || trusted.Contains(a.Unmap()) || got.Via == ViaDirect || got.Via == ViaUnknown {
				t.Fatalf("client from a header: %+v (%v)", got, err)
			}
			// The nearest entry of a chain is the proxy's: a chain the
			// client wrote, with the address the proxy saw after it, says
			// that address.
		}
		// A proxy that appends: the client is what it saw, whatever came.
		r = httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "192.0.2.1:4000"
		r.Header["X-Forwarded-For"] = []string{v1, v2 + ", 198.51.100.7"}
		if got := ClientAddr(r, declared); got.In(inside) || (got.Client != "198.51.100.7" && got.Via != ViaUnknown) {
			t.Fatalf("a chain the proxy ended: %+v", got)
		}
	})
}

// The counter an alert reads: there at zero before the first request, so that
// its first rise is a rise, and moved by an unknown proxy alone (ADR-168 D4).
func TestInstrument_CountsUnknownProxies(t *testing.T) {
	const svc = "t_unknown_proxy"
	t.Setenv(EnvTrustedProxies, "192.0.2.1")
	m := NewServiceMetrics(svc)
	series := func(n string) string {
		return `unheaded_http_unknown_proxy_requests_total{service="` + svc + `"} ` + n
	}
	if out := scrapeService(t, svc); !strings.Contains(out, series("0")) {
		t.Fatalf("no series at zero from the start:\n%s", out)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(http.ResponseWriter, *http.Request) {})
	h := m.Instrument(mux, mux)
	h.ServeHTTP(httptest.NewRecorder(), asked("203.0.113.9:1"))
	h.ServeHTTP(httptest.NewRecorder(), asked("192.0.2.1:1", "X-Forwarded-For: 198.51.100.7"))
	if out := scrapeService(t, svc); !strings.Contains(out, series("0")) {
		t.Fatalf("a direct request or a declared proxy's was counted:\n%s", out)
	}
	h.ServeHTTP(httptest.NewRecorder(), asked("203.0.113.9:1", "Cf-Connecting-Ip: 198.51.100.7"))
	if out := scrapeService(t, svc); !strings.Contains(out, series("1")) {
		t.Fatalf("one unknown proxy request, want one counted:\n%s", out)
	}
	h.ServeHTTP(httptest.NewRecorder(), asked("192.0.2.1:1", "X-Forwarded-For: 198.51.100.7, 172.28.1.1"))
	if out := scrapeService(t, svc); !strings.Contains(out, series("2")) {
		t.Fatalf("an unknown proxy behind the declared one was not counted:\n%s", out)
	}
}

func TestServiceMetrics_BadProxySettingIsRefusedAtStart(t *testing.T) {
	for key, bad := range map[string]string{
		EnvTrustedProxies: "0.0.0.0/0", EnvClientAddrHeader: "X_Real_IP", EnvClientIPv6Prefix: "200",
	} {
		t.Run(key, func(t *testing.T) {
			got := swapRefuse(t)
			t.Setenv(key, bad)
			svc := "t_refused_" + strings.ToLower(key)
			m := NewServiceMetrics(svc)
			RequireReadySettings(svc + "_early")
			if len(*got) != 2 || !strings.Contains((*got)[0], svc+": "+key) || !strings.Contains((*got)[1], svc+"_early: "+key) {
				t.Fatalf("refusals: %q, want two that name the service and %s", *got, key)
			}
			// The stand-in returns, as the real one never does.
			mux := http.NewServeMux()
			m.Instrument(mux, mux).ServeHTTP(httptest.NewRecorder(), asked("203.0.113.9:1"))
		})
	}
}

// A server that does not pass Instrument counts too, and a request that passes
// both is counted once.
func TestCountUnknownProxies(t *testing.T) {
	const svc = "t_unknown_proxy_chain"
	t.Setenv(EnvTrustedProxies, "192.0.2.1")
	proxies, err := ProxiesFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(http.ResponseWriter, *http.Request) {})
	alone := CountUnknownProxies(svc, proxies, mux)
	want := func(n string) {
		t.Helper()
		if out := scrapeService(t, svc); !strings.Contains(out, `unheaded_http_unknown_proxy_requests_total{service="`+svc+`"} `+n) {
			t.Fatalf("want %s counted:\n%s", n, out)
		}
	}
	want("0")
	alone.ServeHTTP(httptest.NewRecorder(), asked("203.0.113.9:1"))
	alone.ServeHTTP(httptest.NewRecorder(), asked("192.0.2.1:1", "X-Forwarded-For: 198.51.100.7"))
	want("0")
	alone.ServeHTTP(httptest.NewRecorder(), asked("203.0.113.9:1", "Cf-Connecting-Ip: 198.51.100.7"))
	want("1")
	NewServiceMetrics(svc).Instrument(mux, alone).ServeHTTP(httptest.NewRecorder(), asked("203.0.113.9:1", "Cf-Connecting-Ip: 198.51.100.7"))
	want("2")
}

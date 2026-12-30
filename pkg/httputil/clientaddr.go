// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// Who the client of a request is, and how the request came (ADR-168). This
// file is the only one that reads a forwarding header for an address
// (scripts/check-forwarded-headers.sh).
//
// A connection says who its peer is and nothing else does. When the peer is a
// proxy the peer is not the client, and what the proxy says about the client
// is worth something only when the host has declared that proxy: anyone can
// write the header. So:
//
//   - a peer nobody declared, and no forwarding header: the peer is the
//     client (ViaDirect);
//   - a declared proxy that names the client: that client (ViaTrusted);
//   - the same, and the request shows that the client it names had itself
//     passed on somebody's request: ViaRelayed. Client and Unit stay as named,
//     so limits still tell the declared proxy's clients apart, but a tunnel
//     client in front of the declared proxy speaks from loopback or the Docker
//     gateway too, and such a request is inside no network either;
//   - a forwarding header from a peer nobody declared, or one from a declared
//     proxy that cannot be read for certain: ViaUnknown. Client is the peer,
//     for want of better, and such a request is inside no network. A tunnel
//     client on the host reaches a service from loopback or the Docker
//     gateway, so its visitors would else all count as local.
//
// A proxy that adds no header, and a plain TCP forward, cannot be seen here.
// Nor can one that sends X-Forwarded-For alone to a declared proxy that
// overwrites it.
const (
	// EnvTrustedProxies lists the declared proxies: addresses and networks,
	// separated by commas. Empty (the default) declares none.
	EnvTrustedProxies = "HTTP_TRUSTED_PROXIES"
	// EnvClientAddrHeader names one header that holds the client's address
	// and nothing else, such as CF-Connecting-IP, to read in place of
	// X-Forwarded-For. Name it only when the declared proxy sets it on every
	// request, over whatever the client sent. Empty (the default): the chain.
	EnvClientAddrHeader = "HTTP_CLIENT_ADDR_HEADER"
	// EnvClientIPv6Prefix is the length of the IPv6 network that counts as
	// one client: 1 to 128, 64 when empty.
	EnvClientIPv6Prefix = "HTTP_CLIENT_IPV6_PREFIX"

	// DefaultClientIPv6Prefix is the network one IPv6 subscriber gets at the
	// least, and picks every address of.
	DefaultClientIPv6Prefix = 64

	// A trusted network shorter than these is refused: 0.0.0.0/0 and ::/0
	// would let every client name its own address, and so would two halves
	// of either, or 2000::/3. 10.0.0.0/8 and fc00::/7, the largest private
	// networks there are, still fit. It is a guard against a slip, network by
	// network: a list of 256 /8s is the internet too, and is taken.
	minTrustedBits4 = 8
	minTrustedBits6 = 7

	// A chain longer than this is not read.
	maxForwardedHops  = 32
	maxForwardedBytes = 4 << 10

	hdrForwardedFor   = "x-forwarded-for"
	hdrForwardedProto = "x-forwarded-proto"
	hdrConnection     = "connection"
)

// Via says how a request came.
type Via string

const (
	// ViaDirect: no sign of a proxy.
	ViaDirect Via = "direct"
	// ViaTrusted: a declared proxy named the client.
	ViaTrusted Via = "trusted"
	// ViaUnknown: a proxy nobody declared, or a declared one whose word
	// cannot be read for certain.
	ViaUnknown Via = "unknown"
	// ViaRelayed: a declared proxy named the client, and that client was
	// itself a proxy nobody declared.
	ViaRelayed Via = "relayed"
)

// Proxies is whom a service believes about its clients. The zero value
// believes nobody and counts an IPv6 client by its /64.
type Proxies struct {
	nets   []netip.Prefix // unmapped and masked
	header string         // EnvClientAddrHeader, folded (foldName)
	v6bits int            // 0: DefaultClientIPv6Prefix
}

// UnknownProxyMessage is what a person is told whose sign-in was refused since
// it came through a proxy the host does not know.
const UnknownProxyMessage = "this page is reached through a proxy the host does not know: ask the operator to declare it"

// Addr is where a request came from.
type Addr struct {
	Peer   string // the connection's other end, without port or IPv4-mapped form
	Client string // the client: Peer unless Via is ViaTrusted or ViaRelayed
	Unit   string // what a limit counts: an IPv4 address, or an IPv6 network
	Via    Via

	client  netip.Addr // Client, not valid when it is no IP address
	isProxy bool       // Client is a declared proxy's own address
}

// ThroughUnknownProxy reports whether a proxy nobody declared handled the
// request, wherever it stood: such a request is never anonymous, signs nobody
// in, and is counted. Every caller that asks this asks here, and none compares
// Via.
func (a Addr) ThroughUnknownProxy() bool {
	return a.Via != ViaDirect && a.Via != ViaTrusted
}

// ProxyAlone reports whether only a declared proxy's own address stands for the
// client (see In).
func (a Addr) ProxyAlone() bool { return a.isProxy }

// In reports whether the client is inside one of nets. A request that came
// through an unknown proxy never is. Nor is one for which only a declared
// proxy's own address stands: a client can have a proxy drop the header it
// has just written, by naming it in Connection, and the bare request must not
// count as the proxy's neighbour.
func (a Addr) In(nets []netip.Prefix) bool {
	if a.ThroughUnknownProxy() || a.isProxy || !a.client.IsValid() {
		return false
	}
	return within(a.client, nets)
}

// ParseTrustedProxies reads a list of addresses and networks, separated by
// commas, spaces trimmed. An empty string is nobody. An empty element, a zone,
// and a network so wide that it trusts the internet are errors.
func ParseTrustedProxies(s string) (Proxies, error) {
	if strings.TrimSpace(s) == "" {
		return Proxies{}, nil
	}
	return TrustedProxies(strings.Split(s, ","))
}

// TrustedProxies is ParseTrustedProxies for a list that is already split.
func TrustedProxies(list []string) (Proxies, error) {
	var p Proxies
	for _, item := range list {
		n, err := parseTrusted(strings.TrimSpace(item))
		if err != nil {
			return Proxies{}, err
		}
		p.nets = append(p.nets, n)
	}
	return p, nil
}

func parseTrusted(s string) (netip.Prefix, error) {
	var n netip.Prefix
	if strings.Contains(s, "/") {
		var err error
		if n, err = netip.ParsePrefix(s); err != nil {
			return n, fmt.Errorf("%q is not a network: %w", s, err)
		}
	} else {
		a, ok := parseHop(s)
		if !ok {
			return n, fmt.Errorf("%q is neither an address nor a network", s)
		}
		n = netip.PrefixFrom(a, a.BitLen())
	}
	// Peers are compared unmapped, so a network of mapped addresses is the
	// IPv4 network it stands for, and is held to the same floor.
	if n.Addr().Is4In6() {
		if n.Bits() < 96 {
			return n, fmt.Errorf("%q: write an IPv4 network as IPv4", s)
		}
		n = netip.PrefixFrom(n.Addr().Unmap(), n.Bits()-96)
	}
	least := minTrustedBits6
	if n.Addr().Is4() {
		least = minTrustedBits4
	}
	if n.Bits() < least {
		return n, fmt.Errorf("%q trusts too much of the internet: want /%d or longer; name the proxies", s, least)
	}
	return n.Masked(), nil
}

// WithClientHeader is p reading the client from the header name, by the rule
// of EnvClientAddrHeader. X-Forwarded-For and Forwarded are refused, for they
// hold lists, and so are Connection and Host, which are about something else.
func (p Proxies) WithClientHeader(name string) (Proxies, error) {
	letters := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		alnum := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alnum && c != '-' {
			return p, fmt.Errorf("%q is not a header name (letters, digits and hyphens)", name)
		}
		letters = letters || alnum
	}
	if !letters {
		return p, fmt.Errorf("%q is not a header name", name)
	}
	folded := foldName(name)
	switch folded {
	case hdrForwardedFor:
		return p, fmt.Errorf("%q is read without being named; this is for a header with one address in it", name)
	case "forwarded", hdrConnection, "host":
		return p, fmt.Errorf("%q does not hold one address", name)
	}
	p.header = folded
	return p, nil
}

// WithIPv6Prefix is p counting an IPv6 client by its network of bits length.
func (p Proxies) WithIPv6Prefix(bits int) (Proxies, error) {
	if bits < 1 || bits > 128 {
		return p, fmt.Errorf("%d is not a prefix length from 1 to 128", bits)
	}
	p.v6bits = bits
	return p, nil
}

// Declared reports whether any proxy is declared.
func (p Proxies) Declared() bool { return len(p.nets) > 0 }

// ProxiesFromEnv reads the three settings. A value that cannot be used is an
// error that names its key, for the caller to refuse to start on: a default
// in its place would be a trust nobody chose.
func ProxiesFromEnv() (Proxies, error) {
	p, err := ParseTrustedProxies(os.Getenv(EnvTrustedProxies))
	if err != nil {
		return Proxies{}, fmt.Errorf("%s: %w", EnvTrustedProxies, err)
	}
	if v := strings.TrimSpace(os.Getenv(EnvClientAddrHeader)); v != "" {
		if p, err = p.WithClientHeader(v); err != nil {
			return Proxies{}, fmt.Errorf("%s: %w", EnvClientAddrHeader, err)
		}
	}
	if v := strings.TrimSpace(os.Getenv(EnvClientIPv6Prefix)); v != "" {
		bits, err := strconv.Atoi(v)
		if err != nil {
			err = errors.New("not a number")
		} else {
			p, err = p.WithIPv6Prefix(bits)
		}
		if err != nil {
			return Proxies{}, fmt.Errorf("%s=%q: %w", EnvClientIPv6Prefix, v, err)
		}
	}
	return p, nil
}

// ClientAddr is where r came from, as far as p believes it.
func ClientAddr(r *http.Request, p Proxies) Addr {
	peer, peerIP := peerOf(r)
	client, via := peerIP, ViaDirect
	declared := peerIP.IsValid() && within(peerIP, p.nets)
	if p.forwarded(r.Header) {
		via = ViaUnknown
		if declared {
			if c, ok := p.named(r.Header, peerIP); ok {
				client, via = c, ViaTrusted
				if p.relayed(r.Header, c) {
					via = ViaRelayed
				}
			}
		}
	}
	a := Addr{Peer: peer, Client: peer, Via: via, client: client, isProxy: declared && client == peerIP}
	if client != peerIP {
		a.Client = client.String()
	}
	a.Unit = p.unit(a.Client, client)
	return a
}

// peerOf is the other end of r's connection, as text and as an address. Text
// that is no address (a Unix socket's "@") stays as it is.
func peerOf(r *http.Request) (string, netip.Addr) {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host, netip.Addr{}
	}
	if ip.Is4In6() {
		ip = ip.Unmap()
		host = ip.String()
	}
	return host, ip.WithZone("")
}

// unit is what a limit counts text, whose address is ip, by.
func (p Proxies) unit(text string, ip netip.Addr) string {
	if !ip.Is6() {
		return text
	}
	bits := p.v6bits
	if bits == 0 {
		bits = DefaultClientIPv6Prefix
	}
	return netip.PrefixFrom(ip, bits).Masked().String()
}

// named is the client a declared proxy at peer names, and whether its word
// can be read for certain.
func (p Proxies) named(h http.Header, peer netip.Addr) (netip.Addr, bool) {
	if connectionNames(h, p.isForwardingName) {
		// The names in Connection are for this hop to drop. A forwarding
		// header among them was put there by someone who wants it gone.
		return netip.Addr{}, false
	}
	chain, sent, ok := linesOf(h, hdrForwardedFor)
	if !ok {
		return netip.Addr{}, false
	}
	var nearest netip.Addr
	if sent {
		if nearest, ok = p.walk(chain, peer); !ok {
			return netip.Addr{}, false
		}
	}
	if p.header == "" {
		return nearest, sent
	}
	lines, there, ok := linesOf(h, p.header)
	if !ok || !there || len(lines) != 1 {
		return netip.Addr{}, false
	}
	c, ok := parseHop(lines[0])
	if !ok || within(c, p.nets) {
		return netip.Addr{}, false
	}
	// A proxy that does not set the header passes on the one the client
	// sent. Where it also writes a chain, the two then disagree.
	if sent && c != nearest {
		return netip.Addr{}, false
	}
	return c, true
}

// walk reads a chain from its nearest hop outward. Each proxy appends the
// address it saw, so the first that is not a declared proxy is the client,
// and all to its left is the client's own writing. Several lines are one
// chain, in order. A chain of nothing but declared proxies is peer's own.
func (p Proxies) walk(lines []string, peer netip.Addr) (netip.Addr, bool) {
	size, hops := 0, 0
	for _, l := range lines {
		size += len(l)
		hops += 1 + strings.Count(l, ",")
	}
	if size > maxForwardedBytes || hops > maxForwardedHops {
		return netip.Addr{}, false
	}
	for i := len(lines) - 1; i >= 0; i-- {
		for rest, more := lines[i], true; more; {
			hop := rest
			if at := strings.LastIndexByte(rest, ','); at >= 0 {
				rest, hop = rest[:at], rest[at+1:]
			} else {
				more = false
			}
			ip, ok := parseHop(hop)
			if !ok {
				return netip.Addr{}, false
			}
			if !within(ip, p.nets) {
				return ip, true
			}
		}
	}
	return peer, true
}

// relayed reports whether h shows that client, whom a declared proxy named,
// had passed on somebody else's request: some header a proxy writes speaks of
// an address that is neither client's nor a declared proxy's, or of more
// proxies than the declared ones.
//
// The declared proxy writes such headers too, and those are no sign: nginx,
// HAProxy, Traefik and Caddy set X-Real-IP, X-Forwarded-Host, -Port, -Proto
// and -Server or add one entry to Via. What is left of a tunnel's is told
// apart by what it says. The one case with nothing to compare is a name with
// no address in it and one entry; it is taken for the declared proxy's own.
func (p Proxies) relayed(h http.Header, client netip.Addr) bool {
	known := func(s string) bool {
		ip, ok := parseHop(s)
		return ok && (ip == client || within(ip, p.nets))
	}
	declared := 1 // the peer, and each declared proxy in the chain
	for k, lines := range h {
		if foldName(k) != hdrForwardedFor {
			continue
		}
		for _, hop := range splitList(lines) {
			if !known(hop) {
				return true
			}
			if ip, _ := parseHop(hop); ip != client {
				declared++
			}
		}
	}
	mark, vouched := false, false
	for k, lines := range h {
		n := foldName(k)
		switch {
		case n == hdrForwardedFor:
		case n == "forwarded":
			for _, element := range splitList(lines) {
				if !known(forwardedFor(element)) {
					return true
				}
			}
		case hopLists[n]:
			if len(splitList(lines)) > declared {
				return true
			}
		case addressNames[n] || n == p.header || n == "cf-connecting-ip" || n == "cf-connecting-ipv6":
			for _, a := range splitList(lines) {
				if !known(a) {
					return true
				}
			}
			vouched = vouched || n == "cf-connecting-ip"
		case n == "cdn-loop" || strings.HasPrefix(n, "cf-"),
			strings.HasPrefix(n, "tailscale-") && !tailnet.Contains(client):
			mark = true
		}
	}
	// A tunnel's mark without an address. Its client program speaks from this
	// host or its neighbourhood; a client from elsewhere is the visitor, whom
	// the tunnel, declared here, named.
	return mark && !vouched && (client.IsLoopback() || client.IsPrivate() || client.IsLinkLocalUnicast())
}

// tailnet is the IPv6 network Tailscale gives its members, one for every
// tailnet. It lies in fc00::/7, and a member is a visitor of its proxy.
var tailnet = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

// splitList is the elements of a header's lines, separated by commas.
func splitList(lines []string) []string {
	return strings.Split(strings.Join(lines, ","), ",")
}

// forwardedFor is the address of the for parameter of an element of an RFC
// 7239 Forwarded header, without port and brackets, or "" when it names none.
// It is only compared: the header is never read for the client.
func forwardedFor(element string) string {
	for _, pair := range strings.Split(element, ";") {
		name, value, _ := strings.Cut(pair, "=")
		if !strings.EqualFold(strings.TrimSpace(name), "for") {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"`)
		if ap, err := netip.ParseAddrPort(value); err == nil {
			return ap.Addr().String()
		}
		return strings.Trim(value, "[]")
	}
	return ""
}

// hopLists are the headers to which a proxy adds one entry, or which it
// overwrites with one.
var hopLists = map[string]bool{
	"via": true, "x-forwarded-host": true, "x-forwarded-port": true, hdrForwardedProto: true,
	"x-forwarded-protocol": true, "x-forwarded-scheme": true, "x-forwarded-server": true,
}

// addressNames are the headers in which a proxy writes the address it speaks
// for, beside X-Forwarded-For and Forwarded.
var addressNames = map[string]bool{
	"x-real-ip": true, "x-client-ip": true, "x-cluster-client-ip": true, "true-client-ip": true,
	"fly-client-ip": true, "fastly-client-ip": true, "x-azure-clientip": true, "x-azure-socketip": true,
	"x-appengine-user-ip": true, "x-envoy-external-address": true, "x-original-forwarded-for": true,
	"x-originating-ip": true, "x-remote-ip": true, "x-remote-addr": true, "x-remote-address": true, "client-ip": true,
	"x-proxyuser-ip": true, "proxy-client-ip": true, "wl-proxy-client-ip": true, "x-vercel-forwarded-for": true,
	"x-nf-client-connection-ip": true, "do-connecting-ip": true, "incap-client-ip": true, "x-sucuri-clientip": true,
	"ali-cdn-real-ip": true, "x-ms-client-ip": true, "x-forwarded": true, "x-forwarded-client-ip": true,
	"x-forwarded-for-original": true, "x-forwarded-for-ip": true,
}

// ForwardedProto is the scheme a declared proxy says the client used, http or
// https, or "" when there is no such word: the peer is not declared, or the
// nearest entry is not one of the two. Several header lines are one list, and
// as in walk only the nearest entry is the proxy's own.
func ForwardedProto(r *http.Request, p Proxies) string {
	_, peer := peerOf(r)
	if !peer.IsValid() || !within(peer, p.nets) {
		return ""
	}
	lines, sent, ok := linesOf(r.Header, hdrForwardedProto)
	if !sent || !ok {
		return ""
	}
	last := lines[len(lines)-1]
	nearest := strings.ToLower(strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:]))
	if nearest == "http" || nearest == "https" {
		return nearest
	}
	return ""
}

// parseHop reads one address, unmapped. A port or a zone makes it none.
func parseHop(s string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.Trim(s, " \t"))
	if err != nil || ip.Zone() != "" {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

func within(ip netip.Addr, nets []netip.Prefix) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// linesOf is the values of the header whose name, folded, is name. The server
// makes names canonical, but a map may hold one name in two spellings, and
// then there is no order between their lines: ok is false.
func linesOf(h http.Header, name string) (lines []string, sent, ok bool) {
	for k, v := range h {
		if len(v) == 0 || !strings.EqualFold(k, name) {
			continue
		}
		if sent {
			return nil, true, false
		}
		lines, sent = v, true
	}
	return lines, sent, true
}

// forwarded reports whether h shows that a proxy handled the request: a
// header only proxies write is there, with any value or none, or is named in
// Connection.
func (p Proxies) forwarded(h http.Header) bool {
	for k := range h {
		if p.isForwardingName(k) {
			return true
		}
	}
	return connectionNames(h, p.isForwardingName)
}

// connectionNames reports whether a header that is names is listed in h's
// Connection.
func connectionNames(h http.Header, is func(string) bool) bool {
	for k, lines := range h {
		if !strings.EqualFold(k, hdrConnection) {
			continue
		}
		for _, l := range lines {
			for l != "" {
				var name string
				name, l, _ = strings.Cut(l, ",")
				if is(strings.Trim(name, " \t")) {
					return true
				}
			}
		}
	}
	return false
}

// isForwardingName reports whether name is a header by which a proxy says
// that it is one or whom it speaks for. The list is long on purpose: a name
// too many costs a client that sends it on a direct request, a name too few
// makes the visitors of some tunnel local.
func (p Proxies) isForwardingName(name string) bool {
	n := foldName(name)
	if n == "forwarded" || n == "via" || n == "cdn-loop" || addressNames[n] {
		return true
	}
	return strings.HasPrefix(n, "x-forwarded") || strings.HasPrefix(n, "cf-") ||
		strings.HasPrefix(n, "tailscale-") || p.header != "" && n == p.header
}

// foldName is a header name in lower case with underscores as hyphens, which
// many servers take for the same name.
func foldName(s string) string {
	return strings.ReplaceAll(strings.ToLower(s), "_", "-")
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package privacy

import (
	"net/netip"
	"strings"
)

// maxIPv6Text is the longest text form of an IPv6 address without a zone:
// six full groups and a dotted IPv4 address.
const maxIPv6Text = 45

// redactAddresses replaces every MAC and IP address in s. It reads from the
// left and takes the longest address that starts at a place, so an address
// with an IPv4 address inside, a zone, brackets or a port around it goes as
// a whole. When in doubt it removes: a time or a version may go too.
func redactAddresses(s string, tg *tagger) string {
	var sb strings.Builder
	done := 0
	for i := 0; i < len(s); {
		kind, value, end := addressAt(s, i)
		if end == 0 {
			i++
			continue
		}
		sb.WriteString(s[done:i])
		sb.WriteString(tg.tag(kind, value))
		i, done = end, end
	}
	sb.WriteString(s[done:])
	return sb.String()
}

// addressAt reads an address that starts at s[i]: its kind, a value that is
// the same for every spelling of it, and where it ends (0: none starts here).
func addressAt(s string, i int) (kind, value string, end int) {
	if !isHex(s[i]) && s[i] != ':' {
		return "", "", 0
	}
	if value, end = macAt(s, i); end > 0 {
		return "mac", value, end
	}
	if a, e := ipv6At(s, i); e > 0 {
		if a.Is4In6() {
			return "ipv4", a.Unmap().String(), e
		}
		return "ipv6", a.String(), e
	}
	// A MAC with a port or other text behind another colon.
	if e, n := hexGroups(s, i, ':', 1, 2); n >= 6 {
		return "mac", macValue(s[i:e], ':'), e
	}
	if a, e := ipv4At(s, i); e > 0 {
		return "ipv4", a.String(), e
	}
	return "", "", 0
}

// macAt reads a hardware address of six or more octets: 02:00:.., 2:0:..,
// 02-00-.., 02.00.., 0200.0000.0001, 0200-0000-0001, 020000-000001, and the
// interface name made from one (enx020000000001).
func macAt(s string, i int) (string, int) {
	if i > 0 && isHex(s[i-1]) {
		return "", 0
	}
	if e := i + 15; e <= len(s) && strings.EqualFold(s[i:i+3], "enx") && allHex(s[i+3:e]) && !hexAt(s, e) {
		return strings.ToLower(s[i+3 : e]), e
	}
	// Eight groups are an IPv6 address as well; ipv6At takes those.
	if e, n := hexGroups(s, i, ':', 1, 2); n >= 6 && n != 8 && !goesOn(s, e, ':') {
		return macValue(s[i:e], ':'), e
	}
	for _, sep := range []byte{'-', '.'} {
		if e, n := hexGroups(s, i, sep, 2, 2); n >= 6 {
			return macValue(s[i:e], sep), e
		}
		if i > 0 && s[i-1] == sep { // a piece of something longer, as in a UUID
			continue
		}
		if e, n := hexGroups(s, i, sep, 4, 4); n == 3 && !goesOn(s, e, sep) {
			return macValue(s[i:e], sep), e
		}
	}
	if e, n := hexGroups(s, i, '-', 6, 6); n == 2 && !goesOn(s, e, '-') && (i == 0 || s[i-1] != '-') {
		return macValue(s[i:e], '-'), e
	}
	return "", 0
}

// ipv6At reads the longest IPv6 address at s[i], with its zone. The zone is
// not in the value: it names an interface, and may hold a MAC.
func ipv6At(s string, i int) (netip.Addr, int) {
	end, colons := i, 0
	for end < len(s) && end-i < maxIPv6Text && (isHex(s[end]) || s[end] == ':' || s[end] == '.') {
		if s[end] == ':' {
			colons++
		}
		end++
	}
	if colons < 2 {
		return netip.Addr{}, 0
	}
	for ; end >= i+2; end-- {
		a, err := netip.ParseAddr(s[i:end])
		if err != nil || !a.Is6() {
			continue
		}
		if end == i+2 && end < len(s) && s[end] == ':' { // ":::1" is ":" and "::1"
			return netip.Addr{}, 0
		}
		if end < len(s) && s[end] == '%' {
			z := end + 1
			for z < len(s) && isZone(s[z]) {
				z++
			}
			for z > end+1 && s[z-1] == '.' { // the end of a sentence
				z--
			}
			if z > end+1 {
				end = z
			}
		}
		return a, end
	}
	return netip.Addr{}, 0
}

// ipv4At reads a dotted IPv4 address at s[i], wherever text or an escape stands
// before it, but not a version (v1.2.3.4) or the end of a longer number.
func ipv4At(s string, i int) (netip.Addr, int) {
	var octets [4]byte
	j := i
	for g := range octets {
		k, n := j, 0
		for ; k < len(s) && isDigit(s[k]) && k-j <= 3; k++ {
			n = n*10 + int(s[k]-'0')
		}
		if k == j || k-j > 3 || n > 255 || k-j > 1 && s[j] == '0' {
			return netip.Addr{}, 0
		}
		octets[g] = byte(n)
		if g == 3 {
			j = k
		} else if k == len(s) || s[k] != '.' {
			return netip.Addr{}, 0
		} else {
			j = k + 1
		}
	}
	if !ipv4Starts(s, i) {
		return netip.Addr{}, 0
	}
	return netip.AddrFrom4(octets), j
}

// ipv4Starts reports whether an address may start at s[i]. Digits in front of
// it are the end of a name (eth0192.0.2.17) when a letter stands before them.
func ipv4Starts(s string, i int) bool {
	if escapeEnds(s, i) {
		return true
	}
	j := i
	for j > 0 && isDigit(s[j-1]) {
		j--
	}
	if j == 0 || !isAlnum(s[j-1]) {
		return j == i
	}
	switch s[j-1] {
	case 'v', 'V': // a version, when the v is a word of its own
		return j > 1 && isAlnum(s[j-2]) && !escapeEnds(s, j-1)
	case 'u', 'x': // these digits belong to an escape: the address starts behind it
		return j == i || j < 2 || s[j-2] != '\\'
	}
	return true
}

// escapeEnds reports whether s[:i] ends in an escape as logs, JSON and URLs
// write it: \n and its like, \x3c, \u003c, %3A. Its last byte is no part of the
// word that follows.
func escapeEnds(s string, i int) bool {
	return i >= 2 && s[i-2] == '\\' && strings.IndexByte("abfnrtv0", s[i-1]) >= 0 ||
		i >= 3 && s[i-3] == '%' && allHex(s[i-2:i]) ||
		i >= 4 && s[i-4:i-2] == `\x` && allHex(s[i-2:i]) ||
		i >= 6 && s[i-6:i-4] == `\u` && allHex(s[i-4:i])
}

// hexGroups reads groups of lo to hi hex digits with sep between them, and
// returns the end of the last whole group and how many there are.
func hexGroups(s string, i int, sep byte, lo, hi int) (end, n int) {
	for {
		j := i
		for j < len(s) && j-i <= hi && isHex(s[j]) {
			j++
		}
		if j-i < lo || j-i > hi {
			return end, n
		}
		end, n = j, n+1
		if j == len(s) || s[j] != sep {
			return end, n
		}
		i = j + 1
	}
}

// goesOn reports whether another group, or a second sep, follows s[:end].
func goesOn(s string, end int, sep byte) bool {
	return end+1 < len(s) && s[end] == sep && (isHex(s[end+1]) || s[end+1] == ':')
}

// macValue is the address as plain hex, so one device has one placeholder.
func macValue(m string, sep byte) string {
	groups := strings.Split(strings.ToLower(m), string(sep))
	for i, g := range groups {
		if len(g) == 1 {
			groups[i] = "0" + g
		}
	}
	return strings.Join(groups, "")
}

func hexAt(s string, i int) bool { return i < len(s) && isHex(s[i]) }

func allHex(s string) bool {
	for i := range len(s) {
		if !isHex(s[i]) {
			return false
		}
	}
	return true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHex(c byte) bool { return isDigit(c) || c|0x20 >= 'a' && c|0x20 <= 'f' }

func isAlnum(c byte) bool { return isDigit(c) || c|0x20 >= 'a' && c|0x20 <= 'z' }

// isZone reports a byte of an interface name; % because a URL writes %25.
func isZone(c byte) bool {
	return isAlnum(c) || c == '_' || c == '-' || c == '.' || c == '%' || c == '@'
}

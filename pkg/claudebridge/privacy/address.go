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

// ipv4At reads a dotted IPv4 address at s[i] that is not the tail of a word
// (v1.2.3.4) or of a longer number.
func ipv4At(s string, i int) (netip.Addr, int) {
	if i > 0 && isAlnum(s[i-1]) {
		return netip.Addr{}, 0
	}
	end, dots := i, 0
	for end < len(s) && (isDigit(s[end]) || s[end] == '.' && dots < 3) {
		if s[end] == '.' {
			dots++
		}
		end++
	}
	if dots != 3 {
		return netip.Addr{}, 0
	}
	a, err := netip.ParseAddr(s[i:end])
	if err != nil {
		return netip.Addr{}, 0
	}
	return a, end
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

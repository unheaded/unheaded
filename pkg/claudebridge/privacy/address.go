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

// work counts the hex groups and escapes that were read, for the test that
// holds the cost of a long line in proportion to its length.
type work struct{ steps int }

// span is an address in a text: s[start:end].
type span struct {
	start, end  int
	kind, value string
}

// redactAddresses replaces every MAC and IP address in s. It reads from the
// left and takes the longest address that starts at a place, so an address
// with an IPv4 address inside, a zone, brackets or a port around it goes as
// a whole. When in doubt it removes: a time or a version may go too.
func redactAddresses(s string, tg *tagger) string { return new(work).redact(s, tg) }

func (w *work) redact(s string, tg *tagger) string {
	var sb strings.Builder
	done := 0
	for _, a := range w.addresses(s) {
		sb.WriteString(s[done:a.start])
		sb.WriteString(tg.tag(a.kind, a.value))
		done = a.end
	}
	sb.WriteString(s[done:])
	return sb.String()
}

// addresses finds the addresses in s as it is written and as it reads with its
// escapes taken (view). Both count: in "50%10.0.0.1" the %10 is no escape.
// Where the two overlap, all of it is one address, with the value the view has.
func (w *work) addresses(s string) []span {
	written := w.scan(s)
	v, ok := w.unescape(s)
	if !ok {
		return written
	}
	read := w.scan(v.text)
	for i := range read {
		read[i].start, read[i].end = v.at[read[i].start], v.at[read[i].end]
	}
	var all []span
	for len(written) > 0 || len(read) > 0 {
		var next span
		fromView := len(written) == 0 || len(read) > 0 && read[0].start <= written[0].start
		if fromView {
			next, read = read[0], read[1:]
		} else {
			next, written = written[0], written[1:]
		}
		if n := len(all); n > 0 && next.start < all[n-1].end {
			next.start, next.end = all[n-1].start, max(all[n-1].end, next.end)
			if !fromView {
				next.kind, next.value = all[n-1].kind, all[n-1].value
			}
			all[n-1] = next
			continue
		}
		all = append(all, next)
	}
	return all
}

// scan finds the addresses in s, from the left, each as long as it can be.
func (w *work) scan(s string) (found []span) {
	for i := 0; i < len(s); {
		kind, value, end := w.addressAt(s, i)
		if end == 0 {
			i++
			continue
		}
		found = append(found, span{i, end, kind, value})
		i = end
	}
	return found
}

// addressAt reads an address that starts at s[i]: its kind, a value that is
// the same for every spelling of it, and where it ends (0: none starts here).
func (w *work) addressAt(s string, i int) (kind, value string, end int) {
	if value, end = ifaceMACAt(s, i); end > 0 {
		return "mac", value, end
	}
	if !isHex(s[i]) && s[i] != ':' {
		return "", "", 0
	}
	if value, end = w.macAt(s, i); end > 0 {
		return "mac", value, end
	}
	if a, e := ipv6At(s, i); e > 0 {
		if a.Is4In6() {
			return "ipv4", a.Unmap().String(), e
		}
		return "ipv6", a.String(), e
	}
	// A MAC with a port or other text behind another colon.
	if e, n := w.hexGroups(s, i, ':', 1, 2, 6); n == 6 {
		e, _ = w.hexGroups(s, i, ':', 1, 2, len(s))
		return "mac", macValue(s[i:e], ':'), e
	} else if e = gluedEnd(s, e, ':', 2); n == 5 && e > 0 {
		return "mac", macValue(s[i:e], ':'), e
	}
	for _, sep := range []byte{'.', '-', '_'} {
		if a, e := ipv4At(s, i, sep); e > 0 {
			return "ipv4", a.String(), e
		}
	}
	return "", "", 0
}

// ifaceMACAt reads the interface name udev makes from a MAC: enx020000000001.
func ifaceMACAt(s string, i int) (string, int) {
	e := i + 15
	if e > len(s) || s[i+2]|0x20 != 'x' || !allHex(s[i+3:e]) || hexAt(s, e) {
		return "", 0
	}
	switch strings.ToLower(s[i : i+2]) {
	case "en", "wl", "ww", "sl", "ib":
		return strings.ToLower(s[i+3 : e]), e
	}
	return "", 0
}

// macAt reads a hardware address of six or more octets: 02:00:.., 2:0:..,
// 02-00-.., 02.00.., 02_00_.., 0200.0000.0001, 0200-0000-0001 and
// 020000-000001.
func (w *work) macAt(s string, i int) (string, int) {
	// Eight groups are an IPv6 address as well; ipv6At takes those. After a hex
	// digit the earlier start was the better one, and addressAt has the rest.
	if i == 0 || !isHex(s[i-1]) {
		e, n := w.hexGroups(s, i, ':', 1, 2, 9)
		if n == 9 { // longer than any address: it goes as a whole, read once
			e, _ = w.hexGroups(s, i, ':', 1, 2, len(s))
			return macValue(s[i:e], ':'), e
		}
		if (n == 6 || n == 7) && !goesOn(s, e, ':') {
			return macValue(s[i:e], ':'), e
		}
	}
	for _, sep := range []byte{'-', '.', '_'} {
		e, n := w.hexGroups(s, i, sep, 2, 2, 6)
		if n == 5 {
			if e = gluedEnd(s, e, sep, 2); e == 0 {
				continue
			}
		}
		if n >= 5 && nameEnds(s, i, false) {
			if n == 6 {
				e, _ = w.hexGroups(s, i, sep, 2, 2, len(s))
			}
			return macValue(s[i:e], sep), e
		}
	}
	if i > 0 && (s[i-1] == '-' || s[i-1] == '.') { // a piece of something longer, as in a UUID
		return "", 0
	}
	e, n := w.hexGroups(s, i, '.', 4, 4, 4)
	if n == 2 {
		if e = gluedEnd(s, e, '.', 4); e > 0 {
			n = 3
		}
	}
	if n == 3 && !goesOn(s, e, '.') && nameEnds(s, i, false) {
		return macValue(s[i:e], '.'), e
	}
	if e, n := w.hexGroups(s, i, '-', 4, 4, 4); n == 3 && !goesOn(s, e, '-') && nameEnds(s, i, true) {
		return macValue(s[i:e], '-'), e
	}
	if e, n := w.hexGroups(s, i, '-', 6, 6, 3); n == 2 && !goesOn(s, e, '-') && nameEnds(s, i, true) {
		return macValue(s[i:e], '-'), e
	}
	return "", 0
}

// nameEnds reports whether a MAC may start at s[i]: not after a hex digit,
// unless that ends an escape or a name (mac02-00-..). A name has a letter;
// with strict, one that is no hex digit, so that no UUID is taken for one.
func nameEnds(s string, i int, strict bool) bool {
	if i == 0 || !isHex(s[i-1]) || escapeEnds(s, i) {
		return true
	}
	for j := i; j > 0 && isAlnum(s[j-1]); j-- {
		if !isDigit(s[j-1]) && !(strict && isHex(s[j-1])) {
			return true
		}
	}
	return false
}

// gluedEnd is the end of a last group of size hex digits behind s[end] that a
// word follows without a space (..-cd-01dropped), or 0.
func gluedEnd(s string, end int, sep byte, size int) int {
	e := end + 1 + size
	if e < len(s) && s[end] == sep && allHex(s[end+1:e]) && isHex(s[e]) && !isDigit(s[e]) {
		return e
	}
	return 0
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
		if !strings.Contains(s[i:end], ".") {
			// The IPv4 address inside has leading zeros, which netip refuses.
			if e, n := octetsBehind(s, end, '.', 3); n == 3 {
				end = e
			}
		} else {
			for end < len(s) && isDigit(s[end]) {
				end++
			}
		}
		// An escape is no zone; %25eth0 is one in the view.
		if end < len(s) && s[end] == '%' && !escapeEnds(s, min(end+3, len(s))) {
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

// ipv4At reads an IPv4 address at s[i], dotted or with the sep of a host name
// (ip-192-0-2-17), wherever text or an escape stands before it, but not a
// version (v1.2.3.4) or the end of a longer number. More octets behind it go
// with it: which four of 1.192.0.2.17 are the address is not known.
func ipv4At(s string, i int, sep byte) (netip.Addr, int) {
	first, j := octetAt(s, i)
	if j == 0 {
		return netip.Addr{}, 0
	}
	octets := [4]byte{first}
	for g := 1; g < 4; g++ {
		if j >= len(s) || s[j] != sep {
			return netip.Addr{}, 0
		}
		if octets[g], j = octetAt(s, j+1); j == 0 {
			return netip.Addr{}, 0
		}
	}
	if !ipv4Starts(s, i) || sep != '.' && numberBefore(s, i, sep) {
		return netip.Addr{}, 0
	}
	end, more := octetsBehind(s, j, sep, len(s))
	if sep != '.' && more > 0 && i > 0 && isAlnum(s[i-1]) && !escapeEnds(s, i) {
		return netip.Addr{}, 0 // the 2 of ec2-192-0-2-17: the address starts behind it
	}
	return netip.AddrFrom4(octets), end
}

// octetAt reads a decimal octet of one to three digits, leading zeros included,
// and returns where it ends (0: there is none).
func octetAt(s string, i int) (byte, int) {
	k, n := i, 0
	for ; k < len(s) && isDigit(s[k]) && k-i <= 3; k++ {
		n = n*10 + int(s[k]-'0')
	}
	if k == i || k-i > 3 || n > 255 {
		return 0, 0
	}
	return byte(n), k
}

// octetsBehind reads up to most octets behind s[:end], each after a sep, and
// returns where the last one ends and how many there are.
func octetsBehind(s string, end int, sep byte, most int) (int, int) {
	n := 0
	for n < most && end < len(s) && s[end] == sep {
		_, e := octetAt(s, end+1)
		if e == 0 {
			break
		}
		end, n = e, n+1
	}
	return end, n
}

// numberBefore reports whether a group of digits alone and a sep stand before
// s[i], as in a date and time (2026-12-28-10-20-30).
func numberBefore(s string, i int, sep byte) bool {
	if i == 0 || s[i-1] != sep {
		return false
	}
	j := i - 1
	for j > 0 && isDigit(s[j-1]) {
		j--
	}
	return j < i-1 && (j == 0 || !isAlnum(s[j-1]))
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
// returns the end of the last whole group and how many there are, most at most.
func (w *work) hexGroups(s string, i int, sep byte, lo, hi, most int) (end, n int) {
	for {
		w.steps++
		j := i
		for j < len(s) && j-i <= hi && isHex(s[j]) {
			j++
		}
		if j-i < lo || j-i > hi {
			return end, n
		}
		end, n = j, n+1
		if n == most || j == len(s) || s[j] != sep {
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

// isZone reports a byte of an interface name.
func isZone(c byte) bool {
	return isAlnum(c) || c == '_' || c == '-' || c == '.' || c == '@'
}

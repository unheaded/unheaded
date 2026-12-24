// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package markdown

import (
	"html"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// item is one inline node in a doubly linked list while emphasis and links
// are resolved (CommonMark's delimiter algorithm).
type item struct {
	n          *Node
	prev, next *item
}

type ilist struct{ head, tail *item }

func (l *ilist) push(n *Node) *item {
	it := &item{n: n, prev: l.tail}
	if l.tail != nil {
		l.tail.next = it
	} else {
		l.head = it
	}
	l.tail = it
	return it
}

func (l *ilist) remove(it *item) {
	if it.prev != nil {
		it.prev.next = it.next
	} else {
		l.head = it.next
	}
	if it.next != nil {
		it.next.prev = it.prev
	} else {
		l.tail = it.prev
	}
}

// delim is an emphasis run (* _ ~) or a bracket ([ or ![).
type delim struct {
	it                *item
	ch                byte
	count, orig       int
	canOpen, canClose bool
	image, active     bool
	prev              *delim
	prevBracket       *delim // for brackets: the bracket below this one
}

var (
	reEntity   = regexp.MustCompile(`^&(?:#[xX][0-9a-fA-F]{1,6}|#[0-9]{1,7}|[A-Za-z][A-Za-z0-9]{1,31});`)
	reAutoURI  = regexp.MustCompile(`^<([A-Za-z][A-Za-z0-9.+-]{1,31}:[^<>\x00-\x20]*)>`)
	reAutoMail = regexp.MustCompile(`^<([a-zA-Z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*)>`)
	reRawTag   = regexp.MustCompile(`^(?:<[A-Za-z][A-Za-z0-9-]*(?:\s+[A-Za-z_:][A-Za-z0-9_.:-]*(?:\s*=\s*(?:[^\s"'=<>` + "`" + `]+|'[^']*'|"[^"]*"))?)*\s*/?>|</[A-Za-z][A-Za-z0-9-]*\s*>|<!--(?:[^-]|-[^-])*?-->|<\?[\s\S]*?\?>|<![A-Za-z][^>]*>|<!\[CDATA\[[\s\S]*?\]\]>)`)
	reWWW      = regexp.MustCompile(`^(?:https?://|www\.)[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)+(?::\d+)?(?:[/?#][^\s<]*)?`)
	reMailDom  = regexp.MustCompile(`^[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)+`)
)

func isPunct(r rune) bool { return unicode.IsPunct(r) || unicode.IsSymbol(r) }

func isASCIIPunct(c byte) bool {
	return strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", c) >= 0
}

// unescapeText resolves backslash escapes and entities, as in a link
// destination, title or info string.
func unescapeText(s string) string {
	if !strings.ContainsAny(s, "\\&") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) && isASCIIPunct(s[i+1]) {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		if c == '&' {
			if m := reEntity.FindString(s[i:]); m != "" {
				if u := html.UnescapeString(m); u != m {
					b.WriteString(u)
					i += len(m) - 1
					continue
				}
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

func (p *parser) inlines(s string) []*Node {
	if p.collectOnly {
		return nil
	}
	ip := &iparser{p: p, s: s}
	if s != "" && (p.long(s) || p.over() || !ip.run()) {
		return []*Node{{Kind: Text, Literal: s}}
	}
	ip.processEmphasis(nil)
	var out []*Node
	for it := ip.list.head; it != nil; it = it.next {
		out = append(out, it.n)
	}
	return p.merge(out)
}

type iparser struct {
	p        *parser
	s        string
	pos      int
	list     ilist
	text     strings.Builder
	delims   *delim // emphasis and bracket stack (top)
	brackets *delim // the bracket stack alone (top), so ']' finds its opener at once
	// openLinks counts the active link openers on the stack.
	openLinks int
	// marks and opened count the emphasis runs and the brackets read, for
	// Limits.Marks.
	marks, opened int
}

func (ip *iparser) flush() {
	if ip.text.Len() > 0 {
		ip.list.push(&Node{Kind: Text, Literal: ip.text.String()})
		ip.text.Reset()
	}
}

// run reads the marks. It reports false when a limit stopped it.
func (ip *iparser) run() bool {
	s := ip.s
	for step := 1; ip.pos < len(s); step++ {
		if step%32 == 0 && ip.p.over() {
			return false
		}
		c := s[ip.pos]
		switch c {
		case '\\':
			if ip.pos+1 < len(s) && s[ip.pos+1] == '\n' {
				ip.flush()
				ip.list.push(&Node{Kind: HardBreak})
				ip.pos += 2
				ip.skipSpaces()
				continue
			}
			if ip.pos+1 < len(s) && isASCIIPunct(s[ip.pos+1]) {
				ip.text.WriteByte(s[ip.pos+1])
				ip.pos += 2
				continue
			}
			ip.text.WriteByte('\\')
			ip.pos++
		case '`':
			ip.codeSpan()
		case '<':
			ip.angle()
		case '&':
			if m := reEntity.FindString(s[ip.pos:]); m != "" {
				if u := html.UnescapeString(m); u != m {
					ip.text.WriteString(u)
					ip.pos += len(m)
					continue
				}
			}
			ip.text.WriteByte('&')
			ip.pos++
		case '\n':
			t := ip.text.String()
			hard := strings.HasSuffix(t, "  ")
			ip.text.Reset()
			ip.text.WriteString(strings.TrimRight(t, " "))
			ip.flush()
			if hard {
				ip.list.push(&Node{Kind: HardBreak})
			} else {
				ip.list.push(&Node{Kind: SoftBreak})
			}
			ip.pos++
			ip.skipSpaces()
		case '*', '_', '~':
			ip.delimRun(c)
		case '[':
			if !ip.mayOpen() {
				ip.text.WriteByte('[')
				ip.pos++
				continue
			}
			ip.flush()
			it := ip.list.push(&Node{Kind: Text, Literal: "["})
			ip.delims = &delim{it: it, ch: '[', active: true, prev: ip.delims, prevBracket: ip.brackets}
			ip.brackets = ip.delims
			ip.openLinks++
			ip.pos++
		case '!':
			if ip.pos+1 < len(s) && s[ip.pos+1] == '[' && ip.mayOpen() {
				ip.flush()
				it := ip.list.push(&Node{Kind: Text, Literal: "!["})
				ip.delims = &delim{it: it, ch: '[', image: true, active: true, prev: ip.delims, prevBracket: ip.brackets}
				ip.brackets = ip.delims
				ip.pos += 2
				continue
			}
			ip.text.WriteByte('!')
			ip.pos++
		case ']':
			ip.closeBracket()
		case '@':
			if !ip.bareMail() {
				ip.text.WriteByte('@')
				ip.pos++
			}
		default:
			if (c == 'h' || c == 'w') && ip.atWordStart() {
				if ip.bareURL() {
					continue
				}
			}
			r, size := utf8.DecodeRuneInString(s[ip.pos:])
			if r == utf8.RuneError && size == 1 {
				ip.text.WriteString("�")
			} else {
				ip.text.WriteString(s[ip.pos : ip.pos+size])
			}
			ip.pos += size
		}
	}
	ip.flush()
	return true
}

// mayOpen counts one more bracket, and reports whether it is to be read.
func (ip *iparser) mayOpen() bool {
	if ip.p.limited && ip.opened >= ip.p.lim.Marks {
		return false
	}
	ip.opened++
	return true
}

func (ip *iparser) skipSpaces() {
	for ip.pos < len(ip.s) && (ip.s[ip.pos] == ' ' || ip.s[ip.pos] == '\t') {
		ip.pos++
	}
}

func (ip *iparser) atWordStart() bool {
	if ip.pos == 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(ip.s[:ip.pos])
	return unicode.IsSpace(prev) || strings.ContainsRune("*_~(", prev)
}

// bareURL links a GitHub-style autolink literal (www., http://, https://).
func (ip *iparser) bareURL() bool {
	if ip.inLinkText() {
		return false
	}
	in := ip.p.window(ip.s, ip.pos)
	m := reWWW.FindString(in)
	if m == "" || len(m) == len(in) && ip.pos+len(in) < len(ip.s) {
		return false // none, or one that goes on past the window
	}
	// Trailing punctuation is not part of the link, nor an unbalanced ')'.
	for len(m) > 0 {
		last := m[len(m)-1]
		if strings.IndexByte("?!.,:*_~'\"", last) >= 0 {
			m = m[:len(m)-1]
			continue
		}
		if last == ')' && strings.Count(m, ")") > strings.Count(m, "(") {
			m = m[:len(m)-1]
			continue
		}
		if last == ';' {
			if i := strings.LastIndexByte(m, '&'); i >= 0 && reEntity.MatchString(m[i:]) {
				m = m[:i]
				continue
			}
		}
		break
	}
	host := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(m, "https://"), "http://"), "www.")
	if host == "" || strings.HasPrefix(m, "www.") && !strings.Contains(m[4:], ".") && false {
		return false
	}
	if strings.HasPrefix(m, "www.") && len(m) <= 4 {
		return false
	}
	ip.flush()
	dest := m
	if strings.HasPrefix(m, "www.") {
		dest = "http://" + m
	}
	ip.list.push(&Node{Kind: Link, Dest: dest, AutoLink: true, Children: []*Node{{Kind: Text, Literal: m}}})
	ip.pos += len(m)
	return true
}

// bareMail links a GitHub-style e-mail autolink literal: the local part
// already in the text buffer, the domain after the '@'.
func (ip *iparser) bareMail() bool {
	if ip.inLinkText() {
		return false
	}
	t := ip.text.String()
	k := len(t)
	for k > 0 && strings.IndexByte("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.+_-", t[k-1]) >= 0 {
		k--
	}
	local := t[k:]
	dom := reMailDom.FindString(ip.s[ip.pos+1:])
	for len(dom) > 0 && (dom[len(dom)-1] == '.') {
		dom = dom[:len(dom)-1]
	}
	if local == "" || dom == "" || !strings.Contains(dom, ".") || strings.HasSuffix(dom, "-") || strings.HasSuffix(dom, "_") {
		return false
	}
	ip.text.Reset()
	ip.text.WriteString(t[:k])
	ip.flush()
	addr := local + "@" + dom
	ip.list.push(&Node{Kind: Link, Dest: "mailto:" + addr, AutoLink: true, Children: []*Node{{Kind: Text, Literal: addr}}})
	ip.pos += 1 + len(dom)
	return true
}

func (ip *iparser) inLinkText() bool { return ip.openLinks > 0 }

func (ip *iparser) codeSpan() {
	s := ip.s
	n := 0
	for ip.pos+n < len(s) && s[ip.pos+n] == '`' {
		n++
	}
	open := s[ip.pos : ip.pos+n]
	for k := ip.pos + n; k < len(s); {
		j := strings.Index(s[k:], open)
		if j < 0 {
			break
		}
		j += k
		end := j + n
		if (end < len(s) && s[end] == '`') || (j > 0 && s[j-1] == '`') {
			k = end
			for k < len(s) && s[k] == '`' {
				k++
			}
			continue
		}
		body := strings.ReplaceAll(s[ip.pos+n:j], "\n", " ")
		if len(body) >= 2 && body[0] == ' ' && body[len(body)-1] == ' ' && strings.Trim(body, " ") != "" {
			body = body[1 : len(body)-1]
		}
		ip.flush()
		ip.list.push(&Node{Kind: CodeSpan, Literal: body})
		ip.pos = end
		return
	}
	ip.text.WriteString(open)
	ip.pos += n
}

func (ip *iparser) angle() {
	rest := ip.p.window(ip.s, ip.pos)
	if m := reAutoURI.FindStringSubmatch(rest); m != nil {
		ip.flush()
		ip.list.push(&Node{Kind: Link, Dest: m[1], AutoLink: true, Children: []*Node{{Kind: Text, Literal: m[1]}}})
		ip.pos += len(m[0])
		return
	}
	if m := reAutoMail.FindStringSubmatch(rest); m != nil {
		ip.flush()
		ip.list.push(&Node{Kind: Link, Dest: "mailto:" + m[1], AutoLink: true, Children: []*Node{{Kind: Text, Literal: m[1]}}})
		ip.pos += len(m[0])
		return
	}
	if m := reRawTag.FindString(rest); m != "" {
		ip.flush()
		ip.list.push(&Node{Kind: RawHTML, Literal: m})
		ip.pos += len(m)
		return
	}
	ip.text.WriteByte('<')
	ip.pos++
}

func (ip *iparser) delimRun(c byte) {
	s := ip.s
	start := ip.pos
	for ip.pos < len(s) && s[ip.pos] == c {
		ip.pos++
	}
	n := ip.pos - start
	before, after := ' ', ' '
	if start > 0 {
		before, _ = utf8.DecodeLastRuneInString(s[:start])
	}
	if ip.pos < len(s) {
		after, _ = utf8.DecodeRuneInString(s[ip.pos:])
	}
	leftFlank := !unicode.IsSpace(after) && (!isPunct(after) || unicode.IsSpace(before) || isPunct(before))
	rightFlank := !unicode.IsSpace(before) && (!isPunct(before) || unicode.IsSpace(after) || isPunct(after))
	canOpen, canClose := leftFlank, rightFlank
	if c == '_' {
		canOpen = leftFlank && (!rightFlank || isPunct(before))
		canClose = rightFlank && (!leftFlank || isPunct(after))
	}
	if ip.marks++; c == '~' && n > 2 || ip.p.limited && ip.marks > ip.p.lim.Marks {
		ip.text.WriteString(s[start:ip.pos])
		return
	}
	ip.flush()
	it := ip.list.push(&Node{Kind: Text, Literal: s[start:ip.pos]})
	ip.delims = &delim{it: it, ch: c, count: n, orig: n, canOpen: canOpen, canClose: canClose, prev: ip.delims}
}

// closeBracket handles ']': a link or image if an inline destination or a
// known reference follows, else a literal bracket.
func (ip *iparser) closeBracket() {
	ip.pos++
	opener := ip.brackets
	ip.flush()
	if opener == nil {
		ip.list.push(&Node{Kind: Text, Literal: "]"})
		return
	}
	if !opener.active {
		ip.removeDelim(opener)
		ip.list.push(&Node{Kind: Text, Literal: "]"})
		return
	}
	dest, title, ok := ip.linkTail()
	if !ok {
		// Reference forms: [text][label], [text][], [text].
		label := ""
		save := ip.pos
		if ip.pos < len(ip.s) && ip.s[ip.pos] == '[' {
			if end := strings.IndexByte(ip.s[ip.pos+1:], ']'); end >= 0 && end < 1000 {
				label = ip.s[ip.pos+1 : ip.pos+1+end]
				ip.pos += end + 2
			}
		}
		if label == "" {
			label = ip.textBetween(opener.it)
		}
		if r, found := ip.p.refs[normLabel(label)]; found && ip.p.expand(r) {
			dest, title, ok = r.dest, r.title, true
		} else {
			ip.pos = save
		}
	}
	if !ok {
		ip.removeDelim(opener)
		ip.list.push(&Node{Kind: Text, Literal: "]"})
		return
	}
	kind := Link
	if opener.image {
		kind = Image
	}
	node := &Node{Kind: kind, Dest: dest, Title: title}
	// The link's children are the items after the opener.
	ip.processEmphasis(opener)
	for it := opener.it.next; it != nil; {
		next := it.next
		node.Children = append(node.Children, it.n)
		ip.list.remove(it)
		it = next
	}
	node.Children = ip.p.merge(node.Children)
	opener.it.n = node
	ip.removeDelim(opener)
	if kind == Link {
		// No links inside links: earlier openers go inactive.
		for d := ip.brackets; d != nil && ip.openLinks > 0; d = d.prevBracket {
			if !d.image && d.active {
				d.active = false
				ip.openLinks--
			}
		}
	}
}

// textBetween is the text after from, as a reference label. A label is at
// most 999 characters, so the walk stops there: unmatched brackets stay
// linear.
func (ip *iparser) textBetween(from *item) string {
	var b strings.Builder
	for it := from.next; it != nil; it = it.next {
		b.WriteString(literalOf(it.n))
		if b.Len() > 999 {
			return ""
		}
	}
	return b.String()
}

func literalOf(n *Node) string {
	switch n.Kind {
	case Text, CodeSpan:
		return n.Literal
	case SoftBreak, HardBreak:
		return " "
	}
	var b strings.Builder
	for _, c := range n.Children {
		b.WriteString(literalOf(c))
	}
	return b.String()
}

// linkTail reads "(dest "title")" at the position after ']'.
func (ip *iparser) linkTail() (dest, title string, ok bool) {
	i := ip.pos
	s := ip.s[:i+len(ip.p.window(ip.s, i))]
	if i >= len(s) || s[i] != '(' {
		return "", "", false
	}
	i++
	i = skipWS(s, i)
	if i < len(s) && s[i] == '<' {
		j := i + 1
		for j < len(s) && s[j] != '>' && s[j] != '<' && s[j] != '\n' {
			if s[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(s) || s[j] != '>' {
			return "", "", false
		}
		dest = s[i+1 : j]
		i = j + 1
	} else {
		depth := 0
		j := i
		for j < len(s) {
			c := s[j]
			if c == '\\' && j+1 < len(s) && isASCIIPunct(s[j+1]) {
				j += 2
				continue
			}
			if c == '(' {
				depth++
				if depth > 32 {
					return "", "", false
				}
			} else if c == ')' {
				if depth == 0 {
					break
				}
				depth--
			} else if c <= ' ' {
				break
			}
			j++
		}
		dest = s[i:j]
		i = j
	}
	j := skipWS(s, i)
	if j < len(s) && j > i && (s[j] == '"' || s[j] == '\'' || s[j] == '(') {
		closer := s[j]
		if closer == '(' {
			closer = ')'
		}
		k := j + 1
		for k < len(s) && s[k] != closer {
			if s[k] == '\\' {
				k++
			}
			k++
		}
		if k >= len(s) {
			return "", "", false
		}
		title = unescapeText(s[j+1 : k])
		j = skipWS(s, k+1)
	}
	if j >= len(s) || s[j] != ')' {
		return "", "", false
	}
	ip.pos = j + 1
	return unescapeText(dest), title, true
}

func skipWS(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n') {
		i++
	}
	return i
}

func (ip *iparser) removeDelim(d *delim) {
	if d.ch == '[' {
		if !d.image && d.active {
			ip.openLinks--
		}
		if ip.brackets == d {
			ip.brackets = d.prevBracket
		}
	}
	if ip.delims == d {
		ip.delims = d.prev
		return
	}
	for x := ip.delims; x != nil; x = x.prev {
		if x.prev == d {
			x.prev = d.prev
			return
		}
	}
}

// processEmphasis resolves emphasis delimiters above bottom (CommonMark's
// "process emphasis"), plus GitHub's ~ and ~~ strikethrough.
func (ip *iparser) processEmphasis(bottom *delim) {
	// Collect the stack above bottom, oldest first.
	var ds []*delim
	for d := ip.delims; d != nil && d != bottom; d = d.prev {
		ds = append(ds, d)
	}
	for i, j := 0, len(ds)-1; i < j; i, j = i+1, j-1 {
		ds[i], ds[j] = ds[j], ds[i]
	}
	alive := map[*delim]bool{}
	for _, d := range ds {
		alive[d] = true
	}
	for ci := 0; ci < len(ds); ci++ {
		closer := ds[ci]
		if !alive[closer] || closer.ch == '[' || !closer.canClose {
			continue
		}
		for closer.count > 0 {
			var opener *delim
			oi := -1
			for k := ci - 1; k >= 0; k-- {
				o := ds[k]
				if !alive[o] || o.ch != closer.ch || !o.canOpen || o.count == 0 {
					continue
				}
				if o.ch == '~' {
					if o.count != closer.count {
						continue
					}
				} else if (o.canClose || closer.canOpen) && (o.orig+closer.orig)%3 == 0 && !(o.orig%3 == 0 && closer.orig%3 == 0) {
					continue
				}
				opener, oi = o, k
				break
			}
			if opener == nil {
				break
			}
			use := 1
			kind := Emphasis
			if closer.ch == '~' {
				use = closer.count
				kind = Strikethrough
			} else if opener.count >= 2 && closer.count >= 2 {
				use = 2
				kind = Strong
			}
			// Wrap the items between them.
			wrap := &Node{Kind: kind}
			for it := opener.it.next; it != nil && it != closer.it; {
				next := it.next
				wrap.Children = append(wrap.Children, it.n)
				ip.list.remove(it)
				it = next
			}
			wrap.Children = ip.p.merge(wrap.Children)
			opener.count -= use
			closer.count -= use
			opener.it.n.Literal = opener.it.n.Literal[:opener.count]
			closer.it.n.Literal = closer.it.n.Literal[:closer.count]
			wi := &item{n: wrap, prev: opener.it, next: opener.it.next}
			opener.it.next = wi
			if wi.next != nil {
				wi.next.prev = wi
			} else {
				ip.list.tail = wi
			}
			for k := oi + 1; k < ci; k++ {
				alive[ds[k]] = false
			}
			if opener.count == 0 {
				ip.list.remove(opener.it)
				alive[opener] = false
			}
			if closer.count == 0 {
				ip.list.remove(closer.it)
				alive[closer] = false
			}
		}
	}
	// Everything above bottom is resolved; the brackets below stay.
	var keep *delim
	for d := ip.delims; d != nil && d != bottom; d = d.prev {
		_ = d
	}
	keep = bottom
	ip.delims = keep
}

// merge is mergeText, with what is left counted.
func (p *parser) merge(ns []*Node) []*Node {
	out := mergeText(ns)
	p.nodes += len(out)
	return out
}

// mergeText joins adjacent text nodes (each run once, so long runs stay
// linear) and drops empty ones.
func mergeText(ns []*Node) []*Node {
	out := make([]*Node, 0, len(ns))
	for i := 0; i < len(ns); {
		if ns[i].Kind != Text {
			out = append(out, ns[i])
			i++
			continue
		}
		j := i
		var b strings.Builder
		for j < len(ns) && ns[j].Kind == Text {
			b.WriteString(ns[j].Literal)
			j++
		}
		if b.Len() > 0 {
			if j-i == 1 {
				out = append(out, ns[i])
			} else {
				out = append(out, &Node{Kind: Text, Literal: b.String()})
			}
		}
		i = j
	}
	return out
}

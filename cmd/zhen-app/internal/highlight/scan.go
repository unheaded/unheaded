// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package highlight

import (
	"strings"
	"unicode/utf8"
)

// language is one table for scan, or a function for a language whose lines
// say more than its words (lines.go).
type language struct {
	lines func(*painter)

	comments             []lineComment
	blockOpen, blockShut string
	nested               bool // a block comment holds others
	quotes               []quote
	// quoteAfter, if set, is what may stand before a string: elsewhere a
	// quote is an apostrophe.
	quoteAfter string
	// prefixes are words that belong to the string right after them (r"",
	// b''). One with an r in it is raw; with rawHashes, as Rust's are.
	prefixes  map[string]bool
	rawHashes bool

	words   map[string]class
	anyCase bool
	// starts and holds are what a word may begin with and hold past letters,
	// digits and "_". A word is looked up whole: /usr/bin/test is no "test".
	starts, holds string
	// defines: the word after one of these is a name of the class given.
	defines    map[string]class
	calls      bool // name( is a function
	macros     bool // name!( too
	directives bool // the first word of a statement is a keyword

	key       keyRule
	header    bool // [name] on a line of its own
	vars      bool // $name and ${name}
	varMarks  string
	backslash bool // outside a string, \ takes the next character with it

	// special colours what the table cannot say, and reports whether it did.
	special func(s *scanner, bol bool) bool
}

type lineComment struct {
	open  string
	where place
}

// place is where a comment mark or a key counts.
type place uint8

const (
	anywhere   place = iota
	afterSpace       // a comment: at the start of a word
	lineStart
	touching // a key: with the mark right after it, as in a shell's A=1
)

type quote struct {
	open, shut string
	escapes    bool // \ takes the next character with it
	multiline  bool
	vars       bool
}

// keyRule: a word or string with mark after it is a key.
type keyRule struct {
	mark  byte // 0: no keys
	class class
	where place
}

// scanner runs one table over text, the painter's text up to where the
// scanner is to stop.
//
// It is linear because every step either gives a class to all it has looked
// at, or looks no further than the white space or the word at hand.
type scanner struct {
	*painter
	lang *language
	text string
	bol  bool // only white space so far on this line
	stmt bool // only white space and comments so far in this statement
	// define is the class of the next word, from language.defines.
	define   class
	heredocs []heredoc
}

func (p *painter) scan(l *language, end int) {
	s := &scanner{painter: p, lang: l, text: p.src[:end], bol: true, stmt: true}
	for s.at < end {
		s.next()
	}
}

func (s *scanner) next() {
	i, l := s.at, s.lang
	if s.text[i] == '\n' {
		s.paint(i+1, plain)
		s.bol = true
		s.heredocBodies()
		return
	}
	if j := spaces(s.text, i); j > i {
		s.paint(j, plain)
		return
	}
	bol, stmt, define := s.bol, s.stmt, s.define
	s.bol, s.stmt, s.define = false, false, plain
	c := s.text[i]
	switch {
	case s.comment(bol):
		s.stmt = stmt
	case bol && l.header && c == '[' && s.headerLine():
	case l.special != nil && l.special(s, bol):
	case s.stringAt(i):
	case c == '$' && l.vars && s.variable():
	case c >= '0' && c <= '9':
		class := plain
		end, ok := number(s.text, i)
		if ok {
			class = num
		}
		s.paint(end, class)
	case isWord(c) || strings.IndexByte(l.starts, c) >= 0:
		s.word(bol, stmt, define)
	case c == '\\' && l.backslash:
		s.paint(afterRune(s.text, i+1), plain)
	default:
		s.stmt = l.directives && (c == ';' || c == '{' || c == '}')
		s.paint(i+1, plain)
	}
}

func (s *scanner) comment(bol bool) bool {
	i, l := s.at, s.lang
	for _, c := range l.comments {
		if c.where == lineStart && !bol || c.where == afterSpace && i > 0 && strings.IndexByte(" \t\r\n;(){}|&`", s.text[i-1]) < 0 {
			continue
		}
		if strings.HasPrefix(s.text[i:], c.open) {
			s.paint(lineEnd(s.text, i), comment)
			return true
		}
	}
	if l.blockOpen == "" || !strings.HasPrefix(s.text[i:], l.blockOpen) {
		return false
	}
	j := i + len(l.blockOpen)
	for depth := 1; depth > 0 && j < len(s.text); {
		switch {
		case strings.HasPrefix(s.text[j:], l.blockShut):
			depth--
			j += len(l.blockShut)
		case l.nested && strings.HasPrefix(s.text[j:], l.blockOpen):
			depth++
			j += len(l.blockOpen)
		default:
			j++
		}
	}
	s.paint(j, comment)
	return true
}

// headerLine is [section], and [[section]].
func (s *scanner) headerLine() bool {
	line := s.text[s.at:lineEnd(s.text, s.at)]
	n := strings.IndexByte(line, ']')
	if n < 0 || strings.IndexByte(line[:n], ',') >= 0 {
		return false
	}
	for n < len(line) && line[n] == ']' {
		n++
	}
	s.paint(s.at+n, keyword)
	return true
}

// stringAt paints the text from s.at, a prefix if any, and the string whose
// opening quote is at i.
func (s *scanner) stringAt(i int) bool {
	q := s.quoteAt(i)
	if q == nil {
		return false
	}
	end := q.end(s.text, i+len(q.open))
	class := str
	if l := s.lang; l.key.mark != 0 && l.key.where == anywhere && s.keyMark(end) {
		class = l.key.class
	}
	s.paintString(q, i+len(q.open), end, class)
	return true
}

func (s *scanner) quoteAt(i int) *quote {
	l := s.lang
	if l.quoteAfter != "" && i > 0 && strings.IndexByte(l.quoteAfter, s.text[i-1]) < 0 {
		return nil
	}
	for k := range l.quotes {
		if strings.HasPrefix(s.text[i:], l.quotes[k].open) {
			return &l.quotes[k]
		}
	}
	return nil
}

// end is where the string whose text starts at i ends: after its closing
// quote, or where the line or the text does.
func (q *quote) end(text string, i int) int {
	for i < len(text) {
		switch {
		case strings.HasPrefix(text[i:], q.shut):
			return i + len(q.shut)
		case text[i] == '\n' && !q.multiline:
			return i
		case text[i] == '\\' && q.escapes:
			i = escapeEnd(text, i)
		default:
			i++
		}
	}
	return i
}

// paintString gives a string its class, and the escapes and variables in it,
// from i on, theirs.
func (p *painter) paintString(q *quote, i, end int, class class) {
	for text := p.src[:end]; i < end; {
		j := i + 1
		switch {
		case text[i] == '\\' && q.escapes:
			j = escapeEnd(text, i)
			p.paint(i, class)
			p.paint(j, escape)
		case text[i] == '$' && q.vars:
			if v := variableEnd(text, i, shellMarks); v > i {
				j = v
				p.paint(i, class)
				p.paint(j, interpol)
			}
		}
		i = j
	}
	p.paint(end, class)
}

func (s *scanner) variable() bool {
	end := variableEnd(s.text, s.at, s.lang.varMarks)
	if end == s.at {
		return false
	}
	s.paint(end, variable)
	return true
}

// variableEnd is the end of the $name, ${name}, $1 or $? at i; i when there is
// none. Of ${name:-default} it is the end of the name. marks are the
// characters that are a name alone.
func variableEnd(text string, i int, marks string) int {
	j := i + 1
	brace := j < len(text) && text[j] == '{'
	if brace {
		j++
		if j < len(text) && (text[j] == '#' || text[j] == '!') {
			j++
		}
	}
	name := j
	for j < len(text) && isWord(text[j]) {
		j++
	}
	if j == name && j < len(text) && strings.IndexByte(marks, text[j]) >= 0 {
		j++
	}
	if j == name {
		return i
	}
	if brace && j < len(text) && text[j] == '}' {
		j++
	}
	return j
}

func (s *scanner) word(bol, stmt bool, define class) {
	i, l := s.at, s.lang
	j := i + 1
	for j < len(s.text) && (isWord(s.text[j]) || strings.IndexByte(l.holds, s.text[j]) >= 0) {
		j++
	}
	w := s.text[i:j]
	if l.prefixes[w] {
		if l.rawHashes && strings.Contains(w, "r") {
			if end := rawEnd(s.text, j); end > j {
				s.paint(end, str)
				return
			}
		} else if q := s.quoteAt(j); q != nil {
			if strings.ContainsAny(w, "rR") {
				// The backslash still keeps the quote after it.
				s.paint(q.end(s.text, j+len(q.open)), str)
				return
			}
			s.stringAt(j)
			return
		}
	}
	look := w
	if l.anyCase {
		look = strings.ToLower(w)
	}
	class := l.words[look]
	if class != keyword && class != wordOp && i > 0 && s.text[i-1] == '.' {
		class = plain // a member that has a builtin's name
	}
	switch {
	case l.key.mark != 0 && s.isKey(w, j, bol):
		class = l.key.class
	case l.directives && stmt:
		class = keyword
	case class == keyword:
	case define != plain:
		class = define
	case class != plain:
	case l.calls && j < len(s.text) && s.text[j] == '(':
		class = function
	case l.macros && j+1 < len(s.text) && s.text[j] == '!' && strings.IndexByte("([{", s.text[j+1]) >= 0:
		class = function
		j++
	}
	s.paint(j, class)
	s.define = l.defines[look]
}

func (s *scanner) isKey(w string, end int, bol bool) bool {
	switch s.lang.key.where {
	case touching:
		if end < len(s.text) && s.text[end] == '+' {
			end++
		}
		if end >= len(s.text) || s.text[end] != s.lang.key.mark {
			return false
		}
		for i := range len(w) {
			if w[i] < utf8.RuneSelf && !isWord(w[i]) {
				return false
			}
		}
		return true
	case lineStart:
		return bol && s.keyMark(end) && !continues(s.text, s.at)
	default:
		return s.keyMark(end)
	}
}

// keyMark reports whether the key's mark is the next thing after i.
func (s *scanner) keyMark(i int) bool {
	i = spaces(s.text, i)
	return i < len(s.text) && s.text[i] == s.lang.key.mark
}

// continues reports whether the line that i is the first word of goes on from
// one that ends in a backslash.
func continues(text string, i int) bool {
	for i > 0 && (text[i-1] == ' ' || text[i-1] == '\t') {
		i--
	}
	return i > 1 && text[i-1] == '\n' && text[i-2] == '\\'
}

// ── shapes ──────────────────────────────────────────────────────────────

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// isWord takes every byte of a character past ASCII, so that none is cut.
func isWord(c byte) bool { return isLetter(c) || isDigit(c) || c == '_' || c >= utf8.RuneSelf }

func isHex(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// spaces is the end of the white space at i, on its line.
func spaces(text string, i int) int {
	for i < len(text) && (text[i] == ' ' || text[i] == '\t' || text[i] == '\r') {
		i++
	}
	return i
}

func lineEnd(text string, i int) int {
	if n := strings.IndexByte(text[i:], '\n'); n >= 0 {
		return i + n
	}
	return len(text)
}

func afterRune(text string, i int) int {
	_, n := utf8.DecodeRuneInString(text[min(i, len(text)):])
	return min(i, len(text)) + n
}

// escapeEnd is the end of the escape whose backslash is at i.
func escapeEnd(text string, i int) int {
	j := afterRune(text, i+1)
	if j != i+2 {
		return j
	}
	digits := map[byte]int{'x': 2, 'u': 4, 'U': 8}[text[i+1]]
	if text[i+1] == 'u' && j < len(text) && text[j] == '{' {
		k := j + 1
		for k < len(text) && k < j+9 && (isHex(text[k]) || text[k] == '_') {
			k++
		}
		if k < len(text) && text[k] == '}' {
			return k + 1
		}
		return j
	}
	for ; digits > 0 && j < len(text) && isHex(text[j]); digits-- {
		j++
	}
	return j
}

// rawEnd is the end of a Rust raw string whose hashes or quote are at i, or i
// when it is none.
func rawEnd(text string, i int) int {
	j := i
	for j < len(text) && text[j] == '#' {
		j++
	}
	hashes := j - i
	if j == len(text) || text[j] != '"' {
		return i
	}
	for j++; j < len(text); {
		if text[j] != '"' {
			j++
			continue
		}
		n := 0
		for j++; n < hashes && j < len(text) && text[j] == '#'; n++ {
			j++
		}
		if n == hashes {
			return j
		}
	}
	return j
}

// number is the end of the run of letters, digits and dots at i, which starts
// with a digit, and whether all of it is a number: with a base, an exponent, a
// unit or a type's suffix. A commit's hash is not.
func number(text string, i int) (int, bool) {
	hex := i+1 < len(text) && text[i] == '0' && (text[i+1] == 'x' || text[i+1] == 'X')
	j := i
	for j < len(text) {
		c := text[j]
		sign := (c == '+' || c == '-') && (hex && text[j-1]|0x20 == 'p' || !hex && text[j-1]|0x20 == 'e' && isDigit(text[j-2]))
		if !isWord(c) && (c != '.' && !sign || j+1 == len(text) || !isDigit(text[j+1])) {
			break
		}
		j++
	}
	return j, isNumber(text[i:j])
}

func isNumber(run string) bool {
	digits, rest := isDigit, run
	if len(run) > 1 && run[0] == '0' {
		switch run[1] | 0x20 {
		case 'x':
			digits, rest = isHex, run[2:]
		case 'b', 'o':
			rest = run[2:]
		}
		if rest == "" || !digits(rest[0]) {
			return false
		}
	}
	n := 0
	for n < len(rest) && (digits(rest[n]) || rest[n] == '_' || rest[n] == '.') {
		n++
	}
	rest = rest[n:]
	return isSuffix(rest[exponentEnd(rest):])
}

// exponentEnd is the length of the exponent s starts with.
func exponentEnd(s string) int {
	if s == "" || s[0]|0x20 != 'e' && s[0]|0x20 != 'p' {
		return 0
	}
	first := 1
	if len(s) > 1 && (s[1] == '+' || s[1] == '-') {
		first++
	}
	end := first
	for end < len(s) && isDigit(s[end]) {
		end++
	}
	if end == first {
		return 0
	}
	return end
}

// isSuffix: nothing, a unit or a C suffix (at most five letters), or a type
// with its size, as Rust writes it.
func isSuffix(s string) bool {
	n := 0
	for n < len(s) && isLetter(s[n]) {
		n++
	}
	if n == len(s) {
		return n <= 5
	}
	size := s[n:]
	return n == 1 && strings.IndexByte("uif", s[0]) >= 0 && (size == "8" || size == "16" || size == "32" || size == "64" || size == "128")
}

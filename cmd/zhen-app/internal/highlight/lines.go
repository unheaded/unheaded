// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package highlight

import "strings"

// ── what a table cannot say ─────────────────────────────────────────────

// cSpecial is a preprocessor line's name, and the file an include names.
func cSpecial(s *scanner, bol bool) bool {
	i := s.at
	if !bol || s.text[i] != '#' {
		return false
	}
	j := spaces(s.text, i+1)
	name := j
	for j < len(s.text) && isLetter(s.text[j]) {
		j++
	}
	s.paint(j, preproc)
	if s.text[name:j] != "include" {
		return true
	}
	j = spaces(s.text, j)
	line := s.text[j:lineEnd(s.text, j)]
	if shut := strings.IndexByte(line, '>'); shut > 0 && line[0] == '<' {
		s.paint(j, plain)
		s.paint(j+shut+1, str)
	}
	return true
}

// pythonSpecial is a decorator.
func pythonSpecial(s *scanner, bol bool) bool {
	j := s.at + 1
	if !bol || s.text[s.at] != '@' {
		return false
	}
	for j < len(s.text) && (isWord(s.text[j]) || s.text[j] == '.') {
		j++
	}
	s.paint(j, decorator)
	return true
}

// rustSpecial is an attribute's name, a character, or a lifetime.
func rustSpecial(s *scanner, _ bool) bool {
	i, text := s.at, s.text
	switch text[i] {
	case '#':
		j := i + 1
		if j < len(text) && text[j] == '!' {
			j++
		}
		if j == len(text) || text[j] != '[' {
			return false
		}
		for j++; j < len(text) && (isWord(text[j]) || text[j] == ':'); {
			j++
		}
		s.paint(j, preproc)
		return true
	case '\'':
		j := i + 1
		if j == len(text) || text[j] == '\n' {
			return false
		}
		if text[j] == '\\' {
			end := escapeEnd(text, j)
			if end == len(text) || text[end] != '\'' {
				return false
			}
			s.paint(j, str)
			s.paint(end, escape)
			s.paint(end+1, str)
			return true
		}
		if end := afterRune(text, j); end < len(text) && text[end] == '\'' && text[j] != '\'' {
			s.paint(end+1, str)
			return true
		}
		for j < len(text) && isWord(text[j]) {
			j++
		}
		if j == i+1 {
			return false
		}
		s.paint(j, variable)
		return true
	}
	return false
}

// heredoc is one that waits for its body, which starts on the next line.
type heredoc struct {
	word string // the line that ends it
	tabs bool   // <<-: tabs before it do not count
}

// shellSpecial is <<, with the word that ends the heredoc.
func shellSpecial(s *scanner, _ bool) bool {
	i, text := s.at, s.text
	if !strings.HasPrefix(text[i:], "<<") {
		return false
	}
	if strings.HasPrefix(text[i:], "<<<") {
		s.paint(i+3, plain)
		return true
	}
	j := i + 2
	tabs := j < len(text) && text[j] == '-'
	if tabs {
		j++
	}
	open := spaces(text, j)
	j = open
	mark := byte(0)
	if j < len(text) && (text[j] == '\'' || text[j] == '"' || text[j] == '\\') {
		mark = text[j]
		j++
	}
	word := j
	for j < len(text) && (isWord(text[j]) || text[j] == '-' || text[j] == '.') {
		j++
	}
	name := text[word:j]
	quoted := mark == '\'' || mark == '"'
	if quoted && j < len(text) && text[j] == mark {
		j++
		quoted = false
	}
	// In $((1 << n)) it is a shift.
	after := spaces(text, j)
	if name == "" || isDigit(name[0]) || quoted || after < len(text) && text[after] == ')' {
		s.paint(i+2, plain)
		return true
	}
	s.paint(open, plain)
	s.paint(j, str)
	s.heredocs = append(s.heredocs, heredoc{word: name, tabs: tabs})
	return true
}

// heredocBodies paints the bodies of the heredocs of the line before, one
// after the other. One that does not end takes the rest of the text.
func (s *scanner) heredocBodies() {
	for k, h := range s.heredocs {
		if k > 0 {
			s.paint(min(s.at+1, len(s.text)), plain)
		}
		for i := s.at; ; {
			end := lineEnd(s.text, i)
			line := strings.TrimSuffix(s.text[i:end], "\r")
			if h.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.word || end == len(s.text) {
				s.paint(end, str)
				break
			}
			i = end + 1
		}
	}
	s.heredocs = s.heredocs[:0]
}

// ── languages of lines ──────────────────────────────────────────────────

func diffLines(p *painter) {
	for p.at < len(p.src) {
		line := p.src[p.at:min(lineEnd(p.src, p.at)+1, len(p.src))]
		class := plain
		switch {
		case line[0] == '+':
			class = inserted
		case line[0] == '-':
			class = deleted
		case line[0] == '@':
			class = subheading
		case strings.HasPrefix(line, "diff ") || strings.HasPrefix(line, "index ") || strings.HasPrefix(line, "Index: "):
			class = heading
		}
		p.paint(p.at+len(line), class)
	}
}

// consoleLines is a terminal's session: after a prompt the line is shell, any
// other line is what a command printed.
func consoleLines(p *painter) {
	for p.at < len(p.src) {
		end := lineEnd(p.src, p.at)
		if n := promptLen(p.src[p.at:end]); n > 0 {
			p.paint(p.at+n, prompt)
			p.scan(shell, end)
		}
		p.paint(end+1, plain)
	}
}

// promptLen is the length of the prompt line starts with: "$ ", "# ", "> ",
// "user@host:~$ " or "[user@host dir]# ".
func promptLen(line string) int {
	if strings.HasPrefix(line, "> ") {
		return 2
	}
	from := 0
	if strings.HasPrefix(line, "[") {
		if from = strings.IndexByte(line, ']') + 1; from == 0 {
			return 0
		}
	}
	n := strings.IndexByte(line[from:], ' ')
	if n < 1 || strings.IndexByte("$#%", line[from+n-1]) < 0 {
		return 0
	}
	if from == 0 && n > 1 && strings.IndexByte(line[:n], '@') < 0 {
		return 0
	}
	return from + n + 1
}

// ── YAML ────────────────────────────────────────────────────────────────

var (
	yamlDouble = quote{open: `"`, shut: `"`, escapes: true, multiline: true}
	yamlSingle = quote{open: `'`, shut: `'`, multiline: true}
)

// yamlFile has no table: what a character means hangs on where the value
// starts, and a block scalar ends where the indentation does.
type yamlFile struct {
	*painter
	flow int // how many [ and { are open
}

func yamlLines(p *painter) {
	y := yamlFile{painter: p}
	for p.at < len(p.src) {
		start := p.at
		p.paint(spaces(p.src, start), plain)
		indent := p.at - start
		if y.flow == 0 {
			for p.at < len(p.src) && strings.IndexByte("-?", p.src[p.at]) >= 0 && y.blankAt(p.at+1) && !y.eol(p.at+1) {
				p.paint(spaces(p.src, p.at+1), plain)
			}
			p.paint(y.plainKey(p.at), tagName)
		}
		for !y.eol(p.at) {
			if y.value(indent) {
				break
			}
		}
		if p.at < len(p.src) && p.src[p.at] == '\n' {
			p.paint(p.at+1, plain)
		}
	}
}

func (y *yamlFile) eol(i int) bool { return i >= len(y.src) || y.src[i] == '\n' }

func (y *yamlFile) blankAt(i int) bool { return y.eol(i) || strings.IndexByte(" \t\r", y.src[i]) >= 0 }

// comment reports whether a comment starts at i.
func (y *yamlFile) comment(i int) bool {
	return y.src[i] == '#' && (i == 0 || strings.IndexByte(" \t\n", y.src[i-1]) >= 0)
}

// plainKey is the end of the unquoted key at i, or i.
func (y *yamlFile) plainKey(i int) int {
	if y.eol(i) || strings.IndexByte("[]{}\"'|>&*!%@`#,", y.src[i]) >= 0 {
		return i
	}
	for j := i; !y.eol(j) && !y.comment(j); j++ {
		if y.src[j] == ':' && y.blankAt(j+1) {
			return j
		}
	}
	return i
}

// value paints the next piece of a value. It is true when that was a block
// scalar: the painter is then at the start of a line.
func (y *yamlFile) value(indent int) bool {
	i, text := y.at, y.src
	switch c := text[i]; {
	case spaces(text, i) > i:
		y.paint(spaces(text, i), plain)
	case y.comment(i):
		y.paint(lineEnd(text, i), comment)
	case c == '[' || c == '{':
		y.flow++
		y.paint(i+1, plain)
	case c == ']' || c == '}':
		y.flow = max(0, y.flow-1)
		y.paint(i+1, plain)
	case c == ',' || c == ':':
		y.paint(i+1, plain)
	case c == '"' || c == '\'':
		q := &yamlDouble
		if c == '\'' {
			q = &yamlSingle
		}
		end := q.end(text, i+1)
		class := str
		if k := spaces(text, end); k < len(text) && text[k] == ':' {
			class = tagName
		}
		y.paintString(q, i+1, end, class)
	case c == '&' || c == '*':
		y.paint(y.token(i), variable)
	case c == '!':
		y.paint(y.token(i), typeName)
	case (c == '|' || c == '>') && y.flow == 0 && y.blockHeader(i):
		y.paint(i+1, plain)
		for !y.eol(y.at) {
			if y.comment(y.at) {
				y.paint(lineEnd(text, y.at), comment)
			} else {
				y.paint(y.at+1, plain)
			}
		}
		y.paint(y.at+1, plain)
		y.paint(y.blockEnd(indent), str)
		return true
	default:
		y.scalar()
	}
	return false
}

// token is the end of an anchor, an alias or a tag.
func (y *yamlFile) token(i int) int {
	for i++; !y.blankAt(i) && strings.IndexByte(",[]{}", y.src[i]) < 0; {
		i++
	}
	return i
}

// blockHeader: | or >, at most an indentation and a sign, and nothing after
// them but a comment.
func (y *yamlFile) blockHeader(i int) bool {
	j := i + 1
	for j < len(y.src) && j < i+3 && (isDigit(y.src[j]) || y.src[j] == '-' || y.src[j] == '+') {
		j++
	}
	j = spaces(y.src, j)
	return y.eol(j) || y.comment(j)
}

// blockEnd is where the block scalar that starts at the painter's line ends:
// at the first line that is not blank and not indented past indent.
func (y *yamlFile) blockEnd(indent int) int {
	i := y.at
	for i < len(y.src) {
		text := spaces(y.src, i)
		if !y.eol(text) && text-i <= indent {
			break
		}
		i = min(lineEnd(y.src, text)+1, len(y.src))
	}
	return i
}

// scalar paints an unquoted value: a constant or a number if it is nothing
// else, a key if a colon follows it in a flow.
func (y *yamlFile) scalar() {
	i, text := y.at, y.src
	j, class := i+1, plain
	for !y.eol(j) && !y.comment(j) {
		if y.flow > 0 && strings.IndexByte(",[]{}", text[j]) >= 0 {
			break
		}
		if y.flow > 0 && text[j] == ':' && y.blankAt(j+1) {
			class = tagName
			break
		}
		j++
	}
	word := strings.TrimRight(text[i:j], " \t\r")
	if class == plain {
		class = yamlWords[word]
		digits := strings.TrimLeft(word, "+-")
		if len(word)-len(digits) <= 1 && digits != "" && isDigit(digits[0]) {
			if end, ok := number(digits, 0); ok && end == len(digits) {
				class = num
			}
		}
	}
	y.paint(i+len(word), class)
	if i+len(word) < j {
		y.paint(j, plain)
	}
}

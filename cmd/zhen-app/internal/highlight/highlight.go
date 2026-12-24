// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package highlight colours the code in Zhen's answers and in the source
// viewer's sheets.
//
// A model or a document wrote the code, so it is hostile. What comes out is
// the text that went in, HTML-escaped, with <span class="hl-..."> around some
// of it: a painter can only move forward over its text and name one of the
// classes below, so no scanner can add, drop or reorder a character. Time and
// memory grow with the length of the text and nothing else.
//
// Eleven languages are known. No language is guessed: any other block is left
// to the caller, which shows it plain.
package highlight

import (
	"html"
	"path"
	"strings"
	"unicode"
)

const (
	// MaxBlocks, MaxBlockBytes and MaxTotalBytes are what one request may
	// have highlighted. Past any of them a block stays plain.
	MaxBlocks     = 32
	MaxBlockBytes = 64 << 10
	MaxTotalBytes = 256 << 10
)

// class is what a run of text is. highlight.css has a rule for each but
// plain.
type class uint8

const (
	plain class = iota
	comment
	preproc
	keyword
	typeName
	constant
	wordOp
	builtin
	function
	className
	decorator
	tagName
	attribute
	variable
	str
	escape
	interpol
	num
	inserted
	deleted
	heading
	subheading
	prompt
	classCount
)

// classNames are the names after "hl-", those Pygments gives the same things.
var classNames = [classCount]string{
	comment: "c", preproc: "cp", keyword: "k", typeName: "kt", constant: "kc", wordOp: "ow", builtin: "nb", function: "nf",
	className: "nc", decorator: "nd", tagName: "nt", attribute: "na", variable: "nv", str: "s", escape: "se", interpol: "si",
	num: "m", inserted: "gi", deleted: "gd", heading: "gh", subheading: "gu", prompt: "gp",
}

// One is code as HTML in the language its fence names, or false when it is to
// stay plain: a language nobody here knows, or more than MaxBlockBytes. info
// is the text after the fence: a language ("go"), or "file:<path>" or
// "download:<name>", where the file's ending is what counts.
func One(info, code string) (string, bool) {
	l := languageFor(info)
	if l == nil || len(code) > MaxBlockBytes {
		return "", false
	}
	return l.highlight(code), true
}

// languageFor is the language of a fence's info string, or nil.
func languageFor(info string) *language {
	info = strings.TrimSpace(info)
	for _, prefix := range []string{"file:", "download:"} {
		if name, ok := strings.CutPrefix(info, prefix); ok {
			name = strings.ToLower(strings.TrimSpace(name[strings.LastIndexByte(name, '/')+1:]))
			if name == "nginx.conf" {
				return byName["nginx"]
			}
			return byEnding[path.Ext(name)]
		}
	}
	if i := strings.IndexFunc(info, unicode.IsSpace); i >= 0 {
		info = info[:i]
	}
	return byName[strings.ToLower(info)]
}

// block is one entry of a request. ok is false for one that is not a pair of
// strings.
type block struct {
	info, code string
	ok         bool
}

// highlightBlocks answers n entries, of which blocks are the first: the HTML
// of each, nil where it stays plain. A block counts towards the total whatever
// its language is.
func highlightBlocks(blocks []block, n int) []*string {
	out := make([]*string, n)
	total := 0
	for i, b := range blocks[:min(len(blocks), MaxBlocks)] {
		if !b.ok {
			continue
		}
		if total += len(b.code); total > MaxTotalBytes {
			break
		}
		if s, ok := One(b.info, b.code); ok {
			out[i] = &s
		}
	}
	return out
}

func (l *language) highlight(code string) string {
	p := &painter{src: code}
	p.out.Grow(2 * len(code))
	if l.lines != nil {
		l.lines(p)
	} else {
		p.scan(l, len(code))
	}
	p.paint(len(code), plain)
	p.flush()
	return p.out.String()
}

// painter turns src into HTML from its start to its end.
type painter struct {
	src string
	out strings.Builder
	at  int   // all before it has its class
	run class // of src[from:at], which is not written yet
	// from is where that run starts. Neighbours of one class are one span.
	from int
}

// paint gives the text from p.at to end the class c.
func (p *painter) paint(end int, c class) {
	end = min(end, len(p.src))
	if end <= p.at {
		return
	}
	if c != p.run {
		p.flush()
		p.run = c
	}
	p.at = end
}

func (p *painter) flush() {
	if p.from == p.at {
		return
	}
	text := html.EscapeString(p.src[p.from:p.at])
	p.from = p.at
	if p.run == plain {
		p.out.WriteString(text)
		return
	}
	p.out.WriteString(`<span class="hl-`)
	p.out.WriteString(classNames[p.run])
	p.out.WriteString(`">`)
	p.out.WriteString(text)
	p.out.WriteString(`</span>`)
}

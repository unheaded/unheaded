// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package markdown turns the wiki's Markdown into HTML with the standard
// library only. It replaces github.com/yuin/goldmark (Tyrin verdict cut;
// Stevie 2026-12-07, ask 33) for wiki-server, which also renders vor's
// sheets: text from outside the repository, so every byte of input is
// treated as hostile.
//
// What it reads: CommonMark's blocks (ATX and setext headings, paragraphs,
// thematic breaks, fenced and indented code, block quotes, bullet and
// ordered lists, link reference definitions) and inlines (code spans,
// emphasis, links, images, autolinks, backslash escapes, entities, hard and
// soft breaks), and GitHub's tables, strikethrough, task list items and
// bare-URL autolinks.
//
// What it never writes: any HTML that came from the input. A block of raw
// HTML becomes "<!-- raw HTML omitted -->", and so does an inline tag; all
// text is escaped; a link or image whose URL is javascript:, vbscript:,
// file: or data: (other than a few image types) gets an empty href or src.
// Headings get ids, as goldmark's WithAutoHeadingID made them.
//
// Parse gives a tree that callers may change before Render: wiki-server
// rewrites link destinations and removes dead links (Walk, Link, Unlink).
// The tree holds raw HTML as text (HTMLBlock, RawHTML), so a caller with a
// renderer of its own must escape every Literal.
//
// ParseLimited is for text that is hostile and shown whole: its time and its
// tree are bounded, and what Markdown hides is kept.
package markdown

// Kind is a node's type.
type Kind int

// The node kinds.
const (
	Document Kind = iota
	Paragraph
	Heading
	ThematicBreak
	CodeBlock
	BlockQuote
	List
	ListItem
	Table
	TableRow
	TableCell
	HTMLBlock
	Text
	CodeSpan
	Emphasis
	Strong
	Strikethrough
	Link
	Image
	HardBreak
	SoftBreak
	RawHTML
	// Plain is text that was not read, past a limit of ParseLimited.
	Plain
	// Definition is the lines of link reference definitions; only
	// ParseLimited gives it, and Render writes nothing for it.
	Definition
)

// Align is a table column's alignment.
type Align int

// Column alignments.
const (
	AlignNone Align = iota
	AlignLeft
	AlignCenter
	AlignRight
)

// Node is one element of the tree.
type Node struct {
	Kind     Kind
	Children []*Node

	// Literal is the content of Text, CodeSpan and CodeBlock, and the source
	// of HTMLBlock, RawHTML, Plain and Definition.
	Literal string
	Level   int    // Heading level 1..6
	ID      string // Heading id
	Info    string // CodeBlock info string (its first word is the language)

	Dest  string // Link, Image
	Title string // Link, Image
	// AutoLink marks a link written as <url> or a bare URL.
	AutoLink bool

	Ordered bool // List
	Start   int  // List: the first number of an ordered list
	Tight   bool // List
	Task    int  // ListItem: 0 none, 1 unchecked, 2 checked

	Header bool    // TableRow of the head
	Aligns []Align // Table
	Align  Align   // TableCell
}

// WalkStatus steers Walk.
type WalkStatus int

// Walk results.
const (
	WalkContinue WalkStatus = iota
	WalkSkipChildren
	WalkStop
)

// Walk calls fn for n and every node below it, entering before the children
// and leaving after them.
func Walk(n *Node, fn func(n *Node, entering bool) WalkStatus) WalkStatus {
	s := fn(n, true)
	if s == WalkStop {
		return WalkStop
	}
	if s != WalkSkipChildren {
		for _, c := range n.Children {
			if Walk(c, fn) == WalkStop {
				return WalkStop
			}
		}
	}
	return fn(n, false)
}

// Unlink replaces the link child of parent with the link's own children, so
// its text stays and the link goes. It reports whether it found the link.
func Unlink(parent, link *Node) bool {
	for i, c := range parent.Children {
		if c == link {
			out := make([]*Node, 0, len(parent.Children)-1+len(link.Children))
			out = append(out, parent.Children[:i]...)
			out = append(out, link.Children...)
			out = append(out, parent.Children[i+1:]...)
			parent.Children = out
			return true
		}
	}
	return false
}

// Parents maps every node below doc to its parent.
func Parents(doc *Node) map[*Node]*Node {
	m := map[*Node]*Node{}
	var visit func(*Node)
	visit = func(n *Node) {
		for _, c := range n.Children {
			m[c] = n
			visit(c)
		}
	}
	visit(doc)
	return m
}

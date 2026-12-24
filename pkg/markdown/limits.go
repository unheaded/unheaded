// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package markdown

import (
	"cmp"
	"strings"
	"time"
)

// Limits bounds the work ParseLimited does on one text. A field that is not
// set takes its value from DefaultLimits.
type Limits struct {
	// Time is how long to parse. It is looked at often, not at once: a
	// parse may run over by the reading of a few inline marks.
	Time time.Duration
	// Nodes is the size of the tree. One run of inline text may go over it.
	Nodes int
	// Depth is how deep quotes and lists may nest, at most 31.
	Depth int
	// Run is the bytes of the longest line, and of the longest paragraph,
	// heading or table cell, whose marks are read.
	Run int
	// Marks is the emphasis runs, and again the open brackets, that are read
	// in one paragraph, heading or table cell.
	Marks int
	// Scan is how far to look for the end of a tag, a URL or a link's
	// destination.
	Scan int
	// Columns is the widest table.
	Columns int
}

// DefaultLimits are far past what a page written by hand needs.
var DefaultLimits = Limits{
	Time: 2 * time.Second, Nodes: 150_000, Depth: 16, Run: 64 << 10, Marks: 2000, Scan: 4 << 10, Columns: 64,
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits
	return Limits{
		Time: cmp.Or(l.Time, d.Time), Nodes: cmp.Or(l.Nodes, d.Nodes), Depth: min(cmp.Or(l.Depth, d.Depth), maxDepth-1),
		Run: cmp.Or(l.Run, d.Run), Marks: cmp.Or(l.Marks, d.Marks), Scan: cmp.Or(l.Scan, d.Scan),
		Columns: cmp.Or(l.Columns, d.Columns),
	}
}

// Cut says which limits left a part of the text unread, as Plain nodes.
type Cut struct{ Time, Nodes, Depth bool }

// minRefBytes is what reference links may always add to the tree, however
// short the text is.
const minRefBytes = 100_000

// ParseLimited is Parse for hostile text that is to be shown whole. It
// differs in two ways.
//
// Its work and its tree are bounded by lim. What lies past a limit comes
// back unread: in a Plain node, or as the text of its paragraph.
//
// Nothing is left out. Link reference definitions, which Markdown hides,
// come back as Definition nodes; a table row's cells past its last column
// are joined to the last cell; and a short row is left short, because
// filling it up is what makes a small table a huge tree.
func ParseLimited(src []byte, lim Limits) (*Node, Cut) {
	if len(src) > MaxInput {
		return &Node{Kind: Document, Children: []*Node{{Kind: Plain, Literal: string(src)}}}, Cut{Nodes: true}
	}
	p := &parser{refs: map[string]ref{}, lim: lim.withDefaults(), limited: true, refBudget: max(minRefBytes, len(src))}
	doc := p.parse(src)
	return doc, p.cut
}

// over reports whether the time or the node limit is reached. Once it is,
// it stays so for the pass.
func (p *parser) over() bool {
	if !p.limited {
		return false
	}
	if p.nodes > p.lim.Nodes {
		p.cut.Nodes = true
	}
	if p.asked++; p.asked%16 == 1 && !time.Now().Before(p.deadline) {
		p.cut.Time = true
	}
	return p.cut.Nodes || p.cut.Time
}

// begin starts one of the two passes over the text, which has until the
// given time after start.
func (p *parser) begin(start time.Time, until time.Duration) {
	p.deadline, p.cut, p.nodes, p.asked = start.Add(until), Cut{}, 0, 0
}

// long reports a line that is too long to look for marks in.
func (p *parser) long(l string) bool { return p.limited && len(l) > p.lim.Run }

// breaks reports whether l ends the paragraph above it.
func (p *parser) breaks(l string) bool { return p.long(l) || interrupts(l) }

// plain adds lines to out as they are.
func plain(out []*Node, lines []string) []*Node {
	for len(lines) > 0 && blank(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return out
	}
	return append(out, &Node{Kind: Plain, Literal: strings.Join(lines, "\n")})
}

// window is the part of s from i on that may be looked through for the end
// of a construct.
func (p *parser) window(s string, i int) string {
	if p.limited && len(s)-i > p.lim.Scan {
		return s[i : i+p.lim.Scan]
	}
	return s[i:]
}

// expand charges a reference link for what its definition adds to the tree,
// and reports whether it may.
func (p *parser) expand(r ref) bool {
	if !p.limited {
		return true
	}
	n := len(r.dest) + len(r.title)
	if n > p.refBudget {
		return false
	}
	p.refBudget -= n
	return true
}

// fenceState follows the code fences in a container's lines, one line at a
// time.
type fenceState string

func (f *fenceState) add(l string) {
	if *f == "" {
		if m := reFence.FindStringSubmatch(l); m != nil {
			*f = fenceState(m[2])
		}
		return
	}
	t, mark := strings.TrimSpace(l), string((*f)[:1])
	if strings.HasPrefix(t, mark) && strings.Trim(t, mark) == "" && len(t) >= len(*f) {
		*f = ""
	}
}

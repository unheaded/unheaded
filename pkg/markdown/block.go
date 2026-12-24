// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package markdown

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MaxInput bounds what Parse reads; the rest is dropped. The largest wiki
// page is under 100 KiB.
const MaxInput = 4 << 20

// maxDepth bounds nested containers (quotes, lists); deeper text is read as
// a paragraph, so hostile input cannot exhaust the stack.
const maxDepth = 32

// Parse reads src into a tree.
func Parse(src []byte) *Node {
	if len(src) > MaxInput {
		src = src[:MaxInput]
	}
	return (&parser{refs: map[string]ref{}}).parse(src)
}

func (p *parser) parse(src []byte) *Node {
	start := time.Now()
	s := strings.ReplaceAll(string(src), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\x00", "�")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	// Reference definitions may come after their use: a first pass collects
	// them, the second builds the tree. The first may use half the time.
	p.collectOnly = true
	p.begin(start, p.lim.Time/2)
	p.blocks(lines, 0)
	p.collectOnly = false
	p.begin(start, p.lim.Time)
	doc := &Node{Kind: Document, Children: p.blocks(lines, 0)}
	ids := map[string]int{}
	Walk(doc, func(n *Node, entering bool) WalkStatus {
		if entering && n.Kind == Heading {
			n.ID = headingID(plainText(n), ids)
		}
		return WalkContinue
	})
	return doc
}

type ref struct{ dest, title string }

type parser struct {
	refs        map[string]ref
	collectOnly bool

	// limited is ParseLimited; the rest is its account.
	limited   bool
	lim       Limits
	cut       Cut
	deadline  time.Time
	asked     int // calls of over
	nodes     int
	refBudget int // bytes that reference links may still add
}

var (
	reATX      = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
	reThematic = regexp.MustCompile(`^ {0,3}(?:(?:-[ \t]*){3,}|(?:\*[ \t]*){3,}|(?:_[ \t]*){3,})$`)
	reFence    = regexp.MustCompile("^( {0,3})(`{3,}|~{3,})(.*)$")
	reSetext1  = regexp.MustCompile(`^ {0,3}=+[ \t]*$`)
	reSetext2  = regexp.MustCompile(`^ {0,3}-+[ \t]*$`)
	reBullet   = regexp.MustCompile(`^( {0,3})([-+*])([ \t]+|$)`)
	reOrdered  = regexp.MustCompile(`^( {0,3})(\d{1,9})([.)])([ \t]+|$)`)
	reDelimRow = regexp.MustCompile(`^ {0,3}\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$`)
	reRefDef   = regexp.MustCompile(`^ {0,3}\[((?:[^\]\\]|\\.){1,999})\]:[ \t]*(<[^<>\n]*>|[^\s<]\S*)(?:[ \t]+("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\((?:[^()\\]|\\.)*\)))?[ \t]*$`)
	reHTML1    = regexp.MustCompile(`(?i)^ {0,3}<(script|pre|style|textarea)(?:\s|>|$)`)
	reHTML6    = regexp.MustCompile(`(?i)^ {0,3}</?(address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|h1|h2|h3|h4|h5|h6|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|nav|noframes|ol|optgroup|option|p|param|search|section|summary|table|tbody|td|tfoot|th|thead|title|tr|track|ul)(?:\s|/?>|$)`)
	reHTML7    = regexp.MustCompile(`^ {0,3}(?:<[A-Za-z][A-Za-z0-9-]*(?:\s+[A-Za-z_:][A-Za-z0-9_.:-]*(?:\s*=\s*(?:[^\s"'=<>` + "`" + `]+|'[^']*'|"[^"]*"))?)*\s*/?>|</[A-Za-z][A-Za-z0-9-]*\s*>)[ \t]*$`)
)

// expandTabs turns the leading tabs of a line into spaces (tab stops of 4).
func expandTabs(l string) string {
	if !strings.Contains(l, "\t") {
		return l
	}
	var b strings.Builder
	col := 0
	for i := 0; i < len(l); i++ {
		switch l[i] {
		case '\t':
			n := 4 - col%4
			b.WriteString(strings.Repeat(" ", n))
			col += n
		case ' ':
			b.WriteByte(' ')
			col++
		default:
			b.WriteString(l[i:])
			return b.String()
		}
	}
	return b.String()
}

func indent(l string) int {
	n := 0
	for n < len(l) && l[n] == ' ' {
		n++
	}
	return n
}

func blank(l string) bool { return strings.TrimSpace(l) == "" }

// htmlStart reports which CommonMark HTML block a line opens (1-7), or 0.
func htmlStart(l string) int {
	t := strings.TrimLeft(l, " ")
	if indent(l) > 3 || !strings.HasPrefix(t, "<") {
		return 0
	}
	switch {
	case reHTML1.MatchString(l):
		return 1
	case strings.HasPrefix(t, "<!--"):
		return 2
	case strings.HasPrefix(t, "<?"):
		return 3
	case len(t) > 2 && t[1] == '!' && t[2] >= 'A' && t[2] <= 'Z':
		return 4
	case strings.HasPrefix(t, "<![CDATA["):
		return 5
	case reHTML6.MatchString(l):
		return 6
	case reHTML7.MatchString(l):
		return 7
	}
	return 0
}

func htmlEnds(kind int, l string) bool {
	low := strings.ToLower(l)
	switch kind {
	case 1:
		return strings.Contains(low, "</script>") || strings.Contains(low, "</pre>") || strings.Contains(low, "</style>") || strings.Contains(low, "</textarea>")
	case 2:
		return strings.Contains(l, "-->")
	case 3:
		return strings.Contains(l, "?>")
	case 4:
		return strings.Contains(l, ">")
	case 5:
		return strings.Contains(l, "]]>")
	}
	return false
}

// listMarker parses a list item's marker. width is where the content starts.
func listMarker(l string) (ok, ordered bool, delim byte, start, width int, empty bool) {
	if m := reBullet.FindStringSubmatch(l); m != nil {
		return true, false, m[2][0], 0, contentWidth(len(m[1])+1, m[3], l), strings.TrimSpace(l[len(m[0]):]) == ""
	}
	if m := reOrdered.FindStringSubmatch(l); m != nil {
		n, _ := strconv.Atoi(m[2])
		return true, true, m[3][0], n, contentWidth(len(m[1])+len(m[2])+1, m[3+1], l), strings.TrimSpace(l[len(m[0]):]) == ""
	}
	return
}

func contentWidth(marker int, spaces, l string) int {
	n := len(spaces)
	if n == 0 || strings.TrimSpace(l[marker:]) == "" {
		return marker + 1
	}
	if n > 4 {
		return marker + 1
	}
	return marker + n
}

// interrupts reports whether l starts a block that ends a paragraph.
func interrupts(l string) bool {
	if blank(l) || indent(l) > 3 {
		return false
	}
	if reATX.MatchString(l) || reThematic.MatchString(l) || reFence.MatchString(l) {
		return true
	}
	t := strings.TrimLeft(l, " ")
	if strings.HasPrefix(t, ">") {
		return true
	}
	if k := htmlStart(l); k >= 1 && k <= 6 {
		return true
	}
	if ok, ordered, _, start, _, empty := listMarker(l); ok && !empty && (!ordered || start == 1) {
		return true
	}
	return false
}

func (p *parser) blocks(lines []string, depth int) []*Node {
	var out []*Node
	if p.limited && depth > p.lim.Depth {
		p.cut.Depth = true
		return plain(out, lines)
	}
	for i := 0; i < len(lines); {
		if p.over() {
			return plain(out, lines[i:])
		}
		l := expandTabs(lines[i])
		if blank(l) {
			i++
			continue
		}
		p.nodes++
		switch {
		case p.long(l):
			out = plain(out, lines[i:i+1])
			i++
		case indent(l) >= 4:
			var code []string
			for i < len(lines) {
				x := expandTabs(lines[i])
				if !blank(x) && indent(x) < 4 {
					break
				}
				if len(x) >= 4 {
					code = append(code, x[4:])
				} else {
					code = append(code, "")
				}
				i++
			}
			for len(code) > 0 && blank(code[len(code)-1]) {
				code = code[:len(code)-1]
			}
			out = append(out, &Node{Kind: CodeBlock, Literal: strings.Join(code, "\n") + "\n"})
		case reFence.MatchString(l):
			m := reFence.FindStringSubmatch(l)
			fence, info := m[2], strings.TrimSpace(m[3])
			if fence[0] == '`' && strings.Contains(info, "`") {
				out, i = p.paragraph(lines, i, out, depth)
				continue
			}
			pad := len(m[1])
			i++
			var code []string
			for i < len(lines) {
				x := expandTabs(lines[i])
				t := strings.TrimSpace(x)
				if indent(x) < 4 && strings.HasPrefix(t, fence[:1]) && strings.Trim(t, fence[:1]) == "" && len(t) >= len(fence) {
					i++
					break
				}
				for k := 0; k < pad && strings.HasPrefix(x, " "); k++ {
					x = x[1:]
				}
				code = append(code, x)
				i++
			}
			lit := strings.Join(code, "\n")
			if len(code) > 0 {
				lit += "\n"
			}
			out = append(out, &Node{Kind: CodeBlock, Literal: lit, Info: unescapeText(info)})
		case reATX.MatchString(l):
			m := reATX.FindStringSubmatch(l)
			out = append(out, &Node{Kind: Heading, Level: len(m[1]), Children: p.inlines(strings.TrimSpace(m[2]))})
			i++
		case reThematic.MatchString(l):
			out = append(out, &Node{Kind: ThematicBreak})
			i++
		case strings.HasPrefix(strings.TrimLeft(l, " "), ">") && depth < maxDepth:
			var inner []string
			var fence fenceState
			for i < len(lines) && !p.over() {
				x := expandTabs(lines[i])
				t := strings.TrimLeft(x, " ")
				if indent(x) <= 3 && strings.HasPrefix(t, ">") {
					t = t[1:]
					if strings.HasPrefix(t, " ") {
						t = t[1:]
					}
					inner = append(inner, t)
					fence.add(t)
					i++
					continue
				}
				// A lazy line carries on the quote's paragraph.
				if !blank(x) && len(inner) > 0 && !blank(inner[len(inner)-1]) && fence == "" && !p.breaks(x) {
					inner = append(inner, x)
					fence.add(x)
					i++
					continue
				}
				break
			}
			out = append(out, &Node{Kind: BlockQuote, Children: p.blocks(inner, depth+1)})
		case htmlStart(l) != 0:
			kind, first := htmlStart(l), i
			for i < len(lines) {
				x := lines[i]
				i++
				if kind <= 5 && htmlEnds(kind, x) {
					break
				}
				if kind >= 6 && i < len(lines) && blank(lines[i]) {
					break
				}
			}
			out = append(out, &Node{Kind: HTMLBlock, Literal: strings.Join(lines[first:i], "\n")})
		default:
			if ok, _, _, _, _, _ := listMarker(l); ok && depth < maxDepth {
				var n *Node
				n, i = p.list(lines, i, depth)
				out = append(out, n)
				continue
			}
			out, i = p.paragraph(lines, i, out, depth)
		}
	}
	return out
}

func (p *parser) list(lines []string, i, depth int) (*Node, int) {
	first := expandTabs(lines[i])
	_, ordered, delim, start, _, _ := listMarker(first)
	list := &Node{Kind: List, Ordered: ordered, Start: start, Tight: true}
	sawBlankBetween := false
	for i < len(lines) && !p.over() {
		p.nodes++
		l := expandTabs(lines[i])
		ok, ord, d, _, width, _ := listMarker(l)
		if !ok || ord != ordered || d != delim {
			break
		}
		if sawBlankBetween {
			list.Tight = false
		}
		content := []string{l[min(width, len(l)):]}
		if width > len(l) {
			content[0] = ""
		}
		var fence fenceState
		fence.add(content[0])
		i++
		for i < len(lines) && !p.over() {
			x := expandTabs(lines[i])
			if blank(x) {
				content = append(content, "")
				fence.add("")
				i++
				continue
			}
			if indent(x) >= width {
				content = append(content, x[width:])
				fence.add(x[width:])
				i++
				continue
			}
			// A lazy line carries on the item's paragraph.
			last := content[len(content)-1]
			if !blank(last) && fence == "" && !p.breaks(x) && !reSetext2.MatchString(x) {
				if ok2, _, _, _, _, _ := listMarker(x); !ok2 {
					content = append(content, x)
					fence.add(x)
					i++
					continue
				}
			}
			break
		}
		// Trailing blank lines belong between items, not to this one.
		trail := 0
		for len(content) > 1 && blank(content[len(content)-1]) {
			content = content[:len(content)-1]
			trail++
		}
		sawBlankBetween = trail > 0
		item := &Node{Kind: ListItem}
		if t, rest, isTask := taskMarker(content[0]); isTask {
			item.Task = t
			content[0] = rest
		}
		if looseInside(content) {
			list.Tight = false
		}
		item.Children = p.blocks(content, depth+1)
		list.Children = append(list.Children, item)
	}
	if sawBlankBetween && i < len(lines) {
		// Blank lines after the last item end the list; they do not loosen it.
		_ = 0
	}
	return list, i
}

// looseInside reports a blank line between two blocks directly inside an
// item, outside code fences and nested lists.
func looseInside(content []string) bool {
	var fence string
	seenBlank := false
	for k, l := range content {
		t := strings.TrimSpace(l)
		if fence != "" {
			if strings.HasPrefix(t, fence[:1]) && strings.Trim(t, fence[:1]) == "" && len(t) >= len(fence) {
				fence = ""
			}
			continue
		}
		if m := reFence.FindStringSubmatch(l); m != nil {
			fence = m[2]
		}
		if blank(l) {
			if k > 0 {
				seenBlank = true
			}
			continue
		}
		if seenBlank {
			if indent(l) == 0 {
				return true
			}
			seenBlank = false
		}
	}
	return false
}

var reTask = regexp.MustCompile(`^\[([ xX])\](?:[ \t]+|$)`)

func taskMarker(l string) (int, string, bool) {
	m := reTask.FindStringSubmatch(l)
	if m == nil {
		return 0, l, false
	}
	t := 1
	if m[1] != " " {
		t = 2
	}
	return t, l[len(m[0]):], true
}

func (p *parser) paragraph(lines []string, i int, out []*Node, depth int) ([]*Node, int) {
	var para []string
	first := i
	for i < len(lines) && !p.over() {
		l := expandTabs(lines[i])
		if blank(l) {
			break
		}
		if len(para) > 0 {
			if p.long(l) {
				break
			}
			if reSetext1.MatchString(l) || (reSetext2.MatchString(l) && !p.allRefs(para)) {
				level := 1
				if !reSetext1.MatchString(l) {
					level = 2
				}
				out, para = p.stripRefs(out, para)
				i++
				if len(para) == 0 {
					out = append(out, &Node{Kind: Paragraph, Children: p.inlines(strings.TrimSpace(l))})
					return out, i
				}
				out = append(out, &Node{Kind: Heading, Level: level, Children: p.inlines(strings.TrimSpace(strings.Join(trimAll(para), "\n")))})
				return out, i
			}
			if interrupts(l) {
				break
			}
		}
		para = append(para, l)
		i++
	}
	read := len(para)
	out, para = p.stripRefs(out, para)
	if len(para) == 0 {
		return out, i
	}
	first += read - len(para) // the line of para[0]
	// GitHub tables: a delimiter row under a header row with as many cells.
	for k := 1; k < len(para); k++ {
		if !reDelimRow.MatchString(para[k]) || !strings.Contains(para[k-1], "|") && !strings.Contains(para[k], "|") {
			continue
		}
		aligns := delimAligns(para[k])
		head := splitRow(para[k-1])
		if len(head) != len(aligns) || p.limited && len(aligns) > p.lim.Columns {
			continue
		}
		if k-1 > 0 {
			out = append(out, &Node{Kind: Paragraph, Children: p.inlines(strings.Join(trimAll(para[:k-1]), "\n"))})
		}
		t := &Node{Kind: Table, Aligns: aligns}
		t.Children = append(t.Children, p.row(head, aligns, true))
		for j, r := range para[k+1:] {
			if p.over() {
				return append(out, t), first + k + 1 + j
			}
			t.Children = append(t.Children, p.row(splitRow(r), aligns, false))
		}
		// Rows after the paragraph's end that still look like rows.
		for i < len(lines) && !p.over() && !blank(lines[i]) && !p.breaks(expandTabs(lines[i])) && strings.Contains(lines[i], "|") {
			t.Children = append(t.Children, p.row(splitRow(expandTabs(lines[i])), aligns, false))
			i++
		}
		return append(out, t), i
	}
	out = append(out, &Node{Kind: Paragraph, Children: p.inlines(strings.Join(trimAll(para), "\n"))})
	return out, i
}

func trimAll(ls []string) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = strings.TrimLeft(l, " ")
	}
	if n := len(out); n > 0 {
		out[n-1] = strings.TrimRight(out[n-1], " \t")
		if strings.HasSuffix(ls[n-1], "  ") {
			out[n-1] = strings.TrimRight(out[n-1], " ")
		}
	}
	return out
}

func (p *parser) row(cells []string, aligns []Align, header bool) *Node {
	p.nodes++
	r := &Node{Kind: TableRow, Header: header}
	if last := len(aligns) - 1; p.limited && len(cells) > len(aligns) {
		cells = append(cells[:last:last], strings.Join(cells[last:], "|"))
	}
	for c := range aligns {
		if p.limited && c >= len(cells) {
			break
		}
		p.nodes++
		cell := &Node{Kind: TableCell, Align: aligns[c]}
		if c < len(cells) {
			cell.Children = p.inlines(strings.TrimSpace(cells[c]))
		}
		r.Children = append(r.Children, cell)
	}
	return r
}

func delimAligns(l string) []Align {
	var out []Align
	for _, c := range splitRow(l) {
		c = strings.TrimSpace(c)
		left, right := strings.HasPrefix(c, ":"), strings.HasSuffix(c, ":")
		switch {
		case left && right:
			out = append(out, AlignCenter)
		case left:
			out = append(out, AlignLeft)
		case right:
			out = append(out, AlignRight)
		default:
			out = append(out, AlignNone)
		}
	}
	return out
}

// splitRow splits a table row on pipes that are not escaped or inside a
// code span.
func splitRow(l string) []string {
	l = strings.TrimSpace(l)
	l = strings.TrimPrefix(l, "|")
	if strings.HasSuffix(l, "|") && !strings.HasSuffix(l, "\\|") {
		l = l[:len(l)-1]
	}
	var cells []string
	var b strings.Builder
	ticks := 0
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case c == '\\' && i+1 < len(l) && l[i+1] == '|':
			b.WriteByte('|')
			i++
		case c == '`':
			n := 1
			for i+n < len(l) && l[i+n] == '`' {
				n++
			}
			if ticks == 0 {
				ticks = n
			} else if ticks == n {
				ticks = 0
			}
			b.WriteString(l[i : i+n])
			i += n - 1
		case c == '|' && ticks == 0:
			cells = append(cells, b.String())
			b.Reset()
		default:
			b.WriteByte(c)
		}
	}
	return append(cells, b.String())
}

// stripRefs removes link reference definitions from the start of a
// paragraph, recording them. ParseLimited keeps their lines, in out.
func (p *parser) stripRefs(out []*Node, para []string) (nodes []*Node, rest []string) {
	all := para
	for len(para) > 0 {
		m := reRefDef.FindStringSubmatch(para[0])
		if m == nil {
			break
		}
		label := normLabel(m[1])
		if _, dup := p.refs[label]; !dup && label != "" {
			dest := m[2]
			if strings.HasPrefix(dest, "<") {
				dest = dest[1 : len(dest)-1]
			}
			title := ""
			if len(m[3]) >= 2 {
				title = unescapeText(m[3][1 : len(m[3])-1])
			}
			p.refs[label] = ref{unescapeText(dest), title}
		}
		para = para[1:]
	}
	if defs := all[:len(all)-len(para)]; p.limited && len(defs) > 0 {
		out = append(out, &Node{Kind: Definition, Literal: strings.Join(defs, "\n")})
	}
	return out, para
}

func (p *parser) allRefs(para []string) bool {
	for _, l := range para {
		if !reRefDef.MatchString(l) {
			return false
		}
	}
	return true
}

func normLabel(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// headingID is goldmark's auto id: ASCII letters and digits lowercased,
// space, '-' and '_' as '-', everything else dropped; a repeat gets -1, -2.
func headingID(text string, seen map[string]int) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(text) {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 'a' - 'A')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '\t' || r == '\n' || r == '-' || r == '_':
			b.WriteByte('-')
		}
	}
	id := b.String()
	if id == "" {
		id = "heading"
	}
	if _, ok := seen[id]; !ok {
		seen[id] = 0
		return id
	}
	for k := seen[id] + 1; ; k++ {
		cand := id + "-" + strconv.Itoa(k)
		if _, ok := seen[cand]; !ok {
			seen[cand] = 0
			seen[id] = k
			return cand
		}
	}
}

// plainText is the text of a node's inlines, as a heading id is made from.
func plainText(n *Node) string {
	var b strings.Builder
	Walk(n, func(c *Node, entering bool) WalkStatus {
		if entering && (c.Kind == Text || c.Kind == CodeSpan) {
			b.WriteString(c.Literal)
		}
		return WalkContinue
	})
	return b.String()
}

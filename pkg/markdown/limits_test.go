// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package markdown

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"
)

// kinds is the tree as its nodes' kinds and literals, for a short compare.
func collect(doc *Node, k Kind) []*Node {
	var out []*Node
	Walk(doc, func(n *Node, entering bool) WalkStatus {
		if entering && n.Kind == k {
			out = append(out, n)
		}
		return WalkContinue
	})
	return out
}

func count(doc *Node) int {
	n := 0
	Walk(doc, func(_ *Node, entering bool) WalkStatus {
		if entering {
			n++
		}
		return WalkContinue
	})
	return n
}

// allText is every literal of the tree: what a caller can still show.
func allText(doc *Node) string {
	var b strings.Builder
	Walk(doc, func(n *Node, entering bool) WalkStatus {
		if entering {
			b.WriteString(n.Literal + n.Info + n.Dest + n.Title + "\n")
		}
		return WalkContinue
	})
	return b.String()
}

func render(doc *Node) string {
	var b strings.Builder
	_ = Render(&b, doc)
	return b.String()
}

// Raw HTML is in the tree for a caller that shows it, and still not in what
// Render writes.
func TestRawHTMLIsInTheTreeAndNotInTheOutput(t *testing.T) {
	doc := Parse([]byte("a <b class=\"x\">c</b>\n\n<div>\n*in*\n</div>\n\n<!-- hidden\nwords -->\n"))
	var inline []string
	for _, n := range collect(doc, RawHTML) {
		inline = append(inline, n.Literal)
	}
	if got := strings.Join(inline, "|"); got != `<b class="x">|</b>` {
		t.Errorf("inline: %q", got)
	}
	blocks := collect(doc, HTMLBlock)
	if len(blocks) != 2 || blocks[0].Literal != "<div>\n*in*\n</div>" || blocks[1].Literal != "<!-- hidden\nwords -->" {
		t.Errorf("blocks: %+v", blocks)
	}
	out := render(doc)
	for _, bad := range []string{"<div", "<b", "hidden", "in*"} {
		if strings.Contains(out, bad) {
			t.Errorf("Render wrote %q: %s", bad, out)
		}
	}
}

// Within its limits ParseLimited reads what Parse reads.
func TestParseLimitedReadsWhatParseReads(t *testing.T) {
	src := "# T\n\na *b* [c](/d \"e\") <https://f.example> `g`\n\n> - x\n>   - [ ] y\n\n| a | b |\n|---|--:|\n| 1 | 2 |\n\n```go\nh\n```\n\n[r] www.i.example\n\n[r]: /j\n"
	doc, cut := ParseLimited([]byte(src), Limits{})
	if cut != (Cut{}) {
		t.Errorf("cut: %+v", cut)
	}
	if got, want := render(doc), ToHTML([]byte(src)); got != want {
		t.Errorf("\n got  %s\n want %s", got, want)
	}
}

// What Parse leaves out because Markdown hides it, ParseLimited keeps.
func TestParseLimitedKeepsWhatMarkdownHides(t *testing.T) {
	doc, _ := ParseLimited([]byte("[a]: /one \"said aloud\"\n[a]: /two\ntext\n\n| h |\n|---|\n| x | y | z |\n| |\n"), Limits{})
	defs := collect(doc, Definition)
	if len(defs) != 1 || defs[0].Literal != "[a]: /one \"said aloud\"\n[a]: /two" {
		t.Errorf("definitions: %+v", defs)
	}
	cells := collect(doc, TableCell)
	if len(cells) != 3 || plainText(cells[1]) != "x | y | z" {
		t.Errorf("%d cells, the first of the body %q", len(cells), plainText(cells[1]))
	}
	// Parse is as it was.
	if defs := collect(Parse([]byte("[a]: /one\n")), Definition); len(defs) != 0 {
		t.Errorf("Parse gave definitions: %+v", defs)
	}
}

func TestParseLimitedDoesNotPadRows(t *testing.T) {
	src := strings.Repeat("|a", 60) + "|\n" + strings.Repeat("|-", 60) + "|\n" + strings.Repeat("|\n", 20000)
	doc, cut := ParseLimited([]byte(src), Limits{Time: time.Minute})
	if n := len(collect(doc, TableCell)); n > 60+20000 || cut != (Cut{}) {
		t.Errorf("%d cells for 20000 empty rows, cut %+v", n, cut)
	}
	if cells := collect(Parse([]byte("|a|b|\n|-|-|\n|x|\n")), TableCell); len(cells) != 4 {
		t.Errorf("Parse gave %d cells, want the row padded to 4 in all", len(cells))
	}
}

func TestParseLimitedCutsAndKeepsTheRest(t *testing.T) {
	long := strings.Repeat("word ", 100)
	for _, c := range []struct {
		name, src string
		lim       Limits
		cut       Cut
		plain     string // in one Plain node
	}{
		{"time", "# a\n\nb *c*\n\n- d\n", Limits{Time: 1}, Cut{Time: true}, "# a\n\nb *c*\n\n- d"},
		{"nodes", "a\n\nb\n\nc\n\nd *e*\n", Limits{Nodes: 4}, Cut{Nodes: true}, "d *e*"},
		{"rows", "|a|\n|-|\n" + strings.Repeat("|b|\n", 20) + "|last|\n", Limits{Nodes: 10}, Cut{Nodes: true}, "|b|\n|last|"},
		{"items", strings.Repeat("- b\n", 20) + "- last\n", Limits{Nodes: 10}, Cut{Nodes: true}, "- b\n- last"},
		{"quotes", "> > > *a*\n", Limits{Depth: 2}, Cut{Depth: true}, "*a*"},
		{"lists", "- - - *a*\n", Limits{Depth: 2}, Cut{Depth: true}, "*a*"},
		{"a long line", "*x*\n" + long + "*a*\n*y*\n", Limits{Run: 200}, Cut{}, long + "*a*"},
	} {
		doc, cut := ParseLimited([]byte(c.src), c.lim)
		if cut != c.cut {
			t.Errorf("%s: cut %+v, want %+v", c.name, cut, c.cut)
		}
		found := false
		for _, n := range collect(doc, Plain) {
			found = found || strings.Contains(n.Literal, c.plain)
		}
		if !found {
			t.Errorf("%s: no Plain node holds %q: %s", c.name, c.plain, render(doc))
		}
	}
}

// The rows after a cut are in the Plain node, each once.
func TestACutTableLosesAndRepeatsNoRow(t *testing.T) {
	var src strings.Builder
	src.WriteString("[r]: /d\n[s]: /d\nwords\n|h|\n|-|\n")
	for k := range 40 {
		fmt.Fprintf(&src, "|row%d.|\n", k)
	}
	doc, cut := ParseLimited([]byte(src.String()), Limits{Nodes: 30})
	all := allText(doc)
	for k := range 40 {
		if n := strings.Count(all, fmt.Sprintf("row%d.", k)); n != 1 {
			t.Errorf("row %d is there %d times", k, n)
		}
	}
	if !cut.Nodes || len(collect(doc, TableRow)) < 3 || len(collect(doc, Plain)) != 1 {
		t.Errorf("cut %+v: %s", cut, render(doc))
	}
}

// A run of inline text past its limits is text: its marks are not read and
// nothing of it is lost.
func TestInlineLimits(t *testing.T) {
	for _, c := range []struct {
		name, src, want string
		lim             Limits
	}{
		{"run", "*a*\n*b* and more", "<p>*a*\n*b* and more</p>\n", Limits{Run: 12}},
		{"emphasis", "*a* *b*", "<p><em>a</em> *b*</p>\n", Limits{Marks: 2}},
		{"brackets", "[a](/b) [c](/d) ![e](/f)", "<p><a href=\"/b\">a</a> [c](/d) ![e](/f)</p>\n", Limits{Marks: 1}},
		{"destination", "[a](/bcdefghijk)", "<p>[a](/bcdefghijk)</p>\n", Limits{Scan: 8}},
		{"tag", `a <b c="defghijk">`, "<p>a &lt;b c=&quot;defghijk&quot;&gt;</p>\n", Limits{Scan: 8}},
		{"autolink", "<https://a.example>", "<p>&lt;https://a.example&gt;</p>\n", Limits{Scan: 8}},
		{"bare URL, never a part of one", "https://a.example/bcdefgh", "<p>https://a.example/bcdefgh</p>\n", Limits{Scan: 20}},
		{"columns", "|a|b|\n|-|-|\n", "<p>|a|b|\n|-|-|</p>\n", Limits{Columns: 1}},
	} {
		doc, _ := ParseLimited([]byte(c.src), c.lim)
		if got := render(doc); got != c.want {
			t.Errorf("%s:\n got  %q\n want %q", c.name, got, c.want)
		}
	}
}

// One definition of a long destination, used many times, does not grow the
// tree without end (cmark's rule).
func TestReferencesDoNotMultiply(t *testing.T) {
	dest := "/" + strings.Repeat("d", 50_000)
	src := "[r]: " + dest + "\n\n" + strings.Repeat("[r]\n\n", 10_000)
	doc, _ := ParseLimited([]byte(src), Limits{Time: time.Minute})
	links := len(collect(doc, Link))
	if total := links * len(dest); links == 0 || total > len(src) {
		t.Errorf("%d links hold %d bytes for %d read", links, total, len(src))
	}
}

func TestPlainRenders(t *testing.T) {
	doc := &Node{Kind: Document, Children: []*Node{{Kind: Plain, Literal: "<b>"}, {Kind: Definition, Literal: "[a]: /b"}}}
	if got := render(doc); got != "<pre><code>&lt;b&gt;</code></pre>\n" {
		t.Errorf("%q", got)
	}
}

// hostile are shapes made to cost more than their size. Each is about
// 2 MiB, what the source viewer reads (less under -race).
func hostile() map[string]string {
	const size = 2 << 20 / raceSlowdown
	fill := func(s string) string { return strings.Repeat(s, size/len(s)) }
	cols := strings.Repeat("|a", size/8) + "|\n" + strings.Repeat("|-", size/8) + "|\n"
	shapes := map[string]string{
		"lazy quote":         "> a\n" + fill("b\n"),
		"lazy item":          "- a\n" + fill("b\n"),
		"lazy quote, deep":   strings.Repeat("> ", 15) + "a\n" + fill("   <\n"),
		"lazy item, deep":    strings.Repeat("- ", 15) + "a\n" + fill("</b\n"),
		"wide padded table":  cols + strings.Repeat("|\n", size/4),
		"64 columns":         strings.Repeat("|a", 64) + "|\n" + strings.Repeat("|-", 64) + "|\n" + fill("|\n"),
		"closers":            fill("a* "),
		"closers, one line":  fill("a** b_ "),
		"closers in runs":    fill(strings.Repeat("a* ", 1300) + "\n\n"),
		"openers":            fill("*a **b "),
		"destinations":       fill("[a](b \""),
		"angle destinations": fill("[a](<b"),
		"parens":             fill("[a]((("),
		"open comments":      fill("a <!-- "),
		"open instructions":  fill("a <?"),
		"open tags":          fill("a <b c=\"d\" "),
		"unbalanced URL":     "https://a.example/" + fill(")"),
		"URLs":               fill("www.a.b/)))))))) "),
		"ticks":              fill("a`b``c```d````e`````f``````g "),
		"brackets":           fill("["),
		"bracket pairs":      fill("[]"),
		"images":             fill("![") + fill("](a)"),
		"links":              fill("[](a)"),
		"at signs":           fill("a@"),
		"entities":           fill("&#"),
		"headings":           fill("#\n"),
		"fences":             fill("```\n```\n"),
		"open fence in item": "- a\n  ```\n" + fill("  b\n"),
		"quotes":             fill(">"),
		"quote lines":        fill(strings.Repeat(">", 40) + "a\n"),
		"items in items":     fill("- "),
		"steps":              fill(strings.Repeat("- ", 20) + "x\n"),
		"definitions":        fill("[a]: b\n"),
		"references":         "[r]: /" + strings.Repeat("d", size/2) + "\n\n" + strings.Repeat("[r] ", size/8),
		"labels":             "[r]: /d\n\n" + fill("[[[[[[[[ x ]]]]]]]] "),
		"one long line":      fill("word "),
		"a long rule":        fill("- "),
		"a long heading":     "# " + fill("a *b* "),
		"dashes":             fill("-"),
		"setext":             fill("a\n-\n"),
		"blank lines":        fill("\n"),
		"tabs":               fill("\t"),
	}
	// Past 64 KiB a line is not read. The same shapes, in paragraphs just
	// under that.
	for name, src := range maps.Clone(shapes) {
		const line = 60 << 10
		if first, _, _ := strings.Cut(src, "\n"); len(first) > line {
			shapes[name+", in runs"] = fill(first[:line] + "\n\n")
		}
	}
	return shapes
}

// The time limit holds for every one of them, and so does the bound on the
// tree.
func TestParseLimitedIsBounded(t *testing.T) {
	lim := Limits{Time: 500 * time.Millisecond, Nodes: 50_000}
	for name, src := range hostile() {
		start := time.Now()
		doc, _ := ParseLimited([]byte(src), lim)
		if d := time.Since(start); d > raceSlowdown*2*lim.Time {
			t.Errorf("%s took %s", name, d)
		}
		// One run of inline text may be read before the count is looked at.
		if n := count(doc); n > lim.Nodes+DefaultLimits.Run {
			t.Errorf("%s: %d nodes", name, n)
		}
	}
}

// The time can run out while a quote's or an item's lines are gathered: each
// line is still in the tree, once.
func TestTimeUpInALazyLineLosesNoLine(t *testing.T) {
	const lines = 200_000 / raceSlowdown
	for _, mark := range []string{"> ", "- "} {
		doc, cut := ParseLimited([]byte(strings.Repeat(mark, 15)+"a\n"+strings.Repeat("   <z\n", lines)), Limits{Time: 50 * time.Millisecond})
		if n := strings.Count(allText(doc), "<z"); n != lines || !cut.Time {
			t.Errorf("%q: %d of %d lines, cut %+v", mark, n, lines, cut)
		}
	}
}

func FuzzParseLimited(f *testing.F) {
	for _, s := range []string{"# a\n", "> - [x] a\n>   b\n", "| a |\n|---|\n| b | c |\n", "[a](b)", "<b>x</b>\n\n<!-- c", "**a _b_ c**", "```\nx\n```", "[a]\n\n[a]: b", "a@b.c www.x.y"} {
		f.Add([]byte(s), uint16(200), uint8(8))
	}
	f.Fuzz(func(t *testing.T, in []byte, nodes uint16, small uint8) {
		n := int(small) + 1
		doc, _ := ParseLimited(in, Limits{Nodes: int(nodes) + 1, Depth: n, Run: 16 * n, Marks: n, Scan: 4 * n, Columns: n})
		if out := render(doc); liveTag.MatchString(out) {
			t.Fatalf("live markup from %q: %s", in, out)
		}
		// Every letter of the input is still in the tree. Not judged: entities,
		// which become other letters; digits, for a list's markers; and the
		// label of "[text][label]", which is in the tree once, in its
		// Definition.
		s := string(in)
		if strings.Contains(s, "&") || strings.Contains(s, "][") {
			return
		}
		got := letters(allText(doc))
		for r, k := range letters(s) {
			if r != 'x' && r != 'X' && got[r] < k { // x: a task box
				t.Fatalf("%q: %d of %q, want %d: %s", in, got[r], r, k, allText(doc))
			}
		}
	})
}

func letters(s string) map[rune]int {
	m := map[rune]int{}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			m[r]++
		}
	}
	return m
}

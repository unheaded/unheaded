// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package markdown

import (
	"io"
	"strconv"
	"strings"
)

// Render writes doc as HTML. Nothing from the input reaches the output
// unescaped.
func Render(w io.Writer, doc *Node) error {
	var b strings.Builder
	renderBlocks(&b, doc.Children, false)
	_, err := io.WriteString(w, b.String())
	return err
}

// ToHTML parses and renders in one step.
func ToHTML(src []byte) string {
	var b strings.Builder
	_ = Render(&b, Parse(src))
	return b.String()
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func esc(b *strings.Builder, s string) { _, _ = escaper.WriteString(b, s) }

func renderBlocks(b *strings.Builder, ns []*Node, tight bool) {
	for _, n := range ns {
		renderBlock(b, n, tight)
	}
}

func renderBlock(b *strings.Builder, n *Node, tight bool) {
	switch n.Kind {
	case Paragraph:
		if tight {
			renderInlines(b, n.Children)
			b.WriteString("\n")
			return
		}
		b.WriteString("<p>")
		renderInlines(b, n.Children)
		b.WriteString("</p>\n")
	case Heading:
		lv := strconv.Itoa(n.Level)
		b.WriteString("<h" + lv)
		if n.ID != "" {
			b.WriteString(` id="`)
			esc(b, n.ID)
			b.WriteString(`"`)
		}
		b.WriteString(">")
		renderInlines(b, n.Children)
		b.WriteString("</h" + lv + ">\n")
	case ThematicBreak:
		b.WriteString("<hr>\n")
	case CodeBlock:
		b.WriteString("<pre><code")
		if lang := strings.Fields(n.Info); len(lang) > 0 {
			b.WriteString(` class="language-`)
			esc(b, lang[0])
			b.WriteString(`"`)
		}
		b.WriteString(">")
		esc(b, n.Literal)
		b.WriteString("</code></pre>\n")
	case BlockQuote:
		b.WriteString("<blockquote>\n")
		renderBlocks(b, n.Children, false)
		b.WriteString("</blockquote>\n")
	case List:
		tag := "ul"
		if n.Ordered {
			tag = "ol"
		}
		b.WriteString("<" + tag)
		if n.Ordered && n.Start != 1 {
			b.WriteString(` start="` + strconv.Itoa(n.Start) + `"`)
		}
		b.WriteString(">\n")
		for _, it := range n.Children {
			renderItem(b, it, n.Tight)
		}
		b.WriteString("</" + tag + ">\n")
	case Table:
		renderTable(b, n)
	case Plain:
		b.WriteString("<pre><code>")
		esc(b, n.Literal)
		b.WriteString("</code></pre>\n")
	case HTMLBlock:
		b.WriteString("<!-- raw HTML omitted -->\n")
	}
}

func renderItem(b *strings.Builder, it *Node, tight bool) {
	b.WriteString("<li>")
	if it.Task != 0 {
		b.WriteString(`<input`)
		if it.Task == 2 {
			b.WriteString(` checked=""`)
		}
		b.WriteString(` disabled="" type="checkbox"> `)
	}
	if len(it.Children) > 0 {
		first := it.Children[0]
		if !(tight && first.Kind == Paragraph) {
			b.WriteString("\n")
		}
		for i, c := range it.Children {
			if tight && c.Kind == Paragraph {
				renderInlines(b, c.Children)
				if i < len(it.Children)-1 {
					b.WriteString("\n")
				}
				continue
			}
			renderBlock(b, c, false)
		}
	}
	b.WriteString("</li>\n")
}

func renderTable(b *strings.Builder, t *Node) {
	b.WriteString("<table>\n")
	body := false
	for i, r := range t.Children {
		if r.Header {
			b.WriteString("<thead>\n")
		} else if !body {
			body = true
			b.WriteString("<tbody>\n")
		}
		b.WriteString("<tr>\n")
		tag := "td"
		if r.Header {
			tag = "th"
		}
		for _, c := range r.Children {
			b.WriteString("<" + tag)
			switch c.Align {
			case AlignLeft:
				b.WriteString(` style="text-align:left"`)
			case AlignCenter:
				b.WriteString(` style="text-align:center"`)
			case AlignRight:
				b.WriteString(` style="text-align:right"`)
			}
			b.WriteString(">")
			renderInlines(b, c.Children)
			b.WriteString("</" + tag + ">\n")
		}
		b.WriteString("</tr>\n")
		if r.Header {
			b.WriteString("</thead>\n")
		}
		if i == len(t.Children)-1 && body {
			b.WriteString("</tbody>\n")
		}
	}
	b.WriteString("</table>\n")
}

func renderInlines(b *strings.Builder, ns []*Node) {
	for _, n := range ns {
		switch n.Kind {
		case Text:
			esc(b, n.Literal)
		case CodeSpan:
			b.WriteString("<code>")
			esc(b, n.Literal)
			b.WriteString("</code>")
		case Emphasis:
			b.WriteString("<em>")
			renderInlines(b, n.Children)
			b.WriteString("</em>")
		case Strong:
			b.WriteString("<strong>")
			renderInlines(b, n.Children)
			b.WriteString("</strong>")
		case Strikethrough:
			b.WriteString("<del>")
			renderInlines(b, n.Children)
			b.WriteString("</del>")
		case Link:
			b.WriteString(`<a href="`)
			if u := urlEscape(n.Dest); !DangerousURL(u) {
				esc(b, u)
			}
			b.WriteString(`"`)
			if n.Title != "" {
				b.WriteString(` title="`)
				esc(b, n.Title)
				b.WriteString(`"`)
			}
			b.WriteString(">")
			renderInlines(b, n.Children)
			b.WriteString("</a>")
		case Image:
			b.WriteString(`<img src="`)
			if u := urlEscape(n.Dest); !DangerousURL(u) {
				esc(b, u)
			}
			b.WriteString(`" alt="`)
			esc(b, literalOf(n))
			b.WriteString(`"`)
			if n.Title != "" {
				b.WriteString(` title="`)
				esc(b, n.Title)
				b.WriteString(`"`)
			}
			b.WriteString(">")
		case HardBreak:
			b.WriteString("<br>\n")
		case SoftBreak:
			b.WriteString("\n")
		case RawHTML:
			b.WriteString("<!-- raw HTML omitted -->")
		}
	}
}

// DangerousURL is goldmark's rule: javascript:, vbscript:, file: and data:
// URLs are not written, except data: images of a few types.
func DangerousURL(u string) bool {
	low := strings.ToLower(strings.TrimSpace(u))
	if strings.HasPrefix(low, "data:image/") {
		v := low[len("data:image/"):]
		for _, ok := range []string{"png;", "gif;", "jpeg;", "webp;"} {
			if strings.HasPrefix(v, ok) {
				return false
			}
		}
		return true
	}
	for _, bad := range []string{"javascript:", "vbscript:", "file:", "data:"} {
		if strings.HasPrefix(low, bad) {
			return true
		}
	}
	return false
}

// urlEscape percent-encodes what may not stand in an href as it is, leaving
// existing escapes and the URL's own punctuation alone.
func urlEscape(u string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(u); i++ {
		c := u[i]
		switch {
		case c == '%' && i+2 < len(u) && ishex(u[i+1]) && ishex(u[i+2]):
			b.WriteByte(c)
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			strings.IndexByte("-._~:/?#[]@!$&'()*+,;=", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

func ishex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

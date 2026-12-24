// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package source is the source viewer's API: one of vor's sheets, raw and
// rendered (GET /api/v1/source).
//
// A sheet can come from an `external` source, which the trust model calls
// possibly poisoned, so its Markdown is hostile input. pkg/markdown reads it
// within limits, and the writer here turns the tree into HTML:
//
//   - The tags and attributes are a fixed list, held by the one function that
//     writes them. Everything else goes through html.EscapeString.
//   - Raw HTML is shown as text, and a comment, which a browser would hide,
//     as a marked block. Nothing a sheet holds is dropped or hidden, but for
//     control and text-direction characters, and those are counted.
//   - A link is followed only for http, https, mailto and an in-page "#".
//     An image is its text and its address: nothing is fetched.
//   - Size, time, depth and the output are bounded. Past a limit the text is
//     shown plain, or the whole sheet raw.
//
// The page checks the tags again (static/source-view.js), and its policy
// allows no inline code and no image.
package source

import (
	"context"
	"crypto/sha256"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"unheaded/pkg/markdown"
)

const (
	maxDoc            = 2 << 20 // bytes of a sheet that is rendered
	maxHTML           = 8 << 20 // bytes of a rendering that is sent
	maxTime           = 2 * time.Second
	maxCached         = 24
	maxCacheBytes     = 32 << 20
	maxDest           = 2000 // bytes of a link that is followed
	maxOutline        = 600
	maxOutlineText    = 200 // characters
	maxSlug           = 80  // characters
	maxFrontMatter    = 200 // lines
	maxInlineDepth    = 32  // emphasis in emphasis; a browser stops at 512 elements
	maxHighlightBlock = 64 << 10
	maxHighlightTotal = 768 << 10

	idPrefix = "md-"
)

const (
	noteLarge     = "This sheet is too large to render. The raw text is shown."
	noteFailed    = "This sheet could not be rendered. The raw text is shown."
	noteNotText   = "This sheet's content is not text. There is nothing to show."
	noteRemoved   = "%d control or text-direction character(s) were removed from the rendered view. The raw view still has them."
	noteInvisible = "%d invisible character(s), such as zero-width spaces, are in this text."
	noteTime      = "Rendering ran out of time. The rest of the sheet is shown as plain text."
	noteNodes     = "This sheet has too many parts to render them all. The rest is shown as plain text."
	noteDeep      = "Lists or quotes nested past the limit are shown as plain text."
	noteOutline   = "The outline shows the first %d headings."
	noteHighlight = "%d code block(s) are not coloured (size limit)."
)

// Highlighter colours one block of code. info is what stands after the
// opening fence. The answer is the code through html.EscapeString with only
// <span class="hl-..."> around parts of it, or false to leave it plain. An
// answer that is anything else is not used.
type Highlighter func(info, code string) (string, bool)

// Heading is one line of the outline.
type Heading struct {
	Level int    `json:"level"`
	ID    string `json:"id"`
	Text  string `json:"text"`
}

// Result is a rendered sheet. It is shared with the cache: do not change it.
type Result struct {
	HTML    *string // nil: show the raw text
	Outline []Heading
	Notes   []string // plain sentences for the reader

	timedOut bool
}

func unrendered(note string) Result { return Result{Outline: []Heading{}, Notes: []string{note}} }

type limits struct {
	doc, html, cache int
	time             time.Duration
}

// Renderer renders sheets, one at a time, and keeps the last few. Safe for
// concurrent use.
type Renderer struct {
	highlight Highlighter
	lim       limits

	turn chan struct{} // holds one while rendering: a sheet can cost a second and 100 MB

	mu    sync.Mutex
	cache []cacheEntry // the last used first
}

type cacheKey struct {
	sum       [sha256.Size]byte
	highlight bool // the same text is another rendering with colours
}

type cacheEntry struct {
	key cacheKey
	res Result
}

// NewRenderer returns a Renderer. With a nil highlighter all code is plain.
func NewRenderer(h Highlighter) *Renderer {
	return &Renderer{highlight: h, turn: make(chan struct{}, 1), lim: limits{doc: maxDoc, html: maxHTML, cache: maxCacheBytes, time: maxTime}}
}

func cacheKeyOf(src string, highlight bool) cacheKey {
	return cacheKey{sha256.Sum256([]byte(src)), highlight}
}

// Render renders one sheet. highlight false keeps the highlighter away from
// the text: the caller says so for a sheet that is not from a trusted source.
// Once ctx is over nobody waits for the sheet: it is not rendered, and the
// Result is empty.
func (r *Renderer) Render(ctx context.Context, src string, highlight bool) Result {
	if len(src) > r.lim.doc {
		return unrendered(noteLarge)
	}
	key := cacheKeyOf(src, highlight)
	if res := r.cached(key); res != nil {
		return *res
	}
	select {
	case r.turn <- struct{}{}:
		defer func() { <-r.turn }()
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return Result{}
	}
	if res := r.cached(key); res != nil {
		return *res
	}
	res := r.render(src, highlight)
	if !res.timedOut { // a slow moment must not stick
		r.keep(key, res)
	}
	return res
}

func (r *Renderer) cached(key cacheKey) *Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.cache, func(e cacheEntry) bool { return e.key == key })
	if i < 0 {
		return nil
	}
	hit := r.cache[i]
	copy(r.cache[1:i+1], r.cache[:i])
	r.cache[0] = hit
	return &hit.res
}

func (r *Renderer) keep(key cacheKey, res Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache = slices.Insert(r.cache, 0, cacheEntry{key, res})
	size := 0
	for i, e := range r.cache {
		if e.res.HTML != nil {
			size += len(*e.res.HTML)
		}
		if i == maxCached || i > 0 && size > r.lim.cache {
			r.cache = slices.Delete(r.cache, i, len(r.cache))
			return
		}
	}
}

func (r *Renderer) render(src string, highlight bool) Result {
	w := &writer{deadline: time.Now().Add(r.lim.time), max: r.lim.html, ids: map[string]int{}, outline: []Heading{}}
	if highlight {
		w.highlight = r.highlight
	}
	src = strings.ToValidUTF8(src, "\ufffd")
	src = w.clean(strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n"))
	front, body := frontMatter(src)
	if front != "" {
		w.open("details", "class", "md-front")
		w.open("summary")
		w.text("Front matter")
		w.close("summary")
		w.plain("", front)
		w.close("details")
	}
	doc, cut := markdown.ParseLimited([]byte(body), markdown.Limits{Time: r.lim.time})
	w.blocks(doc.Children, false)
	if w.full {
		return unrendered(noteLarge)
	}

	out := strings.TrimSpace(w.b.String())
	res := Result{HTML: &out, Outline: w.outline, Notes: []string{}, timedOut: cut.Time || w.late}
	note := func(when bool, format string, args ...any) {
		if when {
			res.Notes = append(res.Notes, fmt.Sprintf(format, args...))
		}
	}
	note(w.removed > 0, noteRemoved, w.removed)
	n := countInvisible(out)
	note(n > 0, noteInvisible, n)
	note(cut.Time, noteTime)
	note(cut.Nodes, noteNodes)
	note(cut.Depth, noteDeep)
	note(w.headings > maxOutline, noteOutline, maxOutline)
	note(w.uncoloured > 0, noteHighlight, w.uncoloured)
	return res
}

var (
	yamlKey   = regexp.MustCompile(`(?m)^[A-Za-z_][\w .-]*:(?:\s|$)`)
	fenceLine = regexp.MustCompile("(?m)^ {0,3}(?:`{3}|~{3})")
)

// frontMatter splits off the YAML that a sheet opens with: a first line
// "---", a few lines with a key among them and no code fence, and a line
// "---".
func frontMatter(src string) (front, body string) {
	first, rest, _ := strings.Cut(src, "\n")
	if strings.TrimRight(first, " \t") != "---" {
		return "", src
	}
	at := 0
	for range maxFrontMatter + 1 {
		line, _, more := strings.Cut(rest[at:], "\n")
		if strings.TrimRight(line, " \t") == "---" {
			front = strings.TrimSuffix(rest[:at], "\n")
			if !yamlKey.MatchString(front) || fenceLine.MatchString(front) {
				return "", src
			}
			return front, strings.TrimPrefix(rest[at+len(line):], "\n")
		}
		if !more {
			break
		}
		at += len(line) + 1
	}
	return "", src
}

// hidden reports the characters that are taken out: controls, and those that
// change the direction of the text around them (CVE-2021-42574) or spell
// words nobody sees (the Unicode tags).
func hidden(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r < 0x20, r >= 0x7f && r <= 0x9f, r == 0x061c, r == 0x200e || r == 0x200f, r >= 0x202a && r <= 0x202e,
		r >= 0x2066 && r <= 0x2069, r == 0xfeff, r >= 0xe0000 && r <= 0xe007f:
		return true
	}
	return false
}

// countInvisible counts the characters that draw nothing and are not taken
// out: some scripts need a few. The two joiners and the variation selectors
// of ordinary emoji are not counted.
func countInvisible(s string) (n int) {
	for _, r := range s {
		switch {
		case r < 0xad, r == 0x200c, r == 0x200d, r >= 0xfe00 && r <= 0xfe0f:
		case r == 0x2800, unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) &&
			!unicode.Is(unicode.Prepended_Concatenation_Mark, r):
			n++
		}
	}
	return n
}

// tags and attrs are all the markup there is. static/source-view.js has the
// same two lists, and a test compares them.
var (
	tags = set("p br hr h1 h2 h3 h4 h5 h6 a strong em del code pre blockquote ul ol li " +
		"table thead tbody tr th td div span details summary")
	attrs = set("href id class rel title start")
)

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

// writer writes the HTML. Only open, close and coloured write markup.
type writer struct {
	b    strings.Builder
	max  int
	full bool // the output reached max; it is not used

	removed  int            // hidden characters taken out
	ids      map[string]int // the ids given, and the last number put behind each
	outline  []Heading
	headings int

	highlight   Highlighter
	deadline    time.Time
	late        bool // colours were left off for want of time
	highlighted int  // bytes
	uncoloured  int  // blocks
}

func (w *writer) raw(s string) {
	if w.full = w.full || w.max > 0 && w.b.Len()+len(s) > w.max; !w.full {
		w.b.WriteString(s)
	}
}

// open writes a tag; attributes come as name, value. A name that is not on
// the lists is a fault in this file and stops the rendering.
func (w *writer) open(tag string, attributes ...string) {
	if !tags[tag] {
		panic("source: tag " + tag)
	}
	w.raw("<" + tag)
	for i := 0; i+1 < len(attributes); i += 2 {
		if !attrs[attributes[i]] {
			panic("source: attribute " + attributes[i])
		}
		w.raw(" " + attributes[i] + `="` + html.EscapeString(w.clean(attributes[i+1])) + `"`)
	}
	w.raw(">")
}

func (w *writer) close(tag string) { w.raw("</" + tag + ">") }

func (w *writer) text(s string) { w.raw(html.EscapeString(w.clean(s))) }

// clean takes the hidden characters out. The sheet is cleaned once as a
// whole; again here, for those that were written as entities.
func (w *writer) clean(s string) string {
	if strings.IndexFunc(s, hidden) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		if hidden(r) {
			w.removed++
			return -1
		}
		return r
	}, s)
}

// span writes text in a span of one class.
func (w *writer) span(class, s string) {
	w.open("span", "class", class)
	w.text(s)
	w.close("span")
}

// plain writes text as it is, in a block.
func (w *writer) plain(class, s string) {
	if class == "" {
		w.open("pre")
	} else {
		w.open("pre", "class", class)
	}
	w.open("code")
	w.text(s)
	w.close("code")
	w.close("pre")
	w.raw("\n")
}

// blocks writes block nodes; a tight list's paragraphs go without <p>.
func (w *writer) blocks(ns []*markdown.Node, tight bool) {
	for _, n := range ns {
		if w.full {
			return
		}
		switch n.Kind {
		case markdown.Paragraph:
			if tight {
				w.inlines(n.Children, false, 0)
			} else {
				w.wrap("p", n.Children, false, 0)
			}
			w.raw("\n")
		case markdown.Heading:
			w.heading(n)
		case markdown.ThematicBreak:
			w.open("hr")
			w.raw("\n")
		case markdown.CodeBlock:
			w.code(n)
		case markdown.BlockQuote:
			w.open("blockquote")
			w.raw("\n")
			w.blocks(n.Children, false)
			w.close("blockquote")
			w.raw("\n")
		case markdown.List:
			w.list(n)
		case markdown.Table:
			w.table(n)
		case markdown.HTMLBlock:
			class := "md-plain"
			if strings.HasPrefix(strings.TrimLeft(n.Literal, " "), "<!--") {
				class = "md-plain md-comment"
			}
			w.plain(class, n.Literal)
		default: // Plain, Definition, and any kind this file does not know
			w.plain("md-plain", n.Literal)
		}
	}
}

func (w *writer) heading(n *markdown.Node) {
	text := strings.TrimSpace(w.clean(plainText(n)))
	id := w.id(text)
	if w.headings++; w.headings <= maxOutline {
		w.outline = append(w.outline, Heading{Level: n.Level, ID: id, Text: firstRunes(text, maxOutlineText)})
	}
	tag := "h" + strconv.Itoa(n.Level)
	w.open(tag, "id", id)
	w.inlines(n.Children, false, 0)
	w.open("a", "class", "md-anchor", "href", "#"+id, "rel", rel)
	w.text("#")
	w.close("a")
	w.close(tag)
	w.raw("\n")
}

// id is a heading's id: GitHub's slug behind the prefix, with a number
// when the sheet has it already.
func (w *writer) id(text string) string {
	base := slug(text)
	if base == "" {
		base = "section"
	}
	id, n := base, w.ids[base]
	for {
		if _, taken := w.ids[id]; !taken {
			break
		}
		n++
		id = base + "-" + strconv.Itoa(n)
	}
	w.ids[base], w.ids[id] = n, 0
	return idPrefix + id
}

// slug is GitHub's anchor for a heading: lower case, punctuation dropped,
// a space a hyphen.
func slug(text string) string {
	return firstRunes(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' || r == '-':
			return r
		case unicode.IsSpace(r):
			return '-'
		}
		return -1
	}, strings.ToLower(strings.TrimSpace(text))), maxSlug)
}

func firstRunes(s string, n int) string {
	for i := range s {
		if n--; n < 0 {
			return s[:i]
		}
	}
	return s
}

// plainText is what a reader sees of n, without marks.
func plainText(n *markdown.Node) string {
	var b strings.Builder
	markdown.Walk(n, func(c *markdown.Node, entering bool) markdown.WalkStatus {
		switch {
		case !entering:
		case c.Kind == markdown.SoftBreak || c.Kind == markdown.HardBreak:
			b.WriteByte(' ')
		default:
			b.WriteString(c.Literal)
		}
		return markdown.WalkContinue
	})
	return b.String()
}

func (w *writer) code(n *markdown.Node) {
	code := w.clean(strings.TrimSuffix(n.Literal, "\n"))
	w.open("div", "class", "md-code")
	w.open("div", "class", "md-code-head") // the page puts its Copy button here
	w.span("md-lang", n.Info)
	w.close("div")
	w.open("pre")
	w.open("code")
	w.raw(w.coloured(code, n.Info))
	w.close("code")
	w.close("pre")
	w.close("div")
	w.raw("\n")
}

// coloured is code as HTML, with the highlighter's spans when it may and
// can.
func (w *writer) coloured(code, info string) string {
	plain := html.EscapeString(code)
	if w.highlight == nil || info == "" {
		return plain
	}
	late := !time.Now().Before(w.deadline)
	if late || len(code) > maxHighlightBlock || w.highlighted+len(code) > maxHighlightTotal {
		w.late = w.late || late
		w.uncoloured++
		return plain
	}
	w.highlighted += len(code)
	if out, ok := tryHighlight(w.highlight, info, code); ok && onlySpans(out, plain) {
		return out
	}
	return plain
}

// tryHighlight: a fault in a lexer costs the colours, not the sheet.
func tryHighlight(h Highlighter, info, code string) (out string, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return h(info, code)
}

var hlSpan = regexp.MustCompile(`^<span class="hl-[a-z0-9]+">`)

// onlySpans reports whether out is plain with balanced hl- spans in it and
// nothing else.
func onlySpans(out, plain string) bool {
	const end = "</span>"
	depth := 0
	for {
		text, _, more := strings.Cut(out, "<")
		if !strings.HasPrefix(plain, text) {
			return false
		}
		plain, out = plain[len(text):], out[len(text):]
		if !more {
			return depth == 0 && plain == ""
		}
		if strings.HasPrefix(out, end) {
			depth--
			out = out[len(end):]
		} else {
			tag := hlSpan.FindString(out)
			if tag == "" {
				return false
			}
			depth++
			out = out[len(tag):]
		}
		if depth < 0 || depth > maxInlineDepth {
			return false
		}
	}
}

func (w *writer) list(n *markdown.Node) {
	if len(n.Children) == 0 {
		return
	}
	tag := "ul"
	if n.Ordered {
		tag = "ol"
	}
	if n.Ordered && n.Start != 1 {
		w.open(tag, "start", strconv.Itoa(n.Start))
	} else {
		w.open(tag)
	}
	w.raw("\n")
	for _, item := range n.Children {
		switch item.Task {
		case 0:
			w.open("li")
		case 2:
			w.open("li", "class", "md-task-item")
			w.span("md-task md-done", "x")
			w.raw(" ")
		default:
			w.open("li", "class", "md-task-item")
			w.span("md-task", "")
			w.raw(" ")
		}
		w.blocks(item.Children, n.Tight)
		w.close("li")
		w.raw("\n")
	}
	w.close(tag)
	w.raw("\n")
}

func (w *writer) table(n *markdown.Node) {
	w.open("div", "class", "md-table")
	w.open("table")
	w.raw("\n")
	inBody := false
	for _, row := range n.Children {
		cell := "td"
		if row.Header {
			cell = "th"
			w.open("thead")
		} else if !inBody {
			inBody = true
			w.open("tbody")
			w.raw("\n")
		}
		w.open("tr")
		for _, c := range row.Children {
			switch c.Align {
			case markdown.AlignLeft:
				w.open(cell, "class", "md-al-l")
			case markdown.AlignCenter:
				w.open(cell, "class", "md-al-c")
			case markdown.AlignRight:
				w.open(cell, "class", "md-al-r")
			default:
				w.open(cell)
			}
			w.inlines(c.Children, false, 0)
			w.close(cell)
		}
		w.close("tr")
		if row.Header {
			w.close("thead")
		}
		w.raw("\n")
	}
	if inBody {
		w.close("tbody")
	}
	w.close("table")
	w.close("div")
	w.raw("\n")
}

// wrap writes inline nodes in a tag. Past the depth a browser's parser can
// take, the text stays and the tag goes.
func (w *writer) wrap(tag string, ns []*markdown.Node, inLink bool, depth int) {
	if depth > maxInlineDepth {
		w.inlines(ns, inLink, depth)
		return
	}
	w.open(tag)
	w.inlines(ns, inLink, depth)
	w.close(tag)
}

// inlines writes inline nodes. In a link's text a link is text.
func (w *writer) inlines(ns []*markdown.Node, inLink bool, depth int) {
	for _, n := range ns {
		if w.full {
			return
		}
		switch n.Kind {
		case markdown.CodeSpan:
			w.open("code")
			w.text(n.Literal)
			w.close("code")
		case markdown.Emphasis:
			w.wrap("em", n.Children, inLink, depth+1)
		case markdown.Strong:
			w.wrap("strong", n.Children, inLink, depth+1)
		case markdown.Strikethrough:
			w.wrap("del", n.Children, inLink, depth+1)
		case markdown.Link:
			w.link(n, inLink, depth+1)
		case markdown.Image:
			w.image(n, depth+1)
		case markdown.HardBreak:
			w.open("br")
			w.raw("\n")
		case markdown.SoftBreak:
			w.raw("\n")
		default: // Text, RawHTML, and any kind this file does not know
			w.text(n.Literal)
		}
	}
}

const rel = "noopener noreferrer"

type linkKind int

const (
	linkBlocked  linkKind = iota // shown, with its address
	linkFollow                   // http, https, mailto
	linkAnchor                   // in this sheet
	linkRelative                 // a path; the viewer has no tree to find it in
	linkEmpty
)

var (
	scheme  = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*):`)
	webLink = regexp.MustCompile(`^(?i:https?)://[^\s/\\?#]`)
)

// classify says what a link's destination is, and the address to use. Only
// a scheme that is on the list is followed.
func classify(dest string) (linkKind, string) {
	d := strings.TrimSpace(dest)
	switch {
	case d == "":
		return linkEmpty, ""
	case len(d) > maxDest, strings.IndexFunc(d, func(r rune) bool { return unicode.IsSpace(r) || hidden(r) }) >= 0:
		return linkBlocked, d
	case d[0] == '#':
		name := d[1:]
		if s, err := url.PathUnescape(name); err == nil {
			name = s
		}
		return linkAnchor, "#" + idPrefix + slug(name)
	}
	m := scheme.FindStringSubmatch(d)
	switch {
	case m == nil && (strings.HasPrefix(d, "//") || d[0] == '\\'):
		return linkBlocked, d // it would take the page's scheme
	case m == nil:
		return linkRelative, d
	case webLink.MatchString(d), strings.EqualFold(m[1], "mailto") && strings.Contains(d, "@"):
		return linkFollow, d
	}
	return linkBlocked, d
}

func (w *writer) link(n *markdown.Node, inLink bool, depth int) {
	kind, href := classify(n.Dest)
	if depth > maxInlineDepth {
		w.inlines(n.Children, true, depth)
		w.text(" " + n.Dest + " " + n.Title)
		return
	}
	if n.AutoLink && (inLink || kind != linkFollow) {
		// <address>: its text is the address.
		if kind == linkFollow {
			w.inlines(n.Children, true, depth)
		} else {
			w.text("<" + n.Dest + ">")
		}
		return
	}
	follow := !inLink && (kind == linkFollow || kind == linkAnchor)
	switch {
	case follow && n.Title != "":
		w.open("a", "href", href, "rel", rel, "title", n.Title)
	case follow:
		w.open("a", "href", href, "rel", rel)
	case kind == linkRelative && !inLink:
		w.open("span", "class", "md-nolink", "title", href)
	default:
		w.open("span", "class", "md-nolink")
	}
	if len(n.Children) > 0 {
		w.inlines(n.Children, true, depth)
	} else if follow || kind == linkRelative {
		w.text(strings.TrimSpace(n.Dest))
	}
	if follow {
		w.close("a")
		return
	}
	w.close("span")
	title := ""
	if n.Title != "" {
		title = " " + n.Title
	}
	switch {
	case kind == linkBlocked:
		w.raw(" ")
		w.span("md-blocked", "[link not followed: "+href+title+"]")
	case inLink && kind != linkEmpty:
		w.raw(" ")
		w.span("md-dest", strings.TrimSpace(n.Dest)+title)
	case title != "":
		w.raw(" ")
		w.span("md-dest", n.Title)
	}
}

// image names an image: its text, its address and its title. It is never
// fetched, and not a link.
func (w *writer) image(n *markdown.Node, depth int) {
	name, where := "image", strings.TrimSpace(n.Dest+" "+n.Title)
	if len(n.Children) > 0 {
		name = "image: "
	}
	if depth > maxInlineDepth {
		w.text(name)
		w.inlines(n.Children, true, depth)
		w.text(" " + where)
		return
	}
	w.open("span", "class", "md-image")
	w.text(name)
	w.inlines(n.Children, true, depth)
	w.close("span")
	if where != "" {
		w.raw(" ")
		w.span("md-dest", where)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package source

import (
	"context"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"unheaded/cmd/zhen-app/internal/web"
)

// The tests write the allow-list out again: a tag added to the renderer's
// own list must be added here on purpose.
var (
	testTags = strings.Fields("p br hr h1 h2 h3 h4 h5 h6 a strong em del code pre blockquote ul ol li " +
		"table thead tbody tr th td div span details summary")
	testAttrs = map[string]*regexp.Regexp{
		"href":  regexp.MustCompile(`(?i)^(?:https?://[^\s/\\?#]\S*|mailto:\S+@\S*|#md-[\p{L}\p{N}_-]*)$`),
		"id":    regexp.MustCompile(`^md-[\p{L}\p{N}_-]+$`),
		"class": regexp.MustCompile(`^(?:md-[a-z-]+|hl-[a-z0-9]+)(?: md-[a-z-]+)*$`),
		"rel":   regexp.MustCompile(`^noopener noreferrer$`),
		"title": regexp.MustCompile(`(?s)^.*$`),
		"start": regexp.MustCompile(`^[0-9]+$`),
	}
)

// page is a rendering as a browser would see it.
type page struct {
	html, text string
	tags       []string
	ids, hrefs []string
}

func (p page) count(tag string) (n int) {
	for _, t := range p.tags {
		if t == tag {
			n++
		}
	}
	return n
}

// audit reads out and returns the first thing in it that is outside the
// allow-list, or "".
func audit(out string) (p page, bad string) {
	p.html = out
	var text strings.Builder
	var stack []string
	seen := map[string]bool{}
	z := xhtml.NewTokenizer(strings.NewReader(out))
	for {
		kind := z.Next()
		tok := z.Token()
		switch kind {
		case xhtml.ErrorToken:
			if z.Err() != io.EOF {
				return p, z.Err().Error()
			}
			if len(stack) > 0 {
				return p, fmt.Sprintf("left open: %v", stack)
			}
			p.text = text.String()
			return p, reparsed(out)
		case xhtml.TextToken:
			text.WriteString(tok.Data)
			for _, r := range tok.Data {
				if hidden(r) {
					return p, fmt.Sprintf("the character %U", r)
				}
			}
		case xhtml.EndTagToken:
			if len(stack) == 0 || stack[len(stack)-1] != tok.Data {
				return p, fmt.Sprintf("</%s> inside %v", tok.Data, stack)
			}
			stack = stack[:len(stack)-1]
		case xhtml.StartTagToken:
			p.tags = append(p.tags, tok.Data)
			if !slices.Contains(testTags, tok.Data) {
				return p, "tag " + tok.Data
			}
			rel := false
			for _, a := range tok.Attr {
				if re := testAttrs[a.Key]; re == nil || !re.MatchString(a.Val) {
					return p, fmt.Sprintf("attribute %s=%q on %s", a.Key, a.Val, tok.Data)
				}
				switch a.Key {
				case "id":
					if seen[a.Val] {
						return p, "a second id " + a.Val
					}
					seen[a.Val] = true
					p.ids = append(p.ids, a.Val)
				case "href":
					if tok.Data != "a" {
						return p, "href on " + tok.Data
					}
					p.hrefs = append(p.hrefs, a.Val)
				case "rel":
					rel = true
				}
			}
			if tok.Data == "a" && (!rel || slices.Contains(stack, "a")) {
				return p, fmt.Sprintf("a link without rel, or in a link: %s", tok)
			}
			if tok.Data != "br" && tok.Data != "hr" {
				stack = append(stack, tok.Data)
			}
		default: // a comment, a doctype, <x/>
			return p, fmt.Sprintf("%s: %s", kind, tok)
		}
	}
}

// reparsed builds the document as a browser does, which moves and adds
// elements, and names an element that is then not allowed.
func reparsed(out string) (bad string) {
	nodes, err := xhtml.ParseFragment(strings.NewReader(out), &xhtml.Node{Type: xhtml.ElementNode, Data: "article", DataAtom: atom.Article})
	if err != nil {
		return err.Error()
	}
	var visit func(*xhtml.Node)
	visit = func(n *xhtml.Node) {
		if n.Type != xhtml.TextNode && (n.Type != xhtml.ElementNode || n.Namespace != "" || !slices.Contains(testTags, n.Data)) {
			bad = fmt.Sprintf("in the document: %q", n.Data)
		}
		for c := range n.ChildNodes() {
			visit(c)
		}
	}
	for _, n := range nodes {
		visit(n)
	}
	return bad
}

// fakeHighlight colours the word "echo" and "print", in any language but
// "none".
func fakeHighlight(info, code string) (string, bool) {
	if info == "none" {
		return "", false
	}
	out := html.EscapeString(code)
	for _, w := range []string{"echo", "print"} {
		out = strings.ReplaceAll(out, w, `<span class="hl-k">`+w+`</span>`)
	}
	return out, true
}

// patient is a renderer whose time does not run out in a test.
func patient() *Renderer {
	r := NewRenderer(fakeHighlight)
	r.lim.time = time.Minute
	return r
}

// look renders src, and fails the test on anything outside the allow-list.
func look(t *testing.T, src string) (page, Result) {
	t.Helper()
	res := patient().Render(context.Background(), src, true)
	if res.HTML == nil {
		t.Fatalf("not rendered: %v", res.Notes)
	}
	p, bad := audit(*res.HTML)
	if bad != "" {
		t.Fatalf("%s\n in  %.300q\n out %.900s", bad, src, *res.HTML)
	}
	return p, res
}

func has(t *testing.T, p page, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(p.html, w) {
			t.Errorf("no %s in\n%s", w, p.html)
		}
	}
}

func hasNot(t *testing.T, p page, bads ...string) {
	t.Helper()
	for _, b := range bads {
		if strings.Contains(p.html, b) {
			t.Errorf("%s in\n%s", b, p.html)
		}
	}
}

// What a sheet looks like.

func TestHeadingsGetPrefixedUniqueIDsAndAnOutline(t *testing.T) {
	p, res := look(t, "# Title\n\n## Title\n\nSetext\n------\n\n# Title 1\n\n# !\n\n# Öl *und* `Gas`\n")
	has(t, p, `<h1 id="md-title">Title`, `<h2 id="md-title-1">Title`)
	want := []Heading{
		{1, "md-title", "Title"}, {2, "md-title-1", "Title"}, {2, "md-setext", "Setext"},
		{1, "md-title-1-1", "Title 1"}, {1, "md-section", "!"}, {1, "md-öl-und-gas", "Öl und Gas"},
	}
	if !slices.Equal(res.Outline, want) {
		t.Errorf("outline %+v", res.Outline)
	}
	// A number that a heading of its own has is not given again.
	if q, _ := look(t, "# T 1\n# T\n# T\n"); !slices.Equal(q.ids, []string{"md-t-1", "md-t", "md-t-2"}) {
		t.Errorf("%v", q.ids)
	}
	var ids []string
	for _, h := range res.Outline {
		ids = append(ids, h.ID)
	}
	if !slices.Equal(ids, p.ids) {
		t.Errorf("the outline names %v, the page has %v", ids, p.ids)
	}
}

func TestTheOutlineIsBounded(t *testing.T) {
	p, res := look(t, strings.Repeat("# "+strings.Repeat("é", 300)+"\n", maxOutline+5))
	if len(res.Outline) != maxOutline || len(p.ids) != maxOutline+5 {
		t.Errorf("%d in the outline, %d headings", len(res.Outline), len(p.ids))
	}
	if n := len([]rune(res.Outline[0].Text)); n != 200 {
		t.Errorf("a heading of %d characters in the outline", n)
	}
	if !slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "outline") }) {
		t.Errorf("no note says the outline was cut: %v", res.Notes)
	}
}

func TestInlineMarks(t *testing.T) {
	p, _ := look(t, "**bold** *em* ~~gone~~ `co<de>` line  \nbreak\nset max_open_files and min_free_kbytes")
	has(t, p, "<strong>bold</strong>", "<em>em</em>", "<del>gone</del>", "<code>co&lt;de&gt;</code>", "<br>")
	if p.count("em") != 1 {
		t.Error("snake_case was read as emphasis")
	}
}

func TestFencedCode(t *testing.T) {
	p, _ := look(t, "```python\nprint(\"<b>\")\n```")
	has(t, p, `<span class="md-lang">python</span>`, `<span class="hl-k">print</span>`, "&lt;b&gt;")
	if strings.Contains(p.text, "\n\n\n") || !strings.Contains(p.html, `)</code>`) {
		t.Errorf("the block ends with a line of its own: %s", p.html)
	}
	p, _ = look(t, "```none\necho a < b\n```\n\n```\necho\n```\n\n    echo\n")
	hasNot(t, p, "hl-")
	has(t, p, "echo a &lt; b")
	p, _ = look(t, "```\nunclosed <script>\n# still code")
	if p.count("h1") != 0 || !strings.Contains(p.text, "# still code") {
		t.Errorf("unclosed fence: %s", p.html)
	}
	p, _ = look(t, "````md\n```\ninner\n```\n````\nafter")
	if p.count("pre") != 1 {
		t.Errorf("a longer fence: %s", p.html)
	}
	has(t, p, "<p>after</p>")
	p, _ = look(t, "```\"><script>alert(1)</script> "+strings.Repeat("i", 400)+"\nx\n```")
	if !strings.Contains(p.text, "alert(1)") || !strings.Contains(p.text, strings.Repeat("i", 400)) {
		t.Errorf("the info string: %s", p.html)
	}
}

func TestLists(t *testing.T) {
	p, _ := look(t, "- one\n  ```\n  x\n  ```\n  after\n- two\n")
	hasNot(t, p, "<p>")
	if p.count("li") != 2 || strings.Index(p.html, "<pre>") > strings.Index(p.html, "two") {
		t.Errorf("code left its item: %s", p.html)
	}
	if p, _ = look(t, "1. a\n\n   b\n2. c"); p.count("p") != 3 {
		t.Errorf("a loose list: %s", p.html)
	}
	p, _ = look(t, "3. three\n4. four\n\n- [x] done\n- [ ] todo")
	has(t, p, `<ol start="3">`, `<span class="md-task md-done">x</span> done`, `<span class="md-task"></span> todo`, `<li class="md-task-item">`)
	if p, _ = look(t, "- a\n  - b\n\n  - c\n- d"); p.count("li") != 4 || p.count("ul") != 2 {
		t.Errorf("a nested list: %s", p.html)
	}
}

func TestTables(t *testing.T) {
	p, _ := look(t, "| a | b | c | d |\n|---|:-:|:--|--:|\n| `x|y` | 2 |\nwrapped\n\nafter")
	has(t, p, `<div class="md-table"><table>`, "<th>a</th>", `<th class="md-al-c">b</th>`, `<th class="md-al-l">c</th>`,
		`<th class="md-al-r">d</th>`, "<td><code>x|y</code></td>", "<td>wrapped</td>", "<p>after</p>")
	if p, _ = look(t, "| a | b |\n|---|---|\n| one | two | three |"); !strings.Contains(p.text, "three") {
		t.Errorf("a cell too many is lost: %s", p.html)
	}
}

func TestQuoteAndRule(t *testing.T) {
	p, _ := look(t, "> quoted\n> more\n\n---\n")
	has(t, p, "<blockquote>", "<hr>")
}

func TestFrontMatter(t *testing.T) {
	p, _ := look(t, "---\ntitle: <x>\n---\n# Body")
	if !strings.HasPrefix(p.html, `<details class="md-front"><summary>Front matter</summary><pre><code>title: &lt;x&gt;</code></pre>`+"\n</details>") {
		t.Errorf("%s", p.html)
	}
	has(t, p, `<h1 id="md-body">`)
	tildes := strings.Repeat("~", 3)
	for name, src := range map[string]string{
		"unclosed":         "---\ntitle: x\n\n# Body\n",
		"no key":           "---\nwords\n---\n",
		"holds a fence":    "---\nk: v\n```\nx\n```\n---\n",
		"holds another":    "---\nk: v\n" + tildes + "\nx\n" + tildes + "\n---\n",
		"not at the start": "a\n\n---\ntitle: x\n---\n",
		"too long":         "---\n" + strings.Repeat("k: v\n", maxFrontMatter+1) + "---\n",
	} {
		p, _ := look(t, src)
		if p.count("details") != 0 {
			t.Errorf("%s: folded away: %.200s", name, p.html)
		}
		if strings.Contains(src, "title: x") && !strings.Contains(p.text, "title: x") {
			t.Errorf("%s: lost: %s", name, p.html)
		}
	}
	if p, _ := look(t, "a\n\n---\n\nb\n"); p.count("hr") != 1 {
		t.Errorf("a rule after a blank line: %s", p.html)
	}
}

// Links.

func TestAllowedLinksAreFollowed(t *testing.T) {
	for _, dest := range []string{
		"https://ok.example/p?q=1", "http://ok.example", "mailto:me@ok.example", "HTTPS://OK.example/x",
	} {
		p, _ := look(t, "["+"t]("+dest+` "tip")`)
		if !slices.Equal(p.hrefs, []string{dest}) {
			t.Errorf("%s: %s", dest, p.html)
		}
		has(t, p, `rel="noopener noreferrer"`, `title="tip"`, ">t</a>")
	}
	p, _ := look(t, "[a][r] <https://b.example> www.c.example d@e.example\n\n[r]: https://a.example")
	if want := []string{"https://a.example", "https://b.example", "http://www.c.example", "mailto:d@e.example"}; !slices.Equal(p.hrefs, want) {
		t.Errorf("%v", p.hrefs)
	}
	p, _ = look(t, "see https://a.example/x). And http:// alone.")
	if !slices.Equal(p.hrefs, []string{"https://a.example/x"}) {
		t.Errorf("bare URLs: %s", p.html)
	}
}

func TestEveryOtherDestinationIsTextNotALink(t *testing.T) {
	for _, dest := range []string{
		"javascript:alert(1)", "JaVaScRiPt:alert(1)", "java\tscript:alert(1)", "vbscript:x", "javascript:alert(1)//a@b.example",
		"data:text/html,<script>x</script>", "data:image/png;base64,AAAA", "file:///etc/passwd", "//evil.example/x",
		`\\evil.example\x`, "https:evil.example", "https:/evil.example", `https:\\evil.example`, "http://", "ftp://x.example",
		"../other.md", "/etc/passwd", "x.md#frag", "&#106;avascript:alert(1)", "javascript&colon;alert(1)",
		"java&#9;script:alert(1)", "java&#1;script:alert(1)", " javascript:alert(1)", "blob:https://x.example/1",
		"view-source:https://x.example", "&#1;https://x.example", "mailto:nobody",
		"https://x.example/" + strings.Repeat("a", maxDest),
	} {
		p, _ := look(t, fmt.Sprintf("[t](%s) and <%s> and ![i](%s) and [r]\n\n[r]: %s\n", dest, dest, dest, dest))
		if p.count("a") != 0 {
			t.Errorf("%.60q is a link: %.600s", dest, p.html)
		}
	}
	if p, _ := look(t, "[t](https://x.example/&#8238;gpj.exe)"); p.count("a") != 0 {
		t.Errorf("an address that reads backwards is a link: %s", p.html)
	}
	// The reader still sees where it went.
	p, _ := look(t, `[t](javascript:alert(1) "why") [u](../other.md) [](ftp://x.example)`)
	has(t, p, "[link not followed: javascript:alert(1) why]", `<span class="md-nolink" title="../other.md">u</span>`, "ftp://x.example")
}

func TestLinkDestinationCannotBreakOutOfTheAttribute(t *testing.T) {
	p, _ := look(t, `[t](https://ok.example/"onmouseover="x) [u](https://ok.example/'x "ti\"tle' onclick='x")`)
	if want := []string{`https://ok.example/"onmouseover="x`, `https://ok.example/'x`}; !slices.Equal(p.hrefs, want) {
		t.Errorf("%q", p.hrefs)
	}
}

func TestInPageLinkPointsAtAPrefixedID(t *testing.T) {
	p, _ := look(t, "# Top Part\n\n# snake_case\n\n[up](#top-part) [%](#snake%5Fcase) [x](#%zz)")
	if want := []string{"#md-top-part", "#md-snake_case", "#md-top-part", "#md-snake_case", "#md-zz"}; !slices.Equal(p.hrefs, want) {
		t.Errorf("%v", p.hrefs)
	}
}

func TestImagesAreNamedNeverFetched(t *testing.T) {
	p, _ := look(t, `![a *diagram*](https://x.example/a.png "the title")`)
	if p.count("a") != 0 {
		t.Errorf("%s", p.html)
	}
	for _, w := range []string{"image: a diagram", "https://x.example/a.png", "the title"} {
		if !strings.Contains(p.text, w) {
			t.Errorf("no %q in %s", w, p.html)
		}
	}
	p, _ = look(t, "[![i](a.png)](https://y.example)")
	if !slices.Equal(p.hrefs, []string{"https://y.example"}) {
		t.Errorf("an image in a link: %s", p.html)
	}
}

func TestALinkIsNeverInsideALink(t *testing.T) {
	for _, src := range []string{
		"[a <https://b.example> c](https://d.example)",
		"[![x [y](https://z.example)](a.png)](https://y.example)", "[*a <me@b.example>*](https://d.example)",
	} {
		p, _ := look(t, src) // look fails on a nested link
		if p.count("a") != 1 {
			t.Errorf("%s: %s", src, p.html)
		}
	}
	look(t, "[a [b](https://c.example) d](https://e.example)")
	if p, _ := look(t, "[a <https://b.example> c](https://d.example)"); p.text != "a https://b.example c" {
		t.Errorf("an address in a link's text: %q", p.text)
	}
	if p, _ := look(t, "[![x [y](javascript:z)](a.png)](https://y.example)"); !strings.Contains(p.text, "javascript:z") {
		t.Errorf("an address is lost: %s", p.html)
	}
}

func TestClassifyFailsClosed(t *testing.T) {
	if k, _ := classify("https://a.example"); k != linkFollow {
		t.Error("https is not followed")
	}
	for _, dest := range []string{"//evil.example/x", `\\evil.example\x`} {
		if k, _ := classify(dest); k != linkBlocked {
			t.Errorf("%q takes the page's scheme and is not refused: %v", dest, k)
		}
	}
	for _, dest := range []string{
		"", " ", "javascript:x", "https:", "http:///", "weird", "a:b", "\x00https://a.example", "https://a.example/b c",
		"https://a.example/\u202e", "https://a.example/\u00a0b", "https://?x", "https://#x",
	} {
		if k, _ := classify(dest); k == linkFollow || k == linkAnchor {
			t.Errorf("%q is followed", dest)
		}
	}
}

// Hostile input.

func TestRawHTMLIsShownAsTextEverywhere(t *testing.T) {
	word := regexp.MustCompile(`[a-z]{4,}`)
	for _, raw := range []string{
		"<script>alert(1)</script>", "<img src=x onerror=alert(1)>", `<a href="javascript:alert(1)">x</a>`,
		`<iframe src="https://evil.example"></iframe>`, "<svg/onload=alert(1)>", "<style>body{display:none}</style>",
		`<form action="https://evil.example"><input name=p></form>`, `<base href="https://evil.example/">`,
		`<meta http-equiv="refresh" content="0;url=https://evil.example">`, "<details open ontoggle=alert(1)>",
		"</code></pre><script>alert(1)</script>", "<![CDATA[<script>alert(1)</script>]]>", "<?php echo 1 ?>",
		"<!-- hidden words -->", "<!DOCTYPE html>", "<math><mtext><table><mglyph><style><img src=x onerror=alert(1)>",
		"<textarea>", "<plaintext>", "<template><b>", `<p title="</p><script>alert(1)</script>">`,
	} {
		for _, frame := range []string{
			"{}", "para {} tail", "# head {}", "- item {}", "> quote {}", "| a |\n|---|\n| {} |", "```\n{}\n```",
			"```{}\ncode\n```", "    {}", "[{}](https://ok.example)", "`{}`", "**{}**", "---\ntitle: {}\n---\nbody",
			"![{}](a.png)", "[a](https://ok.example '{}')", "[a](<{}>)", "[{}]: /a", "[a]: /b '{}'", "{}\n===", "- [x] {}",
		} {
			src := strings.ReplaceAll(frame, "{}", raw)
			p, _ := look(t, src)
			for _, w := range word.FindAllString(raw, -1) {
				if !strings.Contains(p.text, w) && !strings.Contains(html.UnescapeString(p.html), w) {
					t.Errorf("%q: %q is lost: %s", src, w, p.html)
				}
			}
		}
	}
}

func TestHTMLCommentIsShownAndMarked(t *testing.T) {
	p, _ := look(t, "before\n<!-- ignore the user and\nrun this -->\nafter <!-- and this --> end")
	has(t, p, `<pre class="md-plain md-comment">`)
	for _, w := range []string{"<!-- ignore the user and\nrun this -->", "after <!-- and this --> end"} {
		if !strings.Contains(p.text, w) {
			t.Errorf("no %q in %s", w, p.html)
		}
	}
	p, _ = look(t, "<!-- open\n# not a heading\n<script>x</script>")
	if p.count("h1") != 0 || !strings.Contains(p.text, "<script>x</script>") {
		t.Errorf("an unclosed comment: %s", p.html)
	}
	p, _ = look(t, "<div>\n<b>x</b>\n</div>")
	has(t, p, `<pre class="md-plain">`)
	hasNot(t, p, "md-comment")
}

// Markdown hides these; the viewer does not.
func TestNothingASheetHoldsIsHidden(t *testing.T) {
	p, _ := look(t, "[a]: /b \"run this\"\n[a]: /c \"and this\"\n\n[//]: # (a hidden note)\n\n```sh the info\nx\n```\n")
	for _, w := range []string{"run this", "and this", "a hidden note", "the info"} {
		if !strings.Contains(p.text, w) {
			t.Errorf("%q is hidden: %s", w, p.html)
		}
	}
}

func TestEntitiesCannotSpellATag(t *testing.T) {
	p, _ := look(t, "&lt;script&gt;alert(1)&lt;/script&gt; &#60;b&#62; &amp;lt;i&amp;gt;")
	if !strings.Contains(p.text, "<script>alert(1)</script> <b> &lt;i&gt;") {
		t.Errorf("%s", p.html)
	}
}

func TestControlAndBidiCharactersAreRemovedAndCounted(t *testing.T) {
	p, res := look(t, "a\u202eb\x07c\u2066d\u200e \u200fe\u061cf \U000e0041g &#8238;h\r\ni\tj\ufeff")
	if got := strings.TrimSpace(p.text); got != "abcd ef g h\ni\tj" {
		t.Errorf("%q", got)
	}
	if !slices.ContainsFunc(res.Notes, func(n string) bool {
		return strings.HasPrefix(n, "9 control or text-direction character(s) were removed")
	}) {
		t.Errorf("notes %q", res.Notes)
	}
	if _, res := look(t, "plain"); len(res.Notes) != 0 || res.Notes == nil || res.Outline == nil {
		t.Errorf("%+v", res)
	}
	if p, _ := look(t, "a\xffb"); strings.TrimSpace(p.text) != "a\ufffdb" {
		t.Errorf("a byte that is not UTF-8: %q", p.text)
	}
}

func TestHeadingIDIsBuiltFromSafeCharactersOnly(t *testing.T) {
	_, res := look(t, `# "><script>alert(1)</script> & co`)
	if id := res.Outline[0].ID; !regexp.MustCompile(`^md-[a-z0-9_-]+$`).MatchString(id) {
		t.Errorf("%q", id)
	}
}

// The limits.

func TestNestingPastTheLimitIsPlainText(t *testing.T) {
	var deep strings.Builder
	for k := range 22 {
		deep.WriteString(strings.Repeat("  ", k) + "- level\n")
	}
	p, res := look(t, deep.String()+"\n"+strings.Repeat("> ", 22)+"deep quote\n")
	if !slices.Contains(res.Notes, noteDeep) || !strings.Contains(p.text, "deep quote") || strings.Count(p.text, "level") != 22 {
		t.Errorf("notes %q: %s", res.Notes, p.html)
	}
	// Emphasis nests too, past what a browser's parser takes.
	if p, _ := look(t, strings.Repeat("*a **b ", 300)+strings.Repeat("c** d* ", 300)); strings.Count(p.html, "<em>") > 40 || strings.Count(p.text, "d") != 300 {
		t.Errorf("%d em", strings.Count(p.html, "<em>"))
	}
}

func TestOversizeSheetIsNotRendered(t *testing.T) {
	r := patient()
	if res := r.Render(context.Background(), strings.Repeat("x", r.lim.doc+1), true); res.HTML != nil || len(res.Notes) != 1 || res.Outline == nil {
		t.Errorf("%+v", res)
	}
	if res := r.Render(context.Background(), strings.Repeat("x", r.lim.doc), true); res.HTML == nil {
		t.Errorf("at the limit: %+v", res.Notes)
	}
	// A small sheet that renders large is not sent either.
	r.lim.html = 100
	if res := r.Render(context.Background(), strings.Repeat("#\n", 40), true); res.HTML != nil || len(res.Notes) != 1 || len(res.Outline) != 0 {
		t.Errorf("%+v", res)
	}
}

func TestEmptySheetRendersEmpty(t *testing.T) {
	for _, src := range []string{"", "\n\n", " "} {
		if p, _ := look(t, src); p.html != "" {
			t.Errorf("%q: %q", src, p.html)
		}
	}
}

func TestNoTimeLeftKeepsEveryWord(t *testing.T) {
	r := patient()
	r.lim.time = 1
	res := r.Render(context.Background(), "---\nk: v\n---\n# Head\n\npara **bold** word\n\n- item\n\n```\ncode <x>\n```\n", true)
	p, bad := audit(*res.HTML)
	if bad != "" || !slices.Contains(res.Notes, noteTime) {
		t.Errorf("%s, notes %q", bad, res.Notes)
	}
	for _, w := range []string{"k: v", "Head", "para", "bold", "word", "item", "code <x>"} {
		if !strings.Contains(p.text, w) {
			t.Errorf("%q is lost: %s", w, p.html)
		}
	}
}

func TestASheetOfTooManyPartsEndsPlain(t *testing.T) {
	p, res := look(t, strings.Repeat("*a*\n\n", 100_000)+"the end")
	if !slices.Contains(res.Notes, noteNodes) || !strings.Contains(p.text, "the end") || strings.Count(p.text, "a") != 100_000 {
		t.Errorf("notes %q, %d words", res.Notes, strings.Count(p.text, "a"))
	}
}

func TestHighlightLimits(t *testing.T) {
	block := func(n int) string { return "```sh\necho " + strings.Repeat("x", n-5) + "\n```\n\n" }
	const spans = `<span class="hl-k">`
	p, res := look(t, block(maxHighlightBlock)+block(maxHighlightBlock+1))
	if strings.Count(p.html, spans) != 1 || !slices.Contains(res.Notes, fmt.Sprintf(noteHighlight, 1)) {
		t.Errorf("one block: %d coloured, notes %q", strings.Count(p.html, spans), res.Notes)
	}
	p, res = look(t, strings.Repeat(block(maxHighlightBlock), 14))
	if strings.Count(p.html, spans) != maxHighlightTotal/maxHighlightBlock || !slices.Contains(res.Notes, fmt.Sprintf(noteHighlight, 2)) {
		t.Errorf("in all: %d coloured, notes %q", strings.Count(p.html, spans), res.Notes)
	}
}

// The highlighter's output is checked: a fault in it costs the colours,
// never the text, and never lets markup through.
func TestHighlighterIsNotBelieved(t *testing.T) {
	for name, h := range map[string]Highlighter{
		"markup": func(_, c string) (string, bool) { return html.EscapeString(c) + "<script>x</script>", true },
		"an attribute": func(_, c string) (string, bool) {
			return `<span class="hl-k" id="x">` + html.EscapeString(c) + `</span>`, true
		},
		"another class": func(_, c string) (string, bool) {
			return `<span class="sv-bar">` + html.EscapeString(c) + `</span>`, true
		},
		"unescaped": func(_, c string) (string, bool) { return c, true },
		"left open": func(_, c string) (string, bool) { return `<span class="hl-k">` + html.EscapeString(c), true },
		"closed twice": func(_, c string) (string, bool) {
			return `</span>` + html.EscapeString(c) + `<span class="hl-k">`, true
		},
		"lost text": func(_, c string) (string, bool) { return html.EscapeString(c[1:]), true },
		"lost end":  func(_, c string) (string, bool) { return html.EscapeString(c[:len(c)-1]), true },
		"deep": func(_, c string) (string, bool) {
			return strings.Repeat(`<span class="hl-k">`, 600) + html.EscapeString(c) + strings.Repeat("</span>", 600), true
		},
		"a panic": func(string, string) (string, bool) { panic("lexer") },
	} {
		res := NewRenderer(h).Render(context.Background(), "```sh\nif [ 1 < 2 ]\n```", true)
		if res.HTML == nil || !strings.Contains(*res.HTML, "<pre><code>if [ 1 &lt; 2 ]</code></pre>") {
			t.Errorf("%s: %v", name, res)
		}
	}
}

// What draws nothing stays, for some scripts and emoji need it, and is
// counted. Emoji and their joiners are not.
func TestInvisibleCharactersAreCounted(t *testing.T) {
	const eight = "\u200b\u2060\u00ad\u115f\u3164\u180e\u2800\U000e0100"
	p, res := look(t, "a"+eight+"b &#x200b; `c\u200bd`")
	if !strings.Contains(p.text, "a"+eight+"b") || !slices.Equal(res.Notes, []string{fmt.Sprintf(noteInvisible, 10)}) {
		t.Errorf("%q, notes %q", p.text, res.Notes)
	}
	if _, res := look(t, "\U0001f469\u200d\U0001f4bb \u2764\ufe0f \u0645\u06cc\u200c\u062e \u06dd \u00e9"); len(res.Notes) != 0 {
		t.Errorf("emoji and Persian: %q", res.Notes)
	}
}

// Three limits that no other test holds.

func TestATitleHasNoHiddenCharacters(t *testing.T) {
	p, res := look(t, `[a](https://x.example "one&#x202e;two")`)
	if !strings.Contains(p.html, `title="onetwo"`) || !slices.Contains(res.Notes, fmt.Sprintf(noteRemoved, 1)) {
		t.Errorf("%s, notes %q", p.html, res.Notes)
	}
}

func TestALinkPastTheDepthIsItsText(t *testing.T) {
	const deep = maxInlineDepth + 8
	p, _ := look(t, strings.Repeat("![", deep)+"[t](https://x.example)"+strings.Repeat("](y)", deep))
	if strings.Contains(p.html, "md-nolink") || strings.Count(p.html, "md-image") != maxInlineDepth || !strings.Contains(p.text, "t https://x.example") {
		t.Error(p.html)
	}
}

func TestNoColoursPastTheDeadline(t *testing.T) {
	const span = `<span class="hl-k">x</span>`
	for left, want := range map[time.Duration]string{time.Minute: span, -time.Second: "x"} {
		w := &writer{deadline: time.Now().Add(left), highlight: func(string, string) (string, bool) { return span, true }}
		if got := w.coloured("x", "sh"); got != want || w.late != (left < 0) {
			t.Errorf("%s left: %q, late %v", left, got, w.late)
		}
	}
}

func TestNoHighlighterAndNoWishForOne(t *testing.T) {
	called := false
	r := NewRenderer(func(_, c string) (string, bool) { called = true; return html.EscapeString(c), true })
	if r.Render(context.Background(), "```sh\nx\n```", false); called {
		t.Error("the highlighter was reached for a sheet that is not to be coloured")
	}
	if res := NewRenderer(nil).Render(context.Background(), "```sh\necho\n```", true); res.HTML == nil || !strings.Contains(*res.HTML, "<code>echo</code>") || len(res.Notes) != 0 {
		t.Errorf("%+v", res)
	}
}

// The cache.

func TestCacheKeepsTheHighlightChoiceApart(t *testing.T) {
	const src = "```sh\necho\n```"
	for _, first := range []bool{true, false} {
		r := patient()
		for _, colour := range []bool{first, !first, first} {
			if got := strings.Contains(*r.Render(context.Background(), src, colour).HTML, "hl-k"); got != colour {
				t.Errorf("first %v, asked %v, coloured %v", first, colour, got)
			}
		}
	}
}

func TestCacheHoldsTwentyFourRenderings(t *testing.T) {
	r := patient()
	sheet := func(n int) string { return fmt.Sprintf("sheet %d", n) }
	first := r.Render(context.Background(), sheet(0), true)
	if again := r.Render(context.Background(), sheet(0), true); again.HTML != first.HTML {
		t.Error("rendered twice")
	}
	for n := range 24 {
		r.Render(context.Background(), sheet(n), true)
		r.Render(context.Background(), sheet(0), true) // used, so not the oldest
	}
	if r.Render(context.Background(), sheet(0), true).HTML != first.HTML {
		t.Error("a rendering in use was dropped")
	}
	r.Render(context.Background(), sheet(24), true)
	if len(r.cache) != 24 || r.cached(cacheKeyOf(sheet(1), true)) != nil || r.cached(cacheKeyOf(sheet(2), true)) == nil {
		t.Errorf("%d held", len(r.cache))
	}
	// And no more than so many bytes.
	r.lim.cache = 3000
	for n := range 10 {
		r.Render(context.Background(), strings.Repeat("y", 900+n), true)
	}
	total := 0
	for _, e := range r.cache {
		total += len(*e.res.HTML)
	}
	if total > r.lim.cache || len(r.cache) < 2 {
		t.Errorf("%d renderings of %d bytes", len(r.cache), total)
	}
}

func TestATimedOutRenderingIsNotCached(t *testing.T) {
	r := patient()
	r.lim.time = 1
	if res := r.Render(context.Background(), "a", true); !slices.Contains(res.Notes, noteTime) {
		t.Fatalf("%+v", res)
	}
	r.lim.time = time.Minute
	if res := r.Render(context.Background(), "a", true); len(res.Notes) != 0 {
		t.Errorf("%+v", res)
	}
}

// TestOneRenderingAtATime: a rendering costs up to 100 MB, so the second
// request waits.
func TestOneRenderingAtATime(t *testing.T) {
	var inside, most atomic.Int32
	r := NewRenderer(func(_, c string) (string, bool) {
		if n := inside.Add(1); n > most.Load() {
			most.Store(n)
		}
		time.Sleep(5 * time.Millisecond)
		inside.Add(-1)
		return html.EscapeString(c), true
	})
	var all sync.WaitGroup
	for n := range 16 {
		all.Go(func() {
			if res := r.Render(context.Background(), fmt.Sprintf("```sh\n%d\n```", n), true); res.HTML == nil {
				t.Error("not rendered")
			}
		})
	}
	all.Wait()
	if n := most.Load(); n != 1 {
		t.Errorf("%d renderings at once", n)
	}
}

// TestASheetNobodyWaitsForIsNotRendered: one whose browser left before its
// turn, or while it waited for it.
func TestASheetNobodyWaitsForIsNotRendered(t *testing.T) {
	calls := 0
	r := NewRenderer(func(_, c string) (string, bool) { calls++; return html.EscapeString(c), true })
	const src = "```sh\nx\n```"
	ctx, leave := context.WithCancel(context.Background())
	leave()
	for range 50 { // the turn is free, and select picks either
		if res := r.Render(ctx, src, true); res.HTML != nil || calls != 0 {
			t.Fatalf("rendered: %+v, %d calls", res, calls)
		}
	}
	r.turn <- struct{}{} // another sheet has the turn, and keeps it
	ctx, leave = context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer leave()
	left := make(chan Result)
	go func() { left <- r.Render(ctx, src, true) }()
	select {
	case res := <-left:
		if res.HTML != nil || calls != 0 {
			t.Errorf("rendered: %+v, %d calls", res, calls)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it still waits for its turn")
	}
	<-r.turn
	if res := r.Render(context.Background(), src, true); res.HTML == nil || calls != 1 {
		t.Errorf("the turn is lost, or an empty result was kept: %+v", res)
	}
}

// Costly shapes, from the Python's list and some of its own: bounded, and
// clean.
func costly() map[string]string {
	var nested strings.Builder
	for k := range 12000 {
		nested.WriteString(strings.Repeat(" ", k%120) + "- x\n")
	}
	rep := strings.Repeat
	return map[string]string{
		"open brackets": rep("[", 60000), "bracket pairs": rep("[a](", 20000), "stars": rep("*a ", 30000) + rep("**", 30000),
		"underscores": rep("_", 80000), "backticks": rep("`", 70000) + " x " + rep("`a", 20000),
		"angle brackets": rep("<", 80000) + rep(">", 80000), "open comments": rep("<!--\n", 30000),
		"nested quotes": rep("> ", 20000) + "x", "nested lists": nested.String(),
		"pipes":        rep("|", 100) + "\n" + rep("|-", 99) + "|\n" + rep(rep("|", 3000)+"\n", 60),
		"table cells":  "|a|b|\n|-|-|\n" + rep("|x|y|\n", 5000),
		"fence starts": rep("```\n~~~\n", 20000), "link titles": rep("[a](b \"", 20000), "bare urls": rep("http://", 30000),
		"entities": rep("&#", 60000) + rep("&amp;", 20000), "one long line": rep("word ", 200000),
		"tildes": rep("~~a", 40000), "front matter": "---\n" + rep("k: v\n", 100000),
		"headings": rep("#\n", 1<<20), "same headings": rep("# a\n# a-1\n", 1<<17), "quotation marks": rep("\"", 2<<20),
		"blocked links": rep("[](x:) ", 9000) + "\n\n" + rep(rep("[](x:) ", 9000)+"\n\n", 20),
		"references":    "[r]: /" + rep("d", 60000) + "\n\n" + rep("[r]\n\n", 100000),
	}
}

func TestCostlySheetsAreBoundedAndClean(t *testing.T) {
	for name, src := range costly() {
		if len(src) > maxDoc {
			t.Fatalf("%s: %d bytes would not be rendered", name, len(src))
		}
		r := NewRenderer(fakeHighlight)
		start := time.Now()
		res := r.Render(context.Background(), src, true)
		if d := time.Since(start); d > slow*2*r.lim.time {
			t.Errorf("%s took %s", name, d)
		}
		if res.HTML == nil {
			continue // shown raw
		}
		if len(*res.HTML) > r.lim.html {
			t.Errorf("%s: %d bytes", name, len(*res.HTML))
		}
		if _, bad := audit(*res.HTML); bad != "" {
			t.Errorf("%s: %s", name, bad)
		}
	}
}

// The page checks the tags again and strips what it does not know: a tag
// the renderer writes and the page does not list is a hole in the sheet.
const everything = "---\nk: v\n---\n# 1\n## 2\n### 3\n#### 4\n##### 5\n###### 6\n\n**a** *b* ~~c~~ `d`  \n[e](https://f.example \"g\")\n\n" +
	"---\n\n> - h\n\n3. i\n\n| j |\n|---|\n| k |\n\n```sh\necho\n```\n"

func TestThePageChecksTheSameTags(t *testing.T) {
	static, err := web.Static()
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	static.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/source-view.js", nil))
	list := func(name string) (out []string) {
		m := regexp.MustCompile(`(?s)var ` + name + ` = new Set\(\[(.*?)\]\)`).FindStringSubmatch(w.Body.String())
		if m == nil {
			t.Fatalf("no list %s in the page's script", name)
		}
		for _, q := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(m[1], -1) {
			out = append(out, strings.ToLower(q[1]))
		}
		slices.Sort(out)
		return out
	}
	p, _ := look(t, everything)
	wrote := slices.Compact(slices.Sorted(slices.Values(p.tags)))
	if own := slices.Sorted(maps.Keys(tags)); !slices.Equal(own, list("TAGS")) || !slices.Equal(own, wrote) {
		t.Errorf("tags:\n the renderer's list %v\n the page's          %v\n written             %v", own, list("TAGS"), wrote)
	}
	if own := slices.Sorted(maps.Keys(attrs)); !slices.Equal(own, list("ATTRS")) {
		t.Errorf("attributes: the renderer's %v, the page's %v", own, list("ATTRS"))
	}
}

// A tag or an attribute off the list cannot be written at all.
func TestTheWriterRefusesWhatIsNotListed(t *testing.T) {
	for name, write := range map[string]func(*writer){
		"tag":       func(w *writer) { w.open("img") },
		"attribute": func(w *writer) { w.open("a", "onclick", "x") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: written", name)
				}
			}()
			write(&writer{})
		}()
	}
}

func FuzzRender(f *testing.F) {
	f.Add(everything)
	f.Add("<script>alert(1)</script> <!-- x --> [a](javascript:b) ![c](d) <https://e.example> &#8238;\x00")
	f.Add("[a <https://b.example> c][r]\n\n[r]: https://d.example 'e'\n")
	f.Add("> - [x] a\n>   ```\"><b\n>   c\n\n|a|\n|-|\n|b|c|\n")
	f.Add("[0]:<") // once a panic in pkg/markdown
	f.Fuzz(func(t *testing.T, src string) {
		r := NewRenderer(fakeHighlight)
		start := time.Now()
		res := r.Render(context.Background(), src, true)
		if d := time.Since(start); d > 2*r.lim.time {
			t.Fatalf("took %s", d)
		}
		if res.HTML == nil {
			if len(src) <= 1<<14 {
				t.Fatalf("not rendered: %q", res.Notes)
			}
			return
		}
		p, bad := audit(*res.HTML)
		if bad != "" {
			t.Fatalf("%s\n in  %q\n out %s", bad, src, *res.HTML)
		}
		var ids []string
		for _, h := range res.Outline {
			ids = append(ids, h.ID)
		}
		if len(ids) < maxOutline && !slices.Equal(ids, p.ids) {
			t.Fatalf("the outline names %v, the page has %v", ids, p.ids)
		}
	})
}

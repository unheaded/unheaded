// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package markdown

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRender(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"paragraph", "a\nb\n", "<p>a\nb</p>\n"},
		{"hard break", "a  \nb\n", "<p>a<br>\nb</p>\n"},
		{"atx", "## Who may *do* what ##\n", `<h2 id="who-may-do-what">Who may <em>do</em> what</h2>` + "\n"},
		{"setext", "Title\n=====\n\nSub\n---\n", `<h1 id="title">Title</h1>` + "\n" + `<h2 id="sub">Sub</h2>` + "\n"},
		{"duplicate ids", "# A\n# A\n# A\n", `<h1 id="a">A</h1>` + "\n" + `<h1 id="a-1">A</h1>` + "\n" + `<h1 id="a-2">A</h1>` + "\n"},
		{"emphasis", "*a* **b** ***c*** _d_ ~~e~~ snake_case_name\n", "<p><em>a</em> <strong>b</strong> <em><strong>c</strong></em> <em>d</em> <del>e</del> snake_case_name</p>\n"},
		{"code span", "`a <b>` and `` x`y ``\n", "<p><code>a &lt;b&gt;</code> and <code>x`y</code></p>\n"},
		{"fence", "```go\nx := 1 < 2\n```\n", `<pre><code class="language-go">x := 1 &lt; 2` + "\n</code></pre>\n"},
		{"indented code", "    a\n    b\n", "<pre><code>a\nb\n</code></pre>\n"},
		{"quote", "> a\nlazy\n", "<blockquote>\n<p>a\nlazy</p>\n</blockquote>\n"},
		{"an open fence ends with its quote", "> ```\na\n", "<blockquote>\n<pre><code></code></pre>\n</blockquote>\n<p>a</p>\n"},
		{"an open fence ends with its item", "- ```\na\n", "<ul>\n<li>\n<pre><code></code></pre>\n</li>\n</ul>\n<p>a</p>\n"},
		{"tight list", "- a\n- b\n", "<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n"},
		{"loose list", "- a\n\n- b\n", "<ul>\n<li>\n<p>a</p>\n</li>\n<li>\n<p>b</p>\n</li>\n</ul>\n"},
		{"ordered", "3. a\n4. b\n", "<ol start=\"3\">\n<li>a</li>\n<li>b</li>\n</ol>\n"},
		{"nested", "- a\n  - b\n", "<ul>\n<li>a\n<ul>\n<li>b</li>\n</ul>\n</li>\n</ul>\n"},
		{"task", "- [x] done\n- [ ] not\n", "<ul>\n<li><input checked=\"\" disabled=\"\" type=\"checkbox\"> done</li>\n<li><input disabled=\"\" type=\"checkbox\"> not</li>\n</ul>\n"},
		{"table", "| a | b |\n|:--|--:|\n| 1 | `x|y` |\n", "<table>\n<thead>\n<tr>\n<th style=\"text-align:left\">a</th>\n<th style=\"text-align:right\">b</th>\n</tr>\n</thead>\n<tbody>\n<tr>\n<td style=\"text-align:left\">1</td>\n<td style=\"text-align:right\"><code>x|y</code></td>\n</tr>\n</tbody>\n</table>\n"},
		{"link", `[a](/x "t") ![i](p.png)` + "\n", `<p><a href="/x" title="t">a</a> <img src="p.png" alt="i"></p>` + "\n"},
		{"reference", "[a][r] and [r]\n\n[r]: /dest\n", `<p><a href="/dest">a</a> and <a href="/dest">r</a></p>` + "\n"},
		{"no reference to an open angle bracket", "[a]:<\n\n[b]: <c\n", "<p>[a]:&lt;</p>\n<p>[b]: &lt;c</p>\n"},
		{"autolinks", "<https://a.example/x> www.b.example. see c@d.example\n", `<p><a href="https://a.example/x">https://a.example/x</a> <a href="http://www.b.example">www.b.example</a>. see <a href="mailto:c@d.example">c@d.example</a></p>` + "\n"},
		{"no bare localhost", "http://localhost:20001\n", "<p>http://localhost:20001</p>\n"},
		{"escapes and entities", `\*not\* &amp; &copy; &bogus;` + "\n", "<p>*not* &amp; © &amp;bogus;</p>\n"},
		{"thematic", "***\n", "<hr>\n"},
		{"image and link text", "![a\"><b](p \"t\\\"><i\") [x](/y \"u\\\">\")\n", `<p><img src="p" alt="a&quot;&gt;&lt;b" title="t&quot;&gt;&lt;i"> <a href="/y" title="u&quot;&gt;">x</a></p>` + "\n"},
		{"fence language", "```a\"onclick=\"x\ny\n```\n", `<pre><code class="language-a&quot;onclick=&quot;x">y` + "\n</code></pre>\n"},
		{"percent signs", "[a](/50%-%2F%zz)\n", `<p><a href="/50%25-%2F%25zz">a</a></p>` + "\n"},
		{"NUL", "a\x00b\n", "<p>a\uFFFDb</p>\n"},
		{"url escaped", "[a](/x y)\n[b](</x y>)\n", "<p>[a](/x y)\n<a href=\"/x%20y\">b</a></p>\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ToHTML([]byte(c.in)); got != c.want {
				t.Errorf("\n in   %q\n got  %q\n want %q", c.in, got, c.want)
			}
		})
	}
}

// liveTag is markup the renderer itself never writes. (It writes <img> only
// for Markdown images, with src and alt it escaped, and <input> only as a
// disabled task box.)
var liveTag = regexp.MustCompile(`(?i)<(script|iframe|svg|div|object|embed|style|form|textarea|base|link|meta)\b|<img[^>]*\son[a-z]+=|<a[^>]*\son[a-z]+=`)

// Nothing from the input is ever markup in the output.
func TestNoHTMLFromInput(t *testing.T) {
	for _, in := range []string{
		"<script>alert(1)</script>\n",
		"<img src=x onerror=alert(1)>\n",
		"a <img src=x onerror=alert(1)> b\n",
		"<iframe src=\"javascript:alert(1)\"></iframe>\n",
		"<div onclick=\"alert(1)\">x</div>\n",
		"<svg/onload=alert(1)>\n",
		"[x](javascript:alert(1))\n",
		"[x](JaVaScRiPt:alert(1))\n",
		"[x]( javascript:alert(1))\n",
		"![x](data:text/html;base64,PHNjcmlwdD4=)\n",
		"<javascript:alert(1)>\n",
		"[x](vbscript:msgbox)\n[y](file:///etc/passwd)\n",
		"`<script>`\n",
		"```html\n<script>alert(1)</script>\n```\n",
		"| <script> | b |\n|---|---|\n| <img onerror=x> | c |\n",
		"[a\"><script>x</script>](/x \"\\\"><script>\")\n",
		"<!-- --><script>x</script>\n",
		"&lt;script&gt;\n",
		"&#60;script&#62;alert(1)&#60;/script&#62;\n",
	} {
		out := ToHTML([]byte(in))
		if liveTag.MatchString(out) {
			t.Errorf("live markup from %q:\n%s", in, out)
		}
		low := strings.ToLower(out)
		for _, bad := range []string{`href="javascript`, `href="vbscript`, `href="file`, `src="data:text`, `href=" javascript`} {
			if strings.Contains(low, bad) {
				t.Errorf("dangerous URL from %q:\n%s", in, out)
			}
		}
	}
}

func TestDangerousURL(t *testing.T) {
	for u, want := range map[string]bool{
		"javascript:x": true, "JAVASCRIPT:x": true, "vbscript:x": true, "file:///x": true, "data:text/html,x": true,
		"data:image/svg+xml;base64,x": true, " javascript:x": true, "data:image/png;base64,x": false, "https://x": false, "/wiki/x": false, "#a": false,
	} {
		if got := DangerousURL(u); got != want {
			t.Errorf("%q: %v", u, got)
		}
	}
}

// Hostile shapes finish quickly and do not blow the stack.
func TestHostileInputIsBounded(t *testing.T) {
	for name, in := range map[string]string{
		"deep quotes":   strings.Repeat(">", 100000) + " x\n",
		"deep lists":    strings.Repeat("- ", 20000) + "x\n",
		"many brackets": strings.Repeat("[", 50000) + "x" + strings.Repeat("]", 50000),
		"many stars":    strings.Repeat("*a ", 50000),
		"many ticks":    strings.Repeat("`", 50000),
		"many parens":   "[x](" + strings.Repeat("(", 50000),
		"many lines":    strings.Repeat("a\n", 200000),
		"stars then ]":  strings.Repeat("*a ", 50000) + strings.Repeat("]", 50000),
		"underscores":   strings.Repeat("_a_b ", 40000),
		"open brackets": strings.Repeat("[www.x.y ", 30000),
		"table rows":    "|a|b|\n|-|-|\n" + strings.Repeat("|x|y|\n", 100000),
	} {
		start := time.Now()
		_ = ToHTML([]byte(in))
		if d := time.Since(start); d > raceSlowdown*time.Second {
			t.Errorf("%s took %s", name, d)
		}
	}
}

// Parse drops what lies past MaxInput; ParseLimited, which shows a text
// whole, reads none of its marks.
func TestInputPastTheBound(t *testing.T) {
	src := []byte("*a*\n\n" + strings.Repeat("\n", MaxInput) + "last\n")
	if out := ToHTML(src); out != "<p><em>a</em></p>\n" {
		t.Errorf("Parse: %.100q", out)
	}
	doc, cut := ParseLimited(src, Limits{})
	if len(doc.Children) != 1 || doc.Children[0].Kind != Plain || doc.Children[0].Literal != string(src) || cut != (Cut{Nodes: true}) {
		t.Errorf("ParseLimited: %d nodes, cut %+v", len(doc.Children), cut)
	}
}

func TestWalkAndUnlink(t *testing.T) {
	doc := Parse([]byte("see [dead](/x) and [live](/y)\n"))
	parents := Parents(doc)
	Walk(doc, func(n *Node, entering bool) WalkStatus {
		if entering && n.Kind == Link && n.Dest == "/x" {
			Unlink(parents[n], n)
			return WalkSkipChildren
		}
		if entering && n.Kind == Link {
			n.Dest = "/wiki" + n.Dest
		}
		return WalkContinue
	})
	var b strings.Builder
	_ = Render(&b, doc)
	if got := b.String(); got != "<p>see dead and <a href=\"/wiki/y\">live</a></p>\n" {
		t.Fatalf("%q", got)
	}
}

func FuzzToHTML(f *testing.F) {
	for _, s := range []string{"# a\n", "- [x] a\n", "| a |\n|---|\n| b |\n", "[a](b)", "<b>x</b>", "**a _b_ c**", "> > x", "```\nx\n```", "a@b.c www.x.y"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		out := ToHTML(in)
		if liveTag.MatchString(out) {
			t.Fatalf("live markup from %q: %s", in, out)
		}
		if strings.Contains(strings.ToLower(out), `href="javascript`) {
			t.Fatalf("javascript href from %q", in)
		}
	})
}

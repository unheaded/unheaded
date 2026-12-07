// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"unheaded/pkg/vorclient"
)

// fakeVor answers the three calls the wiki server makes, the way vor does:
// a topic is found by its exact name in any case, the first of that name
// wins unless ?category= names the category, and an unknown name is 404.
//
// A search is answered from hits[q], or from hits["q|category"] when the
// call names a category and that key exists (vor's ranking within one
// category, which can hold what the plain answer crowded out); otherwise
// hits[q] filtered to the category. limit and per_topic apply as in vor.
// old answers like a vor from before 2026-11-11: it ignores all three, it
// ignores ?category= on a topic, and an unknown name gets the nearest match,
// which here is the first topic.
type fakeVor struct {
	hits   map[string][]vorclient.Hit
	fail   map[string]bool // "q|category" answered with a 500
	topics []vorclient.Topic
	old    bool

	mu       sync.Mutex
	calls    map[string]int // by request path
	searches []string       // raw query of each search
}

func (f *fakeVor) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

func (f *fakeVor) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func (f *fakeVor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[r.URL.Path]++
	if r.URL.Path == "/api/search" {
		f.searches = append(f.searches, r.URL.RawQuery)
	}
	f.mu.Unlock()

	v := r.URL.Query()
	switch {
	case r.URL.Path == "/api/search" && f.fail[v.Get("q")+"|"+v.Get("category")]:
		http.Error(w, "boom", http.StatusInternalServerError)
	case r.URL.Path == "/api/search":
		_ = json.NewEncoder(w).Encode(f.search(v)) // no hits: null, as vor answers
	case r.URL.Path == "/api/topics":
		var list []vorclient.TopicSummary
		for _, t := range f.topics {
			s := vorclient.TopicSummary{Name: t.Name, Category: t.Category, Title: t.Title}
			if !f.old {
				s.SourceKind, s.SourceTrust = t.SourceKind, t.SourceTrust
			}
			list = append(list, s)
		}
		_ = json.NewEncoder(w).Encode(list)
	case strings.HasPrefix(r.URL.Path, "/api/topics/"):
		name := strings.TrimPrefix(r.URL.Path, "/api/topics/")
		category := v.Get("category")
		for _, t := range f.topics {
			if strings.EqualFold(t.Name, name) && (f.old || category == "" || t.Category == category) {
				_ = json.NewEncoder(w).Encode(t)
				return
			}
		}
		if f.old {
			_ = json.NewEncoder(w).Encode(f.topics[0])
			return
		}
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeVor) search(v url.Values) []vorclient.Hit {
	q, category := v.Get("q"), v.Get("category")
	if f.old {
		return f.hits[q]
	}
	hits, ok := f.hits[q+"|"+category]
	if !ok {
		for _, h := range f.hits[q] {
			if category == "" || h.Category == category {
				hits = append(hits, h)
			}
		}
	}
	limit, perTopic := len(hits), len(hits)
	if n, err := strconv.Atoi(v.Get("limit")); err == nil {
		limit = n
	}
	if n, err := strconv.Atoi(v.Get("per_topic")); err == nil {
		perTopic = n
	}
	var out []vorclient.Hit
	per := map[string]int{}
	for _, h := range hits {
		if len(out) == limit {
			break
		}
		if k := h.Category + "/" + h.Topic; per[k] < perTopic {
			per[k]++
			out = append(out, h)
		}
	}
	return out
}

// Hostile text for every place vor's text, or the reader's, reaches a page.
const (
	evilScript = `"><script>alert(1)</script>`
	evilImg    = `<img src=x onerror=alert(1)>`
	evilAttr   = `" onmouseover="alert(1)`
	evilSVG    = `</li></ul><svg onload=alert(1)>`
	evilCat    = `<svg onload=alert(1)> & co`
)

func canonical(category, name, title, content string) vorclient.Topic {
	return vorclient.Topic{Name: name, Category: category, Title: title, Content: content,
		SourceKind: "embedded", SourceTrust: vorclient.TrustCanonical}
}

func external(category, name, title string) vorclient.Topic {
	return vorclient.Topic{Name: name, Category: category, Title: title, Content: "# " + title + "\n\nNot for this server.\n",
		SourceKind: "user-source", SourceTrust: "external", SourcePath: "/var/zhen/vor-source/unheaded", SourceLabel: "unheaded"}
}

func hit(t vorclient.Topic, section, line string) vorclient.Hit {
	return vorclient.Hit{Topic: t.Name, Category: t.Category, Section: section, Line: line,
		SourceKind: t.SourceKind, SourceTrust: t.SourceTrust, SourcePath: t.SourcePath, SourceLabel: t.SourceLabel}
}

// searchFixture is a repository with a wiki of three pages and a few other
// files, and a vor that holds them, files the repository no longer has, and
// sheets of its own.
func searchFixture(t *testing.T) (http.Handler, *fakeVor) {
	t.Helper()
	repo := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.md")
	for name, body := range map[string]string{
		"wiki/README.md":                    "# Home\n",
		"wiki/Wotan.md":                     "# Wotan\n\nThe all-father.\n",
		"wiki/Chaos-Engineering.md":         "# Chaos Engineering\n",
		"docs/adr/ADR-900-unpublished.md":   "# ADR-900\n",
		"docs/Plan b&c.md":                  "# Plan\n",
		"docs/adr/not-markdown.md/keep.txt": "a directory named like a file\n",
		"eval/baseline.md":                  "# Not under docs/\n",
		outside:                             "# Outside the repository\n",
	} {
		if !filepath.IsAbs(name) {
			name = filepath.Join(repo, name)
		}
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(repo, "docs", "escape.md")); err != nil {
		t.Fatal(err)
	}

	bash := canonical("shell", "bash", "Bash", "# Bash\n\n## Loops\n\n    for f in *; do echo \"$f\"; done\n\nSee [zsh](../shell/zsh.md) and [[ -f x ]].\n")
	wotan := external("wiki", "Wotan", "Wotan")
	ghost := external("wiki", "Ghost-Page", "Ghost Page")
	adr := external("docs/adr", "ADR-900-unpublished", "ADR-900: Unpublished")
	plan := external("docs", "Plan b&c", "Plan")
	// Repository files the wiki server must not link: gone since vor's copy
	// was made, outside docs/, out of the repository, or not a file.
	notHere := []vorclient.Topic{
		external("docs/plans", "moved-away", "Moved away"),
		external("eval", "baseline", "Not under docs"),
		external("docs", "escape", "Escape"),
		external("docs/../eval", "baseline", "Dots"),
		external("docs/adr/..", "ADR-900-unpublished", "Dots again"),
		external("docs/adr", "../../eval/baseline", "Slash in the name"),
		external("docs", "adr\\ADR-900-unpublished", "Backslash"),
		external("docs/adr", "not-markdown", "Directory"),
		external("docs//adr", "ADR-900-unpublished", "Double slash"),
		external("/docs/adr", "ADR-900-unpublished", "Absolute"),
		external("docs", "", "No name"),
	}
	var notHereHits []vorclient.Hit
	for _, n := range notHere {
		notHereHits = append(notHereHits, hit(n, "Lost", "never linked"))
	}
	hostile := canonical("shell", evilImg, evilScript,
		"# Hostile\n\n<script>alert(1)</script>\n\n<img src=x onerror=alert(1)> inline\n\n"+
			"[click](javascript:alert(1)) [data](data:text/html,<script>alert(1)</script>)\n\n"+
			"<iframe src=\"https://example.com\"></iframe>\n\n<div onclick=\"alert(1)\">x</div>\n")

	vor := &fakeVor{
		topics: []vorclient.Topic{
			bash, // first: the nearest match for a name vor does not have
			wotan, ghost, adr, hostile,
			canonical("networking", "tcp", "TCP", "# TCP\n\nSee [arp](arp.md), [bash loops](../shell/bash.md#loops), [saml](auth/saml) and [udp](udp.md).\n"),
			canonical("networking", "arp", "ARP", "# ARP\n"),
			canonical("shell", evilAttr, "Attr", "# Attr\n"),
			canonical(evilCat, "odd", "Odd", "# Odd\n"),
			// A repository file in a category vor's own sheets also use.
			external("security", "cve-fixes", "CVE fixes"),
			// One name, twice: by name alone vor answers with the wiki
			// page, so the sheet is reachable only under its category.
			external("wiki", "Chaos-Engineering", "Chaos Engineering"),
			canonical("testing", "chaos-engineering", "Chaos engineering", "# Chaos\n"),
			// One name in two categories, both vor's own.
			canonical("auth", "saml", "SAML (auth)", "# SAML for sign-on\n"),
			canonical("security", "saml", "SAML (security)", "# SAML attacks\n"),
			// A sheet no URL can name: it is never listed or linked.
			canonical("a/b", "slashed", "Slashed", "# Slashed\n"),
			{Name: "mine", Category: "notes", Title: "Mine", Content: "# Mine\n", SourceKind: "user-custom", SourceTrust: "local"},
		},
	}
	vor.hits = map[string][]vorclient.Hit{
		"loop": append([]vorclient.Hit{
			hit(adr, "Decision", strings.Repeat("long ", 100)),
			hit(bash, "Loops", `for f in *; do echo "$f"; done`),
			hit(wotan, "Heartbeat", "Wotan's loop runs every second"),
			hit(ghost, "Intro", "a loop nobody can read"),
			hit(bash, "While", "while read -r line; do :; done"),
			hit(bash, "Until", "a third bash line, over the cap"),
			hit(plan, "", "the plan loops"),
		}, notHereHits...),
		// vor's ranking within the wiki category: what the first answer
		// left out comes from here.
		"loop|wiki": {
			hit(wotan, "Heartbeat", "Wotan's loop runs every second"),
			hit(wotan, "Timers", "a second loop"),
		},
		"repoonly": append([]vorclient.Hit{hit(external("eval", "baseline", "x"), "Run", "only the repository matches")}, notHereHits...),
		// What vor does with a common word: repository files take every
		// line of the plain answer, and the wiki pages come from the second.
		"father": {
			hit(adr, "Decision", "the all-father is unpublished"),
			hit(adr, "Context", "father of the unpublished"),
		},
		"father|wiki": {
			hit(wotan, "Wotan", "The all-father."),
			hit(wotan, "Wotan", "The all-father."),
			hit(ghost, "Intro", "a father nobody can read"),
			hit(external("wiki", "Chaos-Engineering", "Chaos Engineering"), "", "father of chaos"),
		},
		"half": {hit(bash, "Loops", "half a loop")},
		"saml": {
			hit(canonical("security", "saml", "", ""), "Attacks", "saml signature wrapping"),
			hit(canonical("auth", "saml", "", ""), "Flow", "saml sign-on flow"),
			hit(canonical("a/b", "slashed", "", ""), "S", "saml in a sheet no URL can name"),
		},
		evilScript: {
			hit(hostile, evilScript, evilSVG),
			{Topic: "javascript:alert(1)", Category: "shell", Section: evilImg, Line: evilAttr, SourceTrust: vorclient.TrustCanonical},
			{Topic: evilImg, Category: evilSVG, Section: "s", Line: "wiki hit for a page that does not exist", SourceTrust: "external"},
		},
	}
	vor.fail = map[string]bool{"half|wiki": true}
	srv := httptest.NewServer(vor)
	t.Cleanup(srv.Close)

	h, err := buildHandler(filepath.Join(repo, "wiki"), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return h, vor
}

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w
}

var mainRe = regexp.MustCompile(`(?s)<main class="main">(.*)</main>`)

// mainOf returns the part of a page that holds its content.
func mainOf(t *testing.T, body string) string {
	t.Helper()
	m := mainRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("page has no <main>:\n%s", body)
	}
	return m[1]
}

// wantInert fails when hostile text came through as markup: a tag the page
// template does not write, an event handler attribute, or a script URL.
func wantInert(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	body := w.Body.String()
	content := mainOf(t, body)
	for _, live := range []string{"<script", "<img", "<svg", "<iframe", "<div", "<form", "<style", "<input"} {
		if strings.Contains(content, live) {
			t.Errorf("live %s in the page content:\n%s", live, content)
		}
	}
	// Outside the content the template writes one inline script, one style,
	// one form and one input, plus the two same-origin scripts (the menu and
	// the login badge, pkg/bff), and nothing may add to them.
	for tag, want := range map[string]int{"<script>": 1, "<script src=": 2, "<style": 1, "<svg": 0, "<img": 0, "<iframe": 0} {
		if n := strings.Count(body, tag); n != want {
			t.Errorf("%d %s in the page, want %d", n, tag, want)
		}
	}
	for _, src := range regexp.MustCompile(`<script src="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		if src[1] != "/auth/nav.js" && src[1] != "/auth/auth.js" {
			t.Errorf("script from %q in the page; only the two /auth/ scripts are expected", src[1])
		}
	}
	// Every attribute the pages write is name="value" with the value's own
	// quotes escaped, so an on* name after whole attributes is a live one.
	if m := regexp.MustCompile(`(?i)<[a-z][a-z0-9]*(?:\s+[a-z-]+(?:=(?:"[^"]*"|[^\s"'>]+))?)*\s+on[a-z]+\s*=`).FindString(body); m != "" {
		t.Errorf("event handler attribute in the page: %s", m)
	}
	if m := regexp.MustCompile(`(?i)(href|src|action)\s*=\s*["']?\s*(javascript|data|vbscript):[^"'>]*`).FindString(body); m != "" {
		t.Errorf("script URL in the page: %s", m)
	}
	wantCSPHolds(t, w)
}

// wantCSPHolds: the page is served under the wiki's policy, and its inline
// blocks are the two the policy allows.
func wantCSPHolds(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	csp := w.Header().Get("Content-Security-Policy")
	if csp != wikiCSP() {
		t.Errorf("CSP = %q, want the wiki's %q", csp, wikiCSP())
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Count(csp, "'sha256-") != 2 {
		t.Errorf("CSP = %q, want exactly two hashes and no unsafe-inline", csp)
	}
	for _, tag := range []string{"script", "style"} {
		for _, m := range regexp.MustCompile(`(?s)<`+tag+`>(.*?)</`+tag+`>`).FindAllStringSubmatch(w.Body.String(), -1) {
			sum := sha256.Sum256([]byte(m[1]))
			if !strings.Contains(csp, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") {
				t.Errorf("served <%s> block is not allowed by the CSP", tag)
			}
		}
	}
	if strings.Contains(w.Body.String(), ` style="`) {
		t.Error("inline style attribute in the page; the CSP refuses those")
	}
}

func TestSearch_OffWithoutVorURL(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := buildHandler(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/search?q=x", "/search", "/sheets", "/sheet/bash"} {
		if w := get(t, h, target); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 without --vor-url", target, w.Code)
		}
	}
	w := get(t, h, "/wiki/")
	if body := w.Body.String(); w.Code != http.StatusOK || strings.Contains(body, "<form") || strings.Contains(body, `href="/sheets"`) {
		t.Errorf("GET /wiki/ = %d; the search box or the Sheets link is shown without --vor-url", w.Code)
	}

	if _, err := buildHandler(dir, "127.0.0.1:20110"); err == nil {
		t.Error("a --vor-url that is not a URL was accepted")
	}
}

func TestSearch_BoxSitsBetweenTheLinksAndTop(t *testing.T) {
	h, vor := searchFixture(t)
	w := get(t, h, "/wiki/Wotan")
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("GET /wiki/Wotan = %d", w.Code)
	}
	last := -1
	for _, part := range []string{
		`<div class="sidebar-links" data-kingdom-nav="wiki"`,
		`<form class="sidebar-search" action="/search" method="get" role="search">`,
		`<input type="search" name="q" value=""`,
		`<a href="/sheets">Sheets</a>`,
		`class="sidebar-home`,
	} {
		at := strings.Index(body, part)
		if at < 0 || at < last {
			t.Fatalf("sidebar lacks %s, or it is out of order", part)
		}
		last = at
	}
	wantCSPHolds(t, w)
	if vor.total() != 0 {
		t.Errorf("a wiki page made %d calls to vor, want 0", vor.total())
	}
}

func TestSearch_GroupsByPageAndLeavesOutTheRest(t *testing.T) {
	h, vor := searchFixture(t)
	w := get(t, h, "/search?q=loop")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /search?q=loop = %d", w.Code)
	}
	content := mainOf(t, w.Body.String())

	// Three groups, wiki pages first; one entry a page, in vor's order.
	last := -1
	for _, part := range []string{
		"4 matches for <strong>loop</strong>",
		`<h2>Wiki pages</h2>`,
		`<h3><a href="/wiki/Wotan">Wotan</a></h3>`,
		`<li><strong>Heartbeat</strong> Wotan&#39;s loop runs every second</li>`,
		// Found only by the wiki call.
		`<li><strong>Timers</strong> a second loop</li>`,
		`<h2>vor sheets</h2>`,
		`<h3><a href="/sheet/shell/bash">bash</a> <span class="page-note">shell</span></h3>`,
		`<li><strong>Loops</strong> for f in *; do echo &#34;$f&#34;; done</li>`,
		`<li><strong>While</strong> while read -r line; do :; done</li>`,
		`<h2>docs/ on GitHub</h2>`,
		`<h3><a href="https://github.com/unheaded/unheaded/blob/develop/docs/adr/ADR-900-unpublished.md">ADR-900-unpublished</a> <span class="page-note">docs/adr</span></h3>`,
		`<h3><a href="https://github.com/unheaded/unheaded/blob/develop/docs/Plan%20b&amp;c.md">Plan b&amp;c</a> <span class="page-note">docs</span></h3>`,
	} {
		at := strings.Index(content, part)
		if at < 0 || at < last {
			t.Fatalf("results lack %s, or it is out of order:\n%s", part, content)
		}
		last = at
	}
	if n := strings.Count(content, "<h3>"); n != 4 {
		t.Errorf("%d results, want 4:\n%s", n, content)
	}
	if n := strings.Count(content, "Heartbeat"); n != 1 {
		t.Errorf("a line both answers hold is shown %d times, want 1", n)
	}
	if strings.Contains(content, "over the cap") {
		t.Errorf("a third line of one topic is shown, want at most %d", searchPerTopic)
	}
	if !strings.Contains(content, "long long") || !strings.Contains(content, "…</li>") ||
		strings.Contains(content, strings.Repeat("long ", 50)) {
		t.Error("a long matching line was not cut")
	}

	// A wiki page not on disk, and repository files that are not under
	// docs/, not in this copy, not files, or not where the name says.
	for _, hidden := range []string{"Ghost", "nobody can read", "never linked", "moved-away", "baseline", "escape", "not-markdown", "eval", "Outside"} {
		if strings.Contains(w.Body.String(), hidden) {
			t.Errorf("results show %q:\n%s", hidden, content)
		}
	}
	if !strings.Contains(w.Body.String(), `name="q" value="loop"`) {
		t.Error("the search box does not hold the query")
	}
	wantCSPHolds(t, w)

	// What vor was asked: everything, and the wiki category on its own.
	vor.mu.Lock()
	searches := append([]string(nil), vor.searches...)
	vor.mu.Unlock()
	want := []string{"limit=500&match=word&per_topic=2&q=loop", "category=wiki&limit=200&match=word&per_topic=2&q=loop"}
	if len(searches) != 2 || searches[0] != want[0] || searches[1] != want[1] {
		t.Errorf("vor was asked %q, want %q", searches, want)
	}
}

// TestSearch_WikiPagesFromTheirOwnCall: the plain answer holds repository
// files alone, and the wiki pages still come.
func TestSearch_WikiPagesFromTheirOwnCall(t *testing.T) {
	h, vor := searchFixture(t)
	w := get(t, h, "/search?q=father")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /search?q=father = %d", w.Code)
	}
	content := mainOf(t, w.Body.String())
	last := -1
	for _, part := range []string{
		`<h3><a href="/wiki/Wotan">Wotan</a></h3>`,
		`<li><strong>Wotan</strong> The all-father.</li>`,
		`<h3><a href="/wiki/Chaos-Engineering">Chaos Engineering</a></h3>`,
		`<li>father of chaos</li>`,
		`docs/adr/ADR-900-unpublished.md`,
	} {
		at := strings.Index(content, part)
		if at < 0 || at < last {
			t.Fatalf("results lack %s, or it is out of order:\n%s", part, content)
		}
		last = at
	}
	if n := strings.Count(content, "The all-father."); n != 1 {
		t.Errorf("a line vor gave twice is shown %d times, want 1", n)
	}
	if strings.Contains(content, "Ghost") || strings.Contains(content, "/sheet/") {
		t.Errorf("results show a page that is not here, or a sheet:\n%s", content)
	}
	wantCSPHolds(t, w)

	// vor answers the first question and not the second: the first stands.
	before := vor.total()
	w = get(t, h, "/search?q=half")
	if w.Code != http.StatusOK || !strings.Contains(mainOf(t, w.Body.String()), `<li><strong>Loops</strong> half a loop</li>`) {
		t.Errorf("GET /search?q=half = %d, want 200 and the bash sheet:\n%s", w.Code, mainOf(t, w.Body.String()))
	}
	if got := vor.total() - before; got != 2 {
		t.Errorf("%d calls to vor, want 2", got)
	}
}

// TestSearch_OldVor: a vor that ignores category, limit and per_topic gives
// the same groups, with no line more per topic than a new one would.
func TestSearch_OldVor(t *testing.T) {
	h, vor := searchFixture(t)
	vor.old = true
	w := get(t, h, "/search?q=loop")
	content := mainOf(t, w.Body.String())
	if w.Code != http.StatusOK || !strings.Contains(content, "4 matches for <strong>loop</strong>") {
		t.Fatalf("GET /search?q=loop = %d:\n%s", w.Code, content)
	}
	if strings.Contains(content, "over the cap") || strings.Contains(content, "never linked") {
		t.Errorf("an old vor's answer got past the wiki server's own checks:\n%s", content)
	}
	if n := strings.Count(content, "Heartbeat"); n != 1 {
		t.Errorf("Heartbeat shown %d times, want 1", n)
	}
}

func TestSearch_PlainPages(t *testing.T) {
	h, vor := searchFixture(t)
	for _, tc := range []struct {
		name, target string
		code         int
		want         string
		vorCalls     int
	}{
		{"no query", "/search", http.StatusOK, "Type a word or two", 0},
		{"empty query", "/search?q=", http.StatusOK, "Type a word or two", 0},
		{"blank query", "/search?q=+%09+", http.StatusOK, "Type a word or two", 0},
		{"too long", "/search?q=" + strings.Repeat("a", maxQueryBytes+1), http.StatusBadRequest, "too long", 0},
		{"not text", "/search?q=%ff%fe", http.StatusBadRequest, "not text", 0},
		{"no hits", "/search?q=nothing", http.StatusOK, "Nothing in the wiki, the vor sheets or docs/ matches <strong>nothing</strong>", 2},
		{"hits, none shown", "/search?q=repoonly", http.StatusOK, "Nothing in the wiki, the vor sheets or docs/ matches <strong>repoonly</strong>", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := vor.total()
			w := get(t, h, tc.target)
			if w.Code != tc.code || !strings.Contains(mainOf(t, w.Body.String()), tc.want) {
				t.Errorf("GET %s = %d, want %d and %q:\n%s", tc.target, w.Code, tc.code, tc.want, mainOf(t, w.Body.String()))
			}
			if got := vor.total() - before; got != tc.vorCalls {
				t.Errorf("%d calls to vor, want %d", got, tc.vorCalls)
			}
			if strings.Contains(w.Body.String(), "only the repository matches") || strings.Contains(w.Body.String(), "never linked") {
				t.Error("a repository hit outside docs/ is shown")
			}
			wantInert(t, w)
		})
	}
}

// TestSearch_GroupCap: a group shows its first maxGroupResults and says how
// many there were.
func TestSearch_GroupCap(t *testing.T) {
	h, vor := searchFixture(t)
	var many []vorclient.Hit
	for i := range maxGroupResults + 5 {
		many = append(many, hit(canonical("shell", "s"+strconv.Itoa(i), "S", "# S\n"), "", "x"))
	}
	vor.mu.Lock()
	vor.hits["many"] = many
	vor.mu.Unlock()
	content := mainOf(t, get(t, h, "/search?q=many").Body.String())
	if n := strings.Count(content, "<h3>"); n != maxGroupResults {
		t.Errorf("%d results shown, want %d", n, maxGroupResults)
	}
	if want := "The first 25 of 30. More words narrow it."; !strings.Contains(content, want) ||
		!strings.Contains(content, "30 matches") {
		t.Errorf("page does not say %q and 30 matches:\n%s", want, content)
	}
}

func TestSearch_HostileQueryAndHostileVor(t *testing.T) {
	h, _ := searchFixture(t)
	w := get(t, h, "/search?q="+url.QueryEscape(evilScript))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	wantInert(t, w)

	body := w.Body.String()
	for _, want := range []string{
		// The query, in the box and in the text.
		`value="&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"`,
		`<strong>&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;</strong>`,
		// vor's topic, section and line.
		`<a href="/sheet/shell/%3Cimg%20src=x%20onerror=alert%281%29%3E">&lt;img src=x onerror=alert(1)&gt;</a>`,
		`&lt;/li&gt;&lt;/ul&gt;&lt;svg onload=alert(1)&gt;`,
		// A topic named like a script URL is a path under /sheet/.
		`<a href="/sheet/shell/javascript:alert%281%29">javascript:alert(1)</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks the escaped %s:\n%s", want, mainOf(t, body))
		}
	}
	if strings.Contains(body, "does not exist") {
		t.Error("a hit that is neither a wiki page nor a vor sheet is shown")
	}

	// Other ways to break out of the box.
	for _, q := range []string{evilAttr, evilImg, evilSVG, `'"><svg/onload=alert(1)>`, "x\r\nSet-Cookie: a=b", "a\x00b", "{{.Title}}"} {
		w := get(t, h, "/search?q="+url.QueryEscape(q))
		if w.Code != http.StatusOK {
			t.Errorf("q=%q: status = %d", q, w.Code)
		}
		wantInert(t, w)
		if w.Header().Get("Set-Cookie") != "" {
			t.Errorf("q=%q set a cookie", q)
		}
	}
}

func TestSheet(t *testing.T) {
	h, _ := searchFixture(t)

	w := get(t, h, "/sheet/bash")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /sheet/bash = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"<title>Bash | (U)NHEADED Wiki</title>",
		`<h1 id="bash">Bash</h1>`,
		`for f in *; do echo &quot;$f&quot;; done`,
		`<p class="page-note">vor sheet shell/bash</p>`,
		// zsh is not a sheet vor has: the text stays without a link. A
		// sheet's [[ ]] is shell, never a wiki link.
		`<p>See zsh and [[ -f x ]].</p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sheet page lacks %s:\n%s", want, mainOf(t, body))
		}
	}
	if strings.Contains(body, "github.com") {
		t.Error("a sheet's link was rewritten to GitHub")
	}
	if strings.Contains(body, `class="active"`) {
		t.Error("a sidebar entry is marked active on a sheet page")
	}
	wantInert(t, w)

	for _, tc := range []struct{ name, target string }{
		{"unknown name, vor answers with its nearest match", "/sheet/nosuch"},
		{"another case", "/sheet/Bash"},
		{"a wiki page", "/sheet/Wotan"},
		{"a repository file", "/sheet/ADR-900-unpublished"},
		{"the operator's own sheet", "/sheet/mine"},
		{"a sheet hidden behind a wiki page of its name, by name alone", "/sheet/chaos-engineering"},
		{"no name", "/sheet/"},
		{"trailing slash", "/sheet/bash/"},
		{"dots", "/sheet/..%2f..%2fapi%2ftopics"},
		{"too long", "/sheet/" + strings.Repeat("a", maxSheetNameBytes+1)},
		{"no such sheet in the category", "/sheet/auth/nosuch"},
		{"no such category", "/sheet/nosuch/saml"},
		{"the sheet of another category", "/sheet/networking/bash"},
		{"a wiki page under its category", "/sheet/wiki/Chaos-Engineering"},
		{"a wiki page under its category", "/sheet/wiki/Wotan"},
		{"a repository file under its category", "/sheet/security/cve-fixes"},
		{"the operator's own sheet under its category", "/sheet/notes/mine"},
		{"three segments", "/sheet/a/b/c"},
		{"a category with a slash", "/sheet/a%2Fb/slashed"},
		{"no name under a category", "/sheet/shell/"},
		{"dots as the category, escaped", "/sheet/%2e%2e/bash"},
		{"dots as the name", "/sheet/shell/%2e%2e"},
		{"category too long", "/sheet/" + strings.Repeat("a", maxSheetNameBytes+1) + "/bash"},
		{"name too long under a category", "/sheet/shell/" + strings.Repeat("a", maxSheetNameBytes+1)},
	} {
		w := get(t, h, tc.target)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: GET %s = %d, want 404", tc.name, tc.target, w.Code)
		}
		for _, hidden := range []string{"Not for this server", "# Mine", "All-father"} {
			if strings.Contains(w.Body.String(), hidden) {
				t.Errorf("%s: GET %s shows a topic that is not a vor sheet", tc.name, tc.target)
			}
		}
	}
}

// TestSheet_UncleanPathsAreNotSheets: the mux cleans "//" and ".." away
// with a redirect before the handler sees them, so neither can name a
// category.
func TestSheet_UncleanPathsAreNotSheets(t *testing.T) {
	h, _ := searchFixture(t)
	for target, want := range map[string]string{
		"/sheet/../x":         "/x",
		"/sheet/shell/../../": "/",
		"/sheet//bash":        "/sheet/bash",
	} {
		w := get(t, h, target)
		if w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != want {
			t.Errorf("GET %s = %d to %q, want a redirect to %s", target, w.Code, w.Header().Get("Location"), want)
		}
	}
}

// TestSheet_ByCategory: /sheet/<category>/<name> opens the sheet of that
// category, which is the only way to reach both sheets of one name.
func TestSheet_ByCategory(t *testing.T) {
	h, vor := searchFixture(t)
	for _, tc := range []struct{ target, want, foot string }{
		{"/sheet/auth/saml", "SAML for sign-on", "vor sheet auth/saml"},
		{"/sheet/security/saml", "SAML attacks", "vor sheet security/saml"},
		// The wiki page of this name is larger and wins the name; the
		// category still finds vor's own sheet.
		{"/sheet/testing/chaos-engineering", `<h1 id="chaos">Chaos</h1>`, "vor sheet testing/chaos-engineering"},
		{"/sheet/shell/bash", `<h1 id="bash">Bash</h1>`, "vor sheet shell/bash"},
		{"/sheet/shell/" + url.PathEscape(evilImg), "inline", "vor sheet shell/&lt;img"},
		{"/sheet/" + url.PathEscape(evilCat) + "/odd", `<h1 id="odd">Odd</h1>`, "/odd</p>"},
	} {
		w := get(t, h, tc.target)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", tc.target, w.Code)
			continue
		}
		wantInert(t, w)
		content := mainOf(t, w.Body.String())
		if !strings.Contains(content, tc.want) || !strings.Contains(content, tc.foot) {
			t.Errorf("GET %s lacks %q or %q:\n%s", tc.target, tc.want, tc.foot, content)
		}
	}

	// The old form still opens a name only one topic has.
	if w := get(t, h, "/sheet/bash"); w.Code != http.StatusOK {
		t.Errorf("GET /sheet/bash = %d, want 200", w.Code)
	}
	if w := get(t, h, "/sheet/tcp"); w.Code != http.StatusOK {
		t.Errorf("GET /sheet/tcp = %d, want 200", w.Code)
	}

	// A vor from before 2026-11-12 ignores the category and answers with
	// the first sheet of the name: the other one is a 404, not the wrong
	// page.
	vor.old = true
	if w := get(t, h, "/sheet/auth/saml"); w.Code != http.StatusOK {
		t.Errorf("old vor: GET /sheet/auth/saml = %d, want 200", w.Code)
	}
	if w := get(t, h, "/sheet/security/saml"); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "sign-on") {
		t.Errorf("old vor: GET /sheet/security/saml = %d, want 404 and not the auth sheet", w.Code)
	}
}

// TestSearch_SheetLinksCarryTheCategory: two sheets of one name are two
// results, each linked under its own category.
func TestSearch_SheetLinksCarryTheCategory(t *testing.T) {
	h, _ := searchFixture(t)
	w := get(t, h, "/search?q=saml")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /search?q=saml = %d", w.Code)
	}
	content := mainOf(t, w.Body.String())
	for _, want := range []string{
		"2 matches for <strong>saml</strong>",
		`<h3><a href="/sheet/security/saml">saml</a> <span class="page-note">security</span></h3>`,
		`<h3><a href="/sheet/auth/saml">saml</a> <span class="page-note">auth</span></h3>`,
	} {
		if !strings.Contains(content, want) {
			t.Errorf("results lack %s:\n%s", want, content)
		}
	}
	if strings.Contains(content, "slashed") || strings.Contains(content, "no URL can name") {
		t.Errorf("a sheet no URL can name is shown:\n%s", content)
	}
	for _, m := range regexp.MustCompile(`<h3><a href="(/sheet/[^"]+)"`).FindAllStringSubmatch(content, -1) {
		if got := get(t, h, m[1]); got.Code != http.StatusOK {
			t.Errorf("search link %s = %d, want 200", m[1], got.Code)
		}
	}
}

// TestSearch_AsksForWords: a reader searches for words, so "ccna" must not
// find KRB5CCNAME. Both calls ask vor for match=word.
func TestSearch_AsksForWords(t *testing.T) {
	h, vor := searchFixture(t)
	if w := get(t, h, "/search?q=loop"); w.Code != http.StatusOK {
		t.Fatalf("GET /search?q=loop = %d", w.Code)
	}
	vor.mu.Lock()
	defer vor.mu.Unlock()
	if len(vor.searches) != 2 {
		t.Fatalf("%d searches, want 2", len(vor.searches))
	}
	for _, raw := range vor.searches {
		v, err := url.ParseQuery(raw)
		if err != nil || v.Get("match") != "word" {
			t.Errorf("search %q does not ask for match=word", raw)
		}
	}
}

func TestSheet_HostileContent(t *testing.T) {
	h, _ := searchFixture(t)
	w := get(t, h, "/sheet/"+url.PathEscape(evilImg))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	wantInert(t, w)
	body := w.Body.String()
	for _, want := range []string{
		`<title>&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt; | (U)NHEADED Wiki</title>`,
		`<p class="page-note">vor sheet shell/&lt;img src=x onerror=alert(1)&gt;</p>`,
		// The renderer drops raw HTML, block or inline, and empties a script URL.
		`<p><!-- raw HTML omitted --> inline</p>`,
		`<p><a href="">click</a> <a href="">data</a></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s:\n%s", want, mainOf(t, body))
		}
	}
}

func TestSheets_ListsOnlyWhatSheetCanShow(t *testing.T) {
	h, vor := searchFixture(t)
	w := get(t, h, "/sheets")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /sheets = %d:\n%s", w.Code, w.Body.String())
	}
	wantInert(t, w)
	content := mainOf(t, w.Body.String())

	// Categories in order, sheets in order under them.
	last := -1
	for _, part := range []string{
		`9 vor sheets in 6 categories.`,
		`<a href="#cat-0">&lt;svg onload=alert(1)&gt; &amp; co</a>`,
		`<h2 id="cat-0">&lt;svg onload=alert(1)&gt; &amp; co</h2>`,
		`<li><a href="/sheet/%3Csvg%20onload=alert%281%29%3E%20&amp;%20co/odd">odd</a> <span class="page-note">Odd</span></li>`,
		`<h2 id="cat-1">auth</h2>`,
		`<li><a href="/sheet/auth/saml">saml</a> <span class="page-note">SAML (auth)</span></li>`,
		`<h2 id="cat-2">networking</h2>`,
		`<li><a href="/sheet/networking/arp">arp</a> <span class="page-note">ARP</span></li>`,
		`<li><a href="/sheet/networking/tcp">tcp</a> <span class="page-note">TCP</span></li>`,
		`<h2 id="cat-3">security</h2>`,
		`<li><a href="/sheet/security/saml">saml</a> <span class="page-note">SAML (security)</span></li>`,
		`<h2 id="cat-4">shell</h2>`,
		`<li><a href="/sheet/shell/%22%20onmouseover=%22alert%281%29">&#34; onmouseover=&#34;alert(1)</a> <span class="page-note">Attr</span></li>`,
		`<li><a href="/sheet/shell/%3Cimg%20src=x%20onerror=alert%281%29%3E">&lt;img src=x onerror=alert(1)&gt;</a> <span class="page-note">&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;</span></li>`,
		`<li><a href="/sheet/shell/bash">bash</a> <span class="page-note">Bash</span></li>`,
		`<h2 id="cat-5">testing</h2>`,
		`<li><a href="/sheet/testing/chaos-engineering">chaos-engineering</a> <span class="page-note">Chaos engineering</span></li>`,
	} {
		at := strings.Index(content, part)
		if at < 0 || at < last {
			t.Fatalf("listing lacks %s, or it is out of order:\n%s", part, content)
		}
		last = at
	}
	if !strings.Contains(content, `<a href="#cat-2">networking</a>`) {
		t.Error("the category index does not link to its heading")
	}

	// Wiki pages, repository files (even in a category the sheets use), the
	// operator's sheets, and a sheet no URL can name.
	for _, hidden := range []string{"Wotan", "Ghost", "ADR-900", "cve-fixes", "CVE fixes", "mine", "Mine", "notes", "Chaos-Engineering", "Chaos Engineering", "slashed", "a/b"} {
		if strings.Contains(content, hidden) {
			t.Errorf("listing shows %q:\n%s", hidden, content)
		}
	}
	// The listing says which topics are vor's own and in which category,
	// and every sheet is linked under its category: one call, no fetches.
	if n := vor.total() - vor.count("/api/topics"); n != 0 {
		t.Errorf("%d calls to vor besides the listing, want 0", n)
	}

	// Every link in the listing opens, and there is one for each sheet.
	links := regexp.MustCompile(`<li><a href="(/sheet/[^"]+)"`).FindAllStringSubmatch(content, -1)
	if len(links) != 9 {
		t.Errorf("%d links in the listing, want 9", len(links))
	}
	for _, m := range links {
		if got := get(t, h, html.UnescapeString(m[1])); got.Code != http.StatusOK {
			t.Errorf("listed link %s = %d, want 200", m[1], got.Code)
		}
	}

	// The listing is kept: a second view asks vor nothing.
	before := vor.total()
	if again := get(t, h, "/sheets"); again.Code != http.StatusOK || again.Body.String() != w.Body.String() {
		t.Errorf("second GET /sheets = %d, or a different page", again.Code)
	}
	if got := vor.total() - before; got != 0 {
		t.Errorf("second view made %d calls to vor, want 0", got)
	}
}

func TestSheets_NothingToList(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&fakeVor{topics: []vorclient.Topic{external("wiki", "Home", "Home")}})
	t.Cleanup(srv.Close)
	h, err := buildHandler(dir, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	w := get(t, h, "/sheets")
	if w.Code != http.StatusOK || !strings.Contains(mainOf(t, w.Body.String()), "vor has no sheets of its own to list.") {
		t.Errorf("GET /sheets = %d:\n%s", w.Code, w.Body.String())
	}
}

// TestVorDown: a vor that does not answer costs the three vor pages, each a
// plain 503 page, and nothing else.
func TestVorDown(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Reserved port 1: nothing listens.
	h, err := buildHandler(dir, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/search?q=" + url.QueryEscape(evilScript), "/sheets", "/sheets", "/sheet/bash"} {
		w := get(t, h, target)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s = %d, want 503", target, w.Code)
		}
		content := mainOf(t, w.Body.String())
		if !strings.Contains(content, "vor did not answer") || !strings.Contains(content, "The wiki pages are not affected.") {
			t.Errorf("GET %s does not say what happened:\n%s", target, content)
		}
		if strings.Contains(w.Body.String(), "127.0.0.1:1") || strings.Contains(w.Body.String(), "connection refused") {
			t.Errorf("GET %s shows the reader the error text", target)
		}
		wantInert(t, w)
	}
	for _, target := range []string{"/wiki/", "/health", "/search"} {
		if w := get(t, h, target); w.Code != http.StatusOK {
			t.Errorf("GET %s = %d with vor down, want 200", target, w.Code)
		}
	}
}

// TestVorBroken: a vor that answers nonsense is a 503 page too.
func TestVorBroken(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><script>alert(1)</script>`))
	}))
	t.Cleanup(srv.Close)
	h, err := buildHandler(dir, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/search?q=x", "/sheets", "/sheet/bash"} {
		w := get(t, h, target)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s = %d, want 503", target, w.Code)
		}
		wantInert(t, w)
	}
}

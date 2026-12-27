// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"unheaded/pkg/httputil"
)

// The cases of raft/tests/test_zhen_page_policy.py under their own names. The
// pages show model output and retrieved text, some of it from an `external`
// source. Three things hold them: each is a constant file with no inline
// script, style or handler; everything it loads is this origin's own file;
// and it is sent with a policy that says so to the browser. The policy before
// and after a login is internal/gate's test.

var (
	// A tag that makes the browser fetch something: its src or href must be
	// this origin's own path. <a href> is a link a person follows.
	loadingTag = regexp.MustCompile(`(?i)<(script|link|img|iframe|frame|embed|object|source|video|audio|track|base)\b([^>]*)>`)
	urlAttr    = regexp.MustCompile(`(?i)\b(?:src|href|data|srcset|poster)\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
	external   = regexp.MustCompile(`(?i)^\s*(?:[a-z][a-z0-9+.-]*:|//)`) // a scheme, or a host with none
	fontHosts  = []string{"fonts.googleapis.com", "fonts.gstatic.com"}
)

// loads is every URL a page makes the browser fetch.
func loads(html string) []string {
	var out []string
	for _, tag := range loadingTag.FindAllStringSubmatch(html, -1) {
		for _, attr := range urlAttr.FindAllStringSubmatch(tag[2], -1) {
			out = append(out, strings.Trim(attr[1], `"'`))
		}
	}
	return out
}

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(files, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// embedded lists the files under dir, as paths in the binary.
func embedded(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := fs.WalkDir(files, dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func pages(t *testing.T) []string { return embedded(t, "pages") }

// static is the static files with one of the endings given.
func static(t *testing.T, exts ...string) []string {
	return slices.DeleteFunc(embedded(t, "static"), func(p string) bool { return !slices.Contains(exts, path.Ext(p)) })
}

// site is the pages, the static files and one JSON route, as the app wraps
// them.
func site(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	for pattern, name := range map[string]string{"GET /{$}": ChatPage, "GET /view/source": SourcePage} {
		h, err := Page(name)
		if err != nil {
			t.Fatal(err)
		}
		mux.Handle(pattern, h)
	}
	h, err := Static()
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("GET /static/", h)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return Closed(mux)
}

func get(h http.Handler, target string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "http://zhen.test/", nil)
	r.URL.Path, r.URL.RawQuery, _ = strings.Cut(target, "?")
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func policy(w *httptest.ResponseRecorder) map[string]string {
	out := map[string]string{}
	for part := range strings.SplitSeq(w.Header().Get("Content-Security-Policy"), ";") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), " ")
		out[k] = v
	}
	return out
}

func checkHeaders(t *testing.T, what string, w *httptest.ResponseRecorder, want map[string]string) {
	t.Helper()
	if got := policy(w); !maps.Equal(got, want) {
		t.Errorf("%s: policy %v, want %v", what, got, want)
	}
	for k, v := range map[string]string{
		"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY",
	} {
		if got := w.Header().Values(k); !slices.Equal(got, []string{v}) {
			t.Errorf("%s: %s %q, want %q", what, k, got, v)
		}
	}
}

var (
	pagePolicy = map[string]string{
		"default-src": "'none'", "script-src": "'self'", "style-src": "'self'", "connect-src": "'self'",
		"img-src": "'none'", "base-uri": "'none'", "form-action": "'none'", "frame-ancestors": "'none'",
	}
	closedPolicy = map[string]string{
		"default-src": "'none'", "base-uri": "'none'", "form-action": "'none'", "frame-ancestors": "'none'",
	}
)

// ── the helpers themselves: a test that cannot fail proves nothing ──────

func TestTheScanSeesAnExternalLoad(t *testing.T) {
	for _, html := range []string{
		`<link href="https://fonts.googleapis.com/css2?family=X" rel="stylesheet">`,
		`<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>`,
		`<script src="//cdn.example/x.js"></script>`,
		`<script src='http://cdn.example/x.js'></script>`,
		`<img src=https://example.org/a.png>`,
		`<link rel="stylesheet" href="data:text/css,body{}">`,
	} {
		if !slices.ContainsFunc(loads(html), external.MatchString) {
			t.Errorf("not seen: %s", html)
		}
	}
}

func TestTheScanPassesAnOwnFileAndAPlainLink(t *testing.T) {
	for _, html := range []string{
		`<link rel="stylesheet" href="/static/chat.css">`,
		`<script src="/auth/nav.js"></script>`,
		`<a href="http://localhost:20001" target="_blank" rel="noopener">Kanban</a>`,
	} {
		if slices.ContainsFunc(loads(html), external.MatchString) {
			t.Errorf("taken for a load: %s", html)
		}
	}
}

// ── the files ───────────────────────────────────────────────────────────

func TestThereArePagesAndStaticFilesToCheck(t *testing.T) {
	if got := pages(t); !slices.Equal(got, []string{"pages/chat.html", "pages/source-view.html"}) {
		t.Errorf("pages %v", got)
	}
	want := []string{"static/chat.css", "static/chat.js", "static/source-view.css", "static/source-view.js"}
	if got := static(t, ".js", ".css"); !slices.Equal(got, want) {
		t.Errorf("static files %v", got)
	}
	// A page under static/ would be served by the static route, with no
	// policy of its own.
	if got := static(t, ".html", ".htm", ".svg"); len(got) != 0 {
		t.Errorf("static/ holds %v", got)
	}
}

func TestWebFilesMatchPython(t *testing.T) {
	raft := filepath.Join("..", "..", "..", "..", "raft")
	if _, err := os.Stat(filepath.Join(raft, "pages")); errors.Is(err, fs.ErrNotExist) {
		t.Skip("raft/pages is gone: these are the only copies")
	}
	for _, dir := range []string{"pages", "static"} {
		var theirs []string
		err := filepath.WalkDir(filepath.Join(raft, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(raft, p)
			if err != nil {
				return err
			}
			theirs = append(theirs, filepath.ToSlash(rel))
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if ours, err := fs.ReadFile(files, filepath.ToSlash(rel)); err != nil || !bytes.Equal(ours, b) {
				t.Errorf("%s is not the file under raft/ (%v)", rel, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if ours := embedded(t, dir); !slices.Equal(ours, theirs) {
			t.Errorf("%s: %v here, %v under raft/", dir, ours, theirs)
		}
	}
}

func TestAPageLoadsOnlyThisOriginsFiles(t *testing.T) {
	for _, page := range pages(t) {
		urls := loads(read(t, page))
		if len(urls) == 0 {
			t.Errorf("%s loads nothing at all: the scan is not reading it", page)
		}
		for _, u := range urls {
			if external.MatchString(u) || !strings.HasPrefix(u, "/") {
				t.Errorf("%s loads %s", page, u)
			}
		}
	}
}

func TestAPageHasNoInlineScriptStyleOrHandler(t *testing.T) {
	script := regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)
	src := regexp.MustCompile(`\bsrc\s*=`)
	inline := regexp.MustCompile(`(?i)<style\b|\s(?:style|on[a-z]+)\s*=|javascript:`)
	for _, page := range pages(t) {
		html := read(t, page)
		scripts := script.FindAllStringSubmatch(html, -1)
		if len(scripts) == 0 {
			t.Errorf("%s has no script", page)
		}
		for _, s := range scripts {
			if !src.MatchString(s[1]) || strings.TrimSpace(s[2]) != "" {
				t.Errorf("%s has an inline script: %s", page, s[0])
			}
		}
		if got := inline.FindAllString(html, -1); got != nil {
			t.Errorf("%s holds %q", page, got)
		}
	}
}

func TestAStaticFileNamesNoOtherHost(t *testing.T) {
	cssURL := regexp.MustCompile(`url\(\s*["']?([^"')]+)`)
	// A string that starts with a scheme or a bare host: something to fetch.
	jsURL := regexp.MustCompile("[\"'`](?:[a-z][a-z0-9+.-]*:)?//[A-Za-z0-9\\[]")
	jsImport := regexp.MustCompile(`importScripts|\bimport\s*\(`)
	for _, name := range static(t, ".js", ".css") {
		text := read(t, name)
		for _, host := range fontHosts {
			if strings.Contains(text, host) {
				t.Errorf("%s names %s", name, host)
			}
		}
		if path.Ext(name) == ".css" {
			if strings.Contains(text, "@import") {
				t.Errorf("%s has an @import", name)
			}
			for _, m := range cssURL.FindAllStringSubmatch(text, -1) {
				if external.MatchString(m[1]) {
					t.Errorf("%s fetches %s", name, m[1])
				}
			}
			continue
		}
		if got := append(jsURL.FindAllString(text, -1), jsImport.FindAllString(text, -1)...); len(got) != 0 {
			t.Errorf("%s holds %q", name, got)
		}
	}
}

// Markup a script builds is under the same policy: a style attribute or an
// on* attribute in it would be refused by the browser, and the handler with
// it. Assigning element.style or element.onclick is not markup.
func TestAScriptWritesNoInlineStyleOrHandlerIntoThePage(t *testing.T) {
	for _, bad := range []*regexp.Regexp{
		regexp.MustCompile("\\s(?:style|on[a-z]+)=[\"'\\\\$`]"),
		regexp.MustCompile(`\beval\s*\(|\bnew\s+Function\b|\bdocument\.write\b`),
		regexp.MustCompile("set(?:Timeout|Interval)\\(\\s*[\"'`]"),
	} {
		for _, name := range static(t, ".js") {
			if got := bad.FindAllString(read(t, name), -1); got != nil {
				t.Errorf("%s holds %q", name, got)
			}
		}
	}
}

// set is the first group of every match.
func set(re, text string) map[string]bool {
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(text, -1) {
		out[m[1]] = true
	}
	return out
}

// A listener attached to an id the page does not have throws at load and
// takes every later handler with it, and no browser runs in these tests.
func TestEveryElementTheChatScriptWiresIsInThePage(t *testing.T) {
	html, js := read(t, "pages/chat.html"), read(t, "static/chat.js")
	inPage := set(`\bid="([^"]+)"`, html)
	built := set(`\bid="([^"$]+)"`, js) // ids in markup the script builds
	wired := set(`onClick\('([^']+)'`, js)
	for _, id := range []string{"btn", "history-go", "history-all", "dash-refresh", "remove-file", "upload-btn"} {
		if !wired[id] {
			t.Errorf("the script does not wire %s", id)
		}
	}
	for id := range wired {
		if !inPage[id] {
			t.Errorf("wired and not in the page: %s", id)
		}
	}
	for id := range set(`getElementById\('([^']+)'\)`, js) {
		if !inPage[id] && !built[id] {
			t.Errorf("looked up and not there: %s", id)
		}
	}
	// switchTab builds the view ids from the tab names.
	tabs := regexp.MustCompile(`<button id="tab-([a-z]+)"[^>]*data-tab="([a-z]+)"`).FindAllStringSubmatch(html, -1)
	if len(tabs) == 0 {
		t.Error("the page has no tab")
	}
	for _, tab := range tabs {
		if tab[1] != tab[2] || !inPage[tab[1]+"-view"] {
			t.Errorf("tab %v has no view", tab[1:])
		}
	}
	// Every operator button has a function behind it, and the other way round.
	ops := set(`data-op="([^"]+)"`, html)
	table := regexp.MustCompile(`(?s)const OP_ACTIONS = \{(.*?)\};`).FindStringSubmatch(js)
	if table == nil || len(ops) == 0 || !maps.Equal(ops, set(`'([a-z-]+)':`, table[1])) {
		t.Errorf("operator buttons %v do not match OP_ACTIONS", ops)
	}
	if n := len(regexp.MustCompile(`data-ask="[^"]+"`).FindAllString(html, -1)); n != 8 {
		t.Errorf("%d suggestions, want 8", n)
	}
	for _, selector := range []string{".tab-bar button[data-tab]", "#suggestions button[data-ask]", ".op-actions button[data-op]"} {
		if !strings.Contains(js, selector) {
			t.Errorf("the script does not use %s", selector)
		}
	}
}

// function is the source of one top-level function of the script, to the
// next one.
func function(t *testing.T, js, name string) string {
	t.Helper()
	starts := regexp.MustCompile(`(?m)^(?:async )?function (\w+)\(`).FindAllStringSubmatchIndex(js, -1)
	for i, m := range starts {
		if js[m[2]:m[3]] != name {
			continue
		}
		if i+1 < len(starts) {
			return js[m[0]:starts[i+1][0]]
		}
		return js[m[0]:]
	}
	t.Fatalf("the script has no function %s", name)
	return ""
}

// between is the text from one mark to the next.
func between(t *testing.T, text, from, to string) string {
	t.Helper()
	_, rest, ok := strings.Cut(text, from)
	got, _, ok2 := strings.Cut(rest, to)
	if !ok || !ok2 {
		t.Fatalf("no %q before %q", from, to)
	}
	return got
}

const (
	loginStart = "getElementById('login-form').addEventListener('submit'"
	loginEnd   = "getElementById('login-logout').addEventListener"
)

// holds checks a piece of the script for what it must and must not hold.
func holds(t *testing.T, what, text string, must, not []string) {
	t.Helper()
	for _, s := range must {
		if !strings.Contains(text, s) {
			t.Errorf("%s does not hold %s", what, s)
		}
	}
	for _, s := range not {
		if strings.Contains(text, s) {
			t.Errorf("%s holds %s", what, s)
		}
	}
}

// Every state-changing request of the page carries the app's token and the
// header the front asks for; login, logout and the redeem of a held call go
// to this origin and nothing goes to the daemon.
func TestThePageSendsItsHeadersOnSameOriginPosts(t *testing.T) {
	js := read(t, "static/chat.js")
	holds(t, "the fetch wrapper", between(t, js, "window.fetch = function", "return realFetch"),
		[]string{"X-Zhen-CSRF", "zhen_csrf", "headers.set('X-Requested-With', 'unheaded')"}, nil)
	holds(t, "the page", read(t, "pages/chat.html")+js,
		[]string{"'/auth/login'", "'/auth/logout'", "'/api/v1/agent/confirm'", "mfa_required"}, []string{":20111"})
}

// D-03: stats need a login and were fetched once at page load, so the
// sidebar showed "?" after logging in. One refreshStats, called at load and
// from the login handler; before login it says so.
func TestThePageRefetchesStatsAfterLogin(t *testing.T) {
	js := read(t, "static/chat.js")
	const fetch = "fetch(API + '/api/v1/stats')"
	holds(t, "refreshStats", function(t, js, "refreshStats"), []string{fetch, "log in to see"}, []string{"'?'"})
	holds(t, "checkHealth", function(t, js, "checkHealth"), []string{"refreshStats()"}, []string{fetch})
	_, welcome, ok := strings.Cut(js, "// Welcome")
	if !ok {
		t.Fatal("the script has no welcome")
	}
	holds(t, "the welcome", welcome, []string{"refreshStats()"}, []string{fetch, "|| '?'"})
	holds(t, "the login handler", between(t, js, loginStart, loginEnd), []string{"refreshStats()"}, nil)
}

// D-03: a 401 on the chat send puts the question back in the box and sends
// nothing again by itself; only the first login of a page load reloads it.
func TestThePageKeepsTheQuestionWhenTheSessionHasEnded(t *testing.T) {
	js := read(t, "static/chat.js")
	holds(t, "the 401 branch", between(t, function(t, js, "ask"), "r.status === 401", "return;"), []string{"qInput.value = question"}, []string{"qInput.value = ''", "ask(", "fetch("})
	login := between(t, js, loginStart, loginEnd)
	holds(t, "the login handler", login, []string{"loadedLoggedIn"}, nil)
	if n := strings.Count(login, "location.reload()"); n != 1 {
		t.Errorf("the login handler reloads the page in %d places", n)
	}
}

// needNode is the path of node. Without it a check of the page is skipped,
// but not in CI, where a skip would pass for a check that ran.
func needNode(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil && os.Getenv("CI") != "" {
		t.Fatal("node is not installed, and CI is set: the page's checks have to run here")
	}
	if err != nil {
		t.Skip("node not installed")
	}
	return node
}

// The server cleans the name a model gave a file (internal/ops, fileName), and
// the page saves it under what the server says, in each of the ways a header
// can say it.
func TestThePageSavesAFileUnderTheServersName(t *testing.T) {
	js := read(t, "static/chat.js")
	holds(t, "the download", function(t, js, "downloadFile"), []string{"a.download = savedName(r.headers.get('Content-Disposition'));"}, []string{"a.download = filename"})
	node := needNode(t)
	names := []string{"a.txt", "a b.txt", `say "hi" \\ there.txt`, "naïve; x.txt", "100%.txt"}
	var headers []string
	for _, n := range names {
		headers = append(headers, mime.FormatMediaType("attachment", map[string]string{"filename": n}))
	}
	names, headers = append(names, "output.txt", "output.txt"), append(headers, "attachment", "")
	in, err := json.Marshal(headers)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "-e", function(t, js, "savedName")+"\nconsole.log(JSON.stringify("+string(in)+".map(savedName)))").Output()
	var got []string
	if err != nil || json.Unmarshal(out, &got) != nil || !slices.Equal(got, names) {
		t.Errorf("%q, %v\nwant %q\nfrom %q", got, err, names, headers)
	}
}

// The tabs are shown and hidden with the hidden attribute. The stylesheet
// sets display on the views, which would show a hidden one without this rule.
func TestAHiddenViewStaysHidden(t *testing.T) {
	if !regexp.MustCompile(`\[hidden\]\s*\{\s*display:\s*none\s*!important;\s*\}`).MatchString(read(t, "static/chat.css")) {
		t.Error("chat.css has no [hidden] rule")
	}
	html := read(t, "pages/chat.html")
	for _, want := range []string{`<div id="search-view" hidden>`, `<div id="history-view" hidden>`, `<div id="dashboard-view" hidden>`, `<div id="chat-view">`} {
		if !strings.Contains(html, want) {
			t.Errorf("chat.html does not hold %s", want)
		}
	}
}

func TestNoFontFileAndNoFontFaceIsInTheTree(t *testing.T) {
	if got := static(t, ".woff", ".woff2", ".ttf", ".otf"); len(got) != 0 {
		t.Errorf("font files %v", got)
	}
	for _, name := range static(t, ".css", ".js") {
		if strings.Contains(read(t, name), "@font-face") {
			t.Errorf("%s has a @font-face", name)
		}
	}
}

// ── the headers ─────────────────────────────────────────────────────────

func TestAPageIsTheConstantFileWithItsPolicy(t *testing.T) {
	h := site(t)
	for _, c := range []struct{ target, file string }{
		{"/", "pages/chat.html"},
		{"/?q=<script>", "pages/chat.html"},
		{"/view/source", "pages/source-view.html"},
		{"/view/source?id=x", "pages/source-view.html"},
		{`/view/source?id="><script>alert(1)</script>`, "pages/source-view.html"},
		{"/view/source?path=</title><svg onload=alert(1)>", "pages/source-view.html"},
	} {
		w := get(h, c.target)
		if w.Code != http.StatusOK || w.Body.String() != read(t, c.file) {
			t.Errorf("%s: %d, not the constant file", c.target, w.Code)
		}
		if got := w.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("%s: type %q", c.target, got)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control %q", c.target, got)
		}
		checkHeaders(t, c.target, w, pagePolicy)
	}
}

func TestAPagesPolicyNamesNoHostAndNothingUnsafe(t *testing.T) {
	for _, target := range []string{"/", "/view/source?id=x"} {
		w := get(site(t), target)
		if n := len(w.Header().Values("Content-Security-Policy")); n != 1 {
			t.Errorf("%s: %d policies", target, n)
		}
		raw := w.Header().Get("Content-Security-Policy")
		for _, bad := range []string{"unsafe", "*", "http", "data:", "blob:", "font-src", fontHosts[0], fontHosts[1]} {
			if strings.Contains(raw, bad) {
				t.Errorf("%s: the policy holds %q: %s", target, bad, raw)
			}
		}
	}
}

func TestAPageIsNotServedWithoutItsHeaders(t *testing.T) {
	h, err := Static()
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"/static/index.html", "/static/chat.html", "/static/source-view.html", "/static/../pages/chat.html",
		"/static/../pages/source-view.html", "/static/", "/static", "/static/fonts", "/static/fonts/",
		"/static/chat.js/", "/static//chat.js", "/static/./chat.js", "/static/web.go", "/chat.js",
	} {
		// The handler itself, with no mux before it to clean the path.
		if w := get(h, target); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
	if _, err := Page("no-such.html"); err == nil {
		t.Error("a page that is not in the binary was taken")
	}
}

func TestAStaticFileIsServedWithItsTypeAndNosniff(t *testing.T) {
	h := site(t)
	for name, mimetype := range map[string]string{
		"chat.js": "text/javascript; charset=utf-8", "source-view.js": "text/javascript; charset=utf-8",
		"chat.css": "text/css; charset=utf-8", "source-view.css": "text/css; charset=utf-8",
		"fonts/README.md": "text/plain; charset=utf-8",
	} {
		w := get(h, "/static/"+name)
		if w.Code != http.StatusOK || w.Body.String() != read(t, "static/"+name) {
			t.Errorf("%s: %d, not the file", name, w.Code)
		}
		if got := w.Header().Get("Content-Type"); got != mimetype {
			t.Errorf("%s: type %q, want %q", name, got, mimetype)
		}
		// A new binary's page must not run an old one's script.
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control %q", name, got)
		}
		checkHeaders(t, name, w, closedPolicy)
	}
}

func TestEveryOtherResponseCarriesTheClosedPolicy(t *testing.T) {
	h := site(t)
	for _, target := range []string{"/health", "/static/chat.js", "/static/none", "/no-such-route"} {
		checkHeaders(t, target, get(h, target), closedPolicy)
	}
	// httputil.SecurityHeaders passes a WebSocket upgrade through with no
	// header set; the app has no WebSocket, so asking for one changes nothing.
	for _, target := range []string{"/health", "/static/chat.js"} {
		checkHeaders(t, target+" as a WebSocket", get(h, target, "Connection", "Upgrade", "Upgrade", "websocket"), closedPolicy)
	}
	checkHeaders(t, "/ as a WebSocket", get(h, "/", "Connection", "Upgrade", "Upgrade", "websocket"), pagePolicy)
}

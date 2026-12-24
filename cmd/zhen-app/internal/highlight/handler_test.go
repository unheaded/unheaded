// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package highlight

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const bodyCap = 1 << 20

func post(ctype, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/highlight", strings.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	w := httptest.NewRecorder()
	Handler(bodyCap).ServeHTTP(w, r)
	return w
}

func answer(t *testing.T, w *httptest.ResponseRecorder) []*string {
	t.Helper()
	var got struct {
		HTML []*string `json:"html"`
	}
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.HTML == nil {
		t.Fatalf("%v: %.200s", err, w.Body)
	}
	return got.HTML
}

// TestBlocksComeBackInOrder: one entry a block, null where it stays plain.
func TestBlocksComeBackInOrder(t *testing.T) {
	w := post("application/json", `{"blocks": [{"lang": "go", "code": "func <b>"}, {"lang": "", "code": "x"}, {"lang": "file:a.yml", "code": "a: 1\n"}]}`)
	got := answer(t, w)
	if shown(got) != "y-y" || *got[0] != `<span class="hl-k">func</span> &lt;b&gt;` || *got[2] != "<span class=\"hl-nt\">a</span>: <span class=\"hl-m\">1</span>\n" {
		t.Errorf("%s", w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	if w := post("application/json; charset=utf-8", `{"blocks": [], "other": {"blocks": 1}}`); strings.TrimSpace(w.Body.String()) != `{"html":[]}` {
		t.Errorf("no blocks: %s", w.Body)
	}
}

func TestABlockThatIsNotOneIsNull(t *testing.T) {
	got := answer(t, post("application/json", `{"blocks": ["nope", {"lang": 1, "code": "x"}, {"lang": "go"}, {"code": "x"}, null, 7, [], {},
		{"lang": "go", "code": null}, {"lang": null, "code": "x"}, {"lang": "go", "code": ["x"]}, {"LANG": "go", "Code": "x"}, {"lang": "go", "code": "x"}]}`))
	if s := shown(got); s != strings.Repeat("-", 12)+"y" {
		t.Error(s)
	}
}

func TestABodyThatIsNotAListOfBlocksIsRefused(t *testing.T) {
	for _, body := range []string{
		"", "null", "[]", `"blocks"`, "7", "{}", `{"blocks": null}`, `{"blocks": {}}`, `{"blocks": "x"}`, `{"blocks": 1}`, `{"Blocks": []}`,
		`{"blocks": [}`, `{"blocks": []`, `{"blocks": []} x`, `{"blocks": []}{}`, "<html>", strings.Repeat("[", 100000), `{"blocks": ` + strings.Repeat("[", 100000),
	} {
		w := post("application/json", body)
		if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != `{"error":"blocks must be a list"}` {
			t.Errorf("%.40q: %d %s", body, w.Code, w.Body)
		}
	}
	// What a form in another page can send is not JSON (Flask's rule too).
	for _, ctype := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x", ";"} {
		if w := post(ctype, `{"blocks": []}`); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", ctype, w.Code)
		}
	}
}

func TestTheLimitsHoldOnTheRoute(t *testing.T) {
	block := func(n int) string { return fmt.Sprintf(`{"lang": "python", "code": %q}`, strings.Repeat("x", n)) }
	list := func(blocks ...string) string { return `{"blocks": [` + strings.Join(blocks, ",") + `]}` }

	got := answer(t, post("application/json", list(slices.Repeat([]string{block(1)}, MaxBlocks+2)...)))
	if s := shown(got); s != strings.Repeat("y", MaxBlocks)+"--" {
		t.Errorf("blocks: %s", s)
	}
	if s := shown(answer(t, post("application/json", list(block(MaxBlockBytes+1), block(MaxBlockBytes))))); s != "-y" {
		t.Errorf("size: %s", s)
	}
	full := slices.Repeat([]string{block(MaxBlockBytes)}, MaxTotalBytes/MaxBlockBytes)
	if s := shown(answer(t, post("application/json", list(append(full, block(1))...)))); s != "yyyy-" {
		t.Errorf("total: %s", s)
	}
	// An entry that is no block does not count towards it.
	bad := strings.Replace(block(MaxBlockBytes), `"python"`, "1", 1)
	if s := shown(answer(t, post("application/json", list(append(slices.Repeat([]string{bad}, len(full)), block(1))...)))); s != "----y" {
		t.Errorf("total with entries that are no blocks: %s", s)
	}
	// As many entries as a body can hold: each is null, none is an error.
	if got := answer(t, post("application/json", list(slices.Repeat([]string{"0"}, 400000)...))); len(got) != 400000 || slices.ContainsFunc(got, func(s *string) bool { return s != nil }) {
		t.Errorf("%d entries", len(got))
	}
	if w := post("application/json", list(block(bodyCap))); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over the cap: %d", w.Code)
	}
}

// TestEntriesPastTheLimitAreCountedNotKept, or a body of a million costs a
// million blocks.
func TestEntriesPastTheLimitAreCountedNotKept(t *testing.T) {
	blocks, n, ok := decodeBlocks([]byte(`{"blocks": [0` + strings.Repeat(",0", 999) + `]}`))
	if !ok || n != 1000 || len(blocks) != MaxBlocks {
		t.Errorf("%v: %d counted, %d kept", ok, n, len(blocks))
	}
}

// ── the stylesheet ──────────────────────────────────────────────────────

func css(t *testing.T) string {
	t.Helper()
	w := httptest.NewRecorder()
	Stylesheet().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/highlight.css", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	return w.Body.String()
}

var cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

// rules is the stylesheet as class: declarations, for the selector scope.
func rules(t *testing.T, scope string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for rule := range strings.SplitSeq(cssComment.ReplaceAllString(css(t), ""), "}") {
		if strings.TrimSpace(rule) == "" {
			continue
		}
		selectors, body, ok := strings.Cut(rule, "{")
		if !ok {
			t.Fatalf("not a rule: %q", rule)
		}
		for sel := range strings.SplitSeq(selectors, ",") {
			sel = strings.TrimSpace(sel)
			class, ok := strings.CutPrefix(sel, scope+" .hl-")
			if !ok {
				continue
			}
			if _, twice := out[class]; twice {
				t.Errorf("two rules for %s", sel)
			}
			out[class] = strings.TrimSuffix(strings.Join(strings.Fields(body), " "), ";")
		}
	}
	return out
}

const (
	answersScope = ".msg.zhen pre code"
	viewerScope  = ".md-body pre code"
)

// TestStylesheetScopedToCode: nothing outside the two places is touched.
func TestStylesheetScopedToCode(t *testing.T) {
	n := 0
	for rule := range strings.SplitSeq(cssComment.ReplaceAllString(css(t), ""), "}") {
		selectors, _, ok := strings.Cut(rule, "{")
		if !ok {
			continue
		}
		for sel := range strings.SplitSeq(selectors, ",") {
			n++
			if sel = strings.TrimSpace(sel); !strings.HasPrefix(sel, answersScope+" .hl-") && !strings.HasPrefix(sel, viewerScope+" .hl-") {
				t.Errorf("selector %q", sel)
			}
		}
	}
	if n != 2*(len(classNames)-1) {
		t.Errorf("%d selectors for %d classes in two scopes", n, len(classNames)-1)
	}
}

func TestHighlightCSSCoversAnswersAndTheViewer(t *testing.T) {
	want := slices.Sorted(slices.Values(classNames[1:]))
	for _, scope := range []string{answersScope, viewerScope} {
		if got := slices.Sorted(maps.Keys(rules(t, scope))); !slices.Equal(got, want) {
			t.Errorf("%s: classes %v, the scanner's are %v", scope, got, want)
		}
	}
}

// TestTheColoursAreThePagesPalette: ZhenStyle in raft/zhen_highlight.py.
func TestTheColoursAreThePagesPalette(t *testing.T) {
	want := map[string]string{
		"c": "color: #777777; font-style: italic", "cp": "color: #8a6aaa",
		"k": "color: #ff7a2e", "kt": "color: #d9a066", "kc": "color: #b394d6", "ow": "color: #ff7a2e",
		"nb": "color: #8fb0d0", "nf": "color: #8fb0d0", "nc": "color: #8fb0d0; font-weight: bold", "nd": "color: #b394d6",
		"nt": "color: #ff7a2e", "na": "color: #d9a066", "nv": "color: #c9a0c9",
		"s": "color: #8fbf7f", "se": "color: #d9a066", "si": "color: #d9a066", "m": "color: #b394d6",
		"gi": "color: #8fbf7f", "gd": "color: #e07a7a", "gh": "color: #c9c9c9; font-weight: bold", "gu": "color: #8fb0d0", "gp": "color: #777777",
	}
	for _, scope := range []string{answersScope, viewerScope} {
		if got := rules(t, scope); !maps.Equal(got, want) {
			t.Errorf("%s: %v", scope, got)
		}
	}
}

func TestTheHighlightStylesheetNamesNoOtherHost(t *testing.T) {
	sheet := strings.ToLower(css(t))
	for _, bad := range []string{"@import", "url(", "://", "//", "@", "\\", "<", "expression"} {
		if strings.Contains(sheet, bad) {
			t.Errorf("the stylesheet holds %q", bad)
		}
	}
}

// TestEveryClassIsUsed: a class with a rule and no scanner that writes it is
// a leftover.
func TestEveryClassIsUsed(t *testing.T) {
	seen := map[string]bool{}
	for name, code := range map[string]string{
		"go": "// c\nfunc f(x int) { \"\\n\"; len(nil); 1 }\ntype T int", "c": "#define x", "python": "@x", "bash": "$x \"$x\"", "json": `{"a": 1}`,
		"toml": "a = 1", "sql": "and", "diff": "+a\n-b\n@@\ndiff x", "console": "$ x",
	} {
		out, _ := One(name, code)
		for _, m := range regexp.MustCompile(`hl-([a-z]+)`).FindAllStringSubmatch(out, -1) {
			seen[m[1]] = true
		}
	}
	for _, c := range classNames[1:] {
		if !seen[c] {
			t.Errorf("no language writes hl-%s", c)
		}
	}
}

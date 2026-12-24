// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package source

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/pkg/vorclient"
)

// vor is a stand-in for the retrieval service: it answers by request URI and
// keeps what it was asked.
type vor struct {
	mu      sync.Mutex
	answers map[string]string
	asked   []string
	wait    time.Duration
}

func (v *vor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	v.asked = append(v.asked, r.RequestURI)
	body, ok := v.answers[r.RequestURI]
	v.mu.Unlock()
	time.Sleep(v.wait)
	switch {
	case !ok:
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	case body == "500":
		http.Error(w, "boom at /srv/secret", http.StatusInternalServerError)
	default:
		_, _ = w.Write([]byte(body))
	}
}

func topic(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newViewer(t *testing.T, answers map[string]string) (*Viewer, *vor, *bytes.Buffer) {
	t.Helper()
	back := &vor{answers: answers}
	srv := httptest.NewServer(back)
	t.Cleanup(srv.Close)
	var log bytes.Buffer
	v, err := New(Config{VorURL: srv.URL, Timeout: 10 * time.Second, Highlight: fakeHighlight, Log: zerolog.New(&log)})
	if err != nil {
		t.Fatal(err)
	}
	return v, back, &log
}

type reply struct {
	ID, Source, Type, Trust, Label, Title, Category, Content, Error string

	HTML         *string
	Outline      []Heading
	Notes        []string
	TotalMatches int `json:"total_matches"`
}

func ask(t *testing.T, h http.Handler, query string) (int, reply, string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/source"+query, nil))
	var r reply
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatalf("%s: %v: %s", query, err, w.Body)
	}
	return w.Code, r, w.Body.String()
}

const sheet = "# Top\n\n<script>alert(1)</script> [x](javascript:alert(1))\n\n```sh\necho \"hi\"\n```\n"

func TestTheSheetComesRenderedAndRaw(t *testing.T) {
	v, back, _ := newViewer(t, map[string]string{"/api/topics/a%20b%3Fc": topic(t, map[string]any{
		"name": "a b?c", "content": sheet, "title": "T", "category": "net", "source_trust": "canonical",
		"source_kind": "user-source", "source_path": "/p/t.md", "source_label": "L",
	})})
	code, r, _ := ask(t, v, "?id=+a+b%3Fc+")
	if code != http.StatusOK || !slices.Equal(back.asked, []string{"/api/topics/a%20b%3Fc"}) {
		t.Fatalf("%d, vor was asked %q", code, back.asked)
	}
	if r.Content != sheet || r.ID != "a b?c" || r.Trust != "canonical" || r.Title != "T" || r.Category != "net" ||
		r.Type != "user-source" || r.Source != "/p/t.md" || r.Label != "L" || r.TotalMatches != 1 {
		t.Errorf("%+v", r)
	}
	if !slices.Equal(r.Outline, []Heading{{1, "md-top", "Top"}}) || r.Notes == nil {
		t.Errorf("outline %+v, notes %v", r.Outline, r.Notes)
	}
	p, bad := audit(*r.HTML)
	if bad != "" || !strings.Contains(p.text, "<script>alert(1)</script>") || p.count("a") != 1 {
		t.Errorf("%s: %s", bad, p.html)
	}
	has(t, p, "hl-k")
}

// Code is coloured only in a sheet with a trusted label: the page's own
// list. No label is not a trusted one.
func TestOnlyATrustedSheetsCodeIsColoured(t *testing.T) {
	v, back, _ := newViewer(t, map[string]string{})
	// One after another through one cache: the same text, with and without.
	for _, c := range []struct {
		trust  any
		colour bool
	}{
		{"canonical", true}, {"external", false}, {"local", true}, {"direct-user", true}, {nil, false}, {"Canonical", false}, {"external", false},
	} {
		fields := map[string]any{"name": "x", "content": sheet}
		want := ""
		if c.trust != nil {
			fields["source_trust"], want = c.trust, c.trust.(string)
		}
		back.answers["/api/topics/x"] = topic(t, fields)
		_, r, _ := ask(t, v, "?id=x")
		if got := strings.Contains(*r.HTML, "hl-"); got != c.colour || r.Trust != want {
			t.Errorf("%v: coloured %v, trust %q", c.trust, got, r.Trust)
		}
		if !strings.Contains(*r.HTML, "echo") {
			t.Errorf("%v: the code is lost: %s", c.trust, *r.HTML)
		}
	}
}

func TestATopicIsServedOnlyUnderItsExactName(t *testing.T) {
	for name, body := range map[string]string{
		"the nearest sheet": `{"name":"wotan","content":"the nearest sheet"}`,
		"another case":      `{"name":"X","content":"x"}`,
		"no name":           `{"content":"a sheet with no name"}`,
		"an empty name":     `{"name":"","content":"x"}`,
		"a list for a name": `{"name":["x"],"content":"x"}`,
		"not a topic":       `["not","a","topic"]`,
		"null":              `null`,
	} {
		v, _, _ := newViewer(t, map[string]string{"/api/topics/x": body})
		if code, r, all := ask(t, v, "?id=x"); code != http.StatusNotFound || r.Error != "no such topic" || strings.Contains(all, "content") {
			t.Errorf("%s: %d %s", name, code, all)
		}
	}
	// Names vor cannot have are not asked for.
	v, back, _ := newViewer(t, map[string]string{})
	for _, id := range []string{"..", ".", "a/b", "../topics"} {
		if code, _, _ := ask(t, v, "?id="+url.QueryEscape(id)); code != http.StatusNotFound || len(back.asked) != 0 {
			t.Errorf("%s: %d, asked %q", id, code, back.asked)
		}
	}
	if code, r, _ := ask(t, v, "?id=unknown"); code != http.StatusNotFound || r.Error != "no such topic" {
		t.Errorf("unknown: %d %+v", code, r)
	}
}

func TestALookupByPathWantsTheNameTheHitNamed(t *testing.T) {
	const search, get = "/api/search?q=%2Fp%2Ft.md", "/api/topics/asked?category=net"
	hits := `[{"topic":"no","source_path":"/p/t.md.bak"},{"topic":"","source_path":"/p/t.md"},{"topic":"asked","category":"net","source_path":"/p/t.md"},{"topic":"later","source_path":"/p/t.md"}]`
	for name, c := range map[string]struct {
		answers map[string]string
		code    int
		err     string
	}{
		"the sheet":          {map[string]string{search: hits, get: `{"name":"asked","category":"net","content":"c","source_path":"/p/t.md"}`}, 200, ""},
		"another name":       {map[string]string{search: hits, get: `{"name":"other","category":"net","content":"the nearest sheet","source_path":"/p/t.md"}`}, 404, "no such topic"},
		"another case":       {map[string]string{search: hits, get: `{"name":"Asked","category":"net","content":"c","source_path":"/p/t.md"}`}, 404, "no such topic"},
		"another category":   {map[string]string{search: hits, get: `{"name":"asked","category":"db","content":"c","source_path":"/p/t.md"}`}, 404, "no such topic"},
		"another path":       {map[string]string{search: hits, get: `{"name":"asked","category":"net","content":"c","source_path":"/q"}`}, 404, "no such topic"},
		"no hit":             {map[string]string{search: `[{"topic":"asked","source_path":"/p/t"}]`}, 404, "no such source"},
		"vor answers null":   {map[string]string{search: `null`}, 404, "no such source"},
		"the search fails":   {map[string]string{search: `500`}, 503, "the retrieval service did not answer"},
		"the topic fails":    {map[string]string{search: hits, get: `500`}, 503, "the retrieval service did not answer"},
		"a hit is not a hit": {map[string]string{search: `["x"]`}, 503, "the retrieval service did not answer"},
	} {
		v, _, _ := newViewer(t, c.answers)
		code, r, _ := ask(t, v, "?path=%2Fp%2Ft.md")
		if code != c.code || r.Error != c.err {
			t.Errorf("%s: %d %q", name, code, r.Error)
		}
		if c.code == 200 && (r.ID != "asked" || r.Source != "/p/t.md" || r.Content != "c") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// An id wins over a path.
	v, back, _ := newViewer(t, map[string]string{"/api/topics/x": `{"name":"x"}`})
	if code, _, _ := ask(t, v, "?path=/p&id=x"); code != 200 || len(back.asked) != 1 {
		t.Errorf("%d, asked %q", code, back.asked)
	}
}

func TestAnIDOrAPathIsRequired(t *testing.T) {
	v, back, _ := newViewer(t, nil)
	for _, q := range []string{"", "?id=", "?id=+&path=%20", "?other=x"} {
		if code, r, _ := ask(t, v, q); code != http.StatusBadRequest || r.Error != "id or path required" || len(back.asked) != 0 {
			t.Errorf("%q: %d %+v", q, code, r)
		}
	}
}

func TestAFailedRendererLeavesTheRawText(t *testing.T) {
	v, _, log := newViewer(t, map[string]string{"/api/topics/x": `{"name":"x","content":"plain words"}`})
	v.render = func(context.Context, string, bool) Result { panic("renderer bug") }
	code, r, _ := ask(t, v, "?id=x")
	if code != 200 || r.HTML != nil || r.Content != "plain words" || !slices.Equal(r.Notes, []string{noteFailed}) || r.Outline == nil {
		t.Errorf("%d %+v", code, r)
	}
	if !strings.Contains(log.String(), `"id":"x"`) || strings.Contains(log.String(), "plain words") {
		t.Errorf("log: %s", log)
	}
}

func TestContentThatIsNotTextReadsAsEmpty(t *testing.T) {
	v, _, _ := newViewer(t, map[string]string{
		"/api/topics/x": `{"name":"x","content":{"not":"text"},"source_trust":"canonical"}`, "/api/topics/y": `{"name":"y"}`,
	})
	code, r, _ := ask(t, v, "?id=x")
	if code != 200 || r.Content != "" || r.HTML == nil || *r.HTML != "" || r.Trust != "" || !slices.Equal(r.Notes, []string{noteNotText}) {
		t.Errorf("%d %+v", code, r)
	}
	if code, r, _ = ask(t, v, "?id=y"); code != 200 || r.Content != "" || r.HTML == nil || *r.HTML != "" {
		t.Errorf("no content: %d %+v", code, r)
	}
}

// The browser gets a fixed word; the journal gets the reason.
func TestAFailureOfVorIsAFixedWord(t *testing.T) {
	v, back, log := newViewer(t, map[string]string{"/api/topics/x": "500"})
	code, r, all := ask(t, v, "?id=x")
	if code != http.StatusServiceUnavailable || r.Error != "the retrieval service did not answer" || strings.Contains(all, "500") {
		t.Errorf("%d %s", code, all)
	}
	if !strings.Contains(log.String(), "HTTP 500") {
		t.Errorf("log: %s", log)
	}
	back.answers["/api/topics/x"] = `{"name":"x`
	if code, _, _ := ask(t, v, "?id=x"); code != http.StatusServiceUnavailable {
		t.Errorf("half a reply: %d", code)
	}
}

// vor answered, so "did not answer" would be wrong, and so would a retry.
func TestAnAnswerTooLargeToReadIsSaidToBe(t *testing.T) {
	v, _, log := newViewer(t, map[string]string{"/api/topics/x": topic(t, map[string]any{"name": "x", "content": strings.Repeat("<", vorclient.MaxResponseBytes/6)})})
	code, r, _ := ask(t, v, "?id=x")
	if code != http.StatusBadGateway || r.Error != "the retrieval service's answer is too large to show" || !strings.Contains(log.String(), `"id":"x"`) {
		t.Errorf("%d %q, log %s", code, r.Error, log)
	}
}

// TestTheLogHasNotWhatTheBrowserSent: a request can hold 32 KiB of it, and a
// page asks again. A sheet that is too large is named, for it is one of vor's,
// and cut.
func TestTheLogHasNotWhatTheBrowserSent(t *testing.T) {
	long := "canary " + strings.Repeat("é", 9000)
	name := "canary-big-" + strings.Repeat("b", 180)
	v, _, log := newViewer(t, map[string]string{
		"/api/search?q=" + url.QueryEscape(long):      "500",
		"/api/search?q=" + url.QueryEscape("/p/t.md"): `[{"topic":"canary-hit","source_path":"/p/t.md"}]`,
		"/api/topics/canary-hit":                      "500",
		"/api/topics/" + url.PathEscape(long):         `{"name":"x`,
		"/api/topics/" + name:                         topic(t, map[string]any{"name": name, "content": strings.Repeat("<", vorclient.MaxResponseBytes/6)}),
	})
	for query, reason := range map[string]string{
		"?id=" + url.QueryEscape(long): "unexpected end of JSON input", "?path=" + url.QueryEscape(long): "HTTP 500", "?path=/p/t.md": "HTTP 500",
	} {
		log.Reset()
		if code, _, _ := ask(t, v, query); code != http.StatusServiceUnavailable {
			t.Errorf("%.30s: %d", query, code)
		}
		if line := log.String(); !strings.Contains(line, reason) || strings.Contains(line, "canary") || len(line) > 300 {
			t.Errorf("%.30s: %d bytes: %.400s", query, len(line), line)
		}
	}
	gone, err := New(Config{VorURL: "http://127.0.0.1:1", Timeout: time.Second, Log: zerolog.New(log)})
	if err != nil {
		t.Fatal(err)
	}
	log.Reset()
	for range 3 * linesLogged {
		_, _, _ = ask(t, gone, "?id=canary")
	}
	if text := log.String(); strings.Count(text, "\n") != linesLogged || !strings.Contains(text, "connection refused") || strings.Contains(text, "canary") {
		t.Errorf("vor is gone: %s", text)
	}
	log.Reset()
	if code, _, _ := ask(t, v, "?id="+name); code != http.StatusBadGateway || !strings.Contains(log.String(), `"id":"`+name[:100]) || len(log.String()) > 500 {
		t.Errorf("too large: %d, %s", code, log)
	}
}

func TestTheTimeoutIsTheSettings(t *testing.T) {
	back := &vor{answers: map[string]string{"/api/topics/x": `{"name":"x"}`}, wait: 300 * time.Millisecond}
	srv := httptest.NewServer(back)
	defer srv.Close()
	v, err := New(Config{VorURL: srv.URL, Timeout: 20 * time.Millisecond, Log: zerolog.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := ask(t, v, "?id=x"); code != http.StatusServiceUnavailable {
		t.Errorf("%d", code)
	}
	if _, err := New(Config{VorURL: "ftp://x", Timeout: time.Second}); err == nil {
		t.Error("ftp was taken")
	}
}

// Both routes of the viewer are closed: a stranger gets 401 and vor is not
// asked.
func TestBothRoutesNeedALogin(t *testing.T) {
	v, back, _ := newViewer(t, map[string]string{"/api/topics/x": `{"name":"x","content":"x"}`})
	h, err := gate.New(gate.Config{Handlers: map[string]http.Handler{"GET /api/v1/source": v, "GET /view/source": v}})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/view/source?id=x", "/api/v1/source?id=x"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost"+target, nil))
		if w.Code != http.StatusUnauthorized || len(back.asked) != 0 {
			t.Errorf("%s: %d, vor was asked %q", target, w.Code, back.asked)
		}
	}
}

// TestAReaderWhoLeftGetsNoAnswer: the browser goes while vor is asked.
func TestAReaderWhoLeftGetsNoAnswer(t *testing.T) {
	v, _, _ := newViewer(t, map[string]string{"/api/topics/x": `{"name":"x","content":"# x"}`})
	ctx, leave := context.WithCancel(t.Context())
	inner := v.render
	v.render = func(ctx context.Context, src string, highlight bool) Result {
		leave()
		return inner(ctx, src, highlight)
	}
	w := httptest.NewRecorder()
	v.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/source?id=x", nil).WithContext(ctx))
	if w.Body.Len() != 0 {
		t.Errorf("written for nobody: %s", w.Body)
	}
}

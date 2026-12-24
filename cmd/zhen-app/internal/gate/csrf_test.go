// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gate_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
)

// The origin and CSRF cases of raft/tests/test_zhen_app_gate.py. The person
// is an operator in every one of them: being logged in excuses nobody.

// tries asks for a write with header and says what came of it.
func tries(t *testing.T, header map[string]string, want int) {
	t.Helper()
	h, ran := app(t, gatetest.Operator())
	w := ask(h, http.MethodPost, "/api/v1/remember", header)
	if w.Code != want {
		t.Errorf("%v: %d, want %d", header, w.Code, want)
	}
	if entered := len(*ran) != 0; entered != (want == http.StatusOK) {
		t.Errorf("%v: the handler ran: %v", header, entered)
	}
	if want == http.StatusForbidden && !strings.Contains(errorOf(t, w), "CSRF") {
		t.Errorf("%v: %s", header, w.Body)
	}
}

func TestAPostFromThePageReachesTheHandler(t *testing.T) {
	tries(t, page(), http.StatusOK)
	// A browser that sends no Sec-Fetch-Site, and a Host in another case.
	tries(t, page("Sec-Fetch-Site", ""), http.StatusOK)
	tries(t, page("Host", "ZHEN.test"), http.StatusOK)
	tries(t, page("Host", "zhen.test:20103", "Origin", "https://zhen.test:20103"), http.StatusOK)
	// The token is the first of the cookies the page's script would read.
	tries(t, page("Cookie", "a=b; zhen_csrf=tok-1; c=d"), http.StatusOK)
}

func TestAPostWithoutTheTokenIsRefused(t *testing.T) {
	for _, header := range []map[string]string{
		page("X-Zhen-CSRF", ""),
		page("X-Zhen-CSRF", "not-the-token"),
		page("X-Zhen-CSRF", "tok-"),
		page("X-Zhen-CSRF", "TOK-1"),
		page("Cookie", ""),
		page("Cookie", "zhen_csrf="),
		page("Cookie", "zhen_csrf=other"),
		page("Cookie", "zhen_csrf_=tok-1"),
		page("Cookie", "", "X-Zhen-CSRF", ""),
		page("Cookie", "zhen_csrf=", "X-Zhen-CSRF", ""),
	} {
		tries(t, header, http.StatusForbidden)
	}
}

// An empty token matches an empty cookie, and proves nothing.
func TestAnEmptyTokenIsNoToken(t *testing.T) {
	h, ran := app(t, gatetest.Operator())
	w := askWith(h, http.MethodPost, "/api/v1/remember", func(r *http.Request) {
		for k, v := range page("Cookie", "zhen_csrf=") {
			r.Header.Set(k, v)
		}
		r.Header.Set("X-Zhen-CSRF", "")
	})
	if w.Code != http.StatusForbidden || len(*ran) != 0 {
		t.Errorf("%d, ran %v", w.Code, *ran)
	}
}

// Only the listener says what scheme a request came by. One that did not
// come off it has no origin to match.
func TestARequestOffNoSocketHasNoOrigin(t *testing.T) {
	h, ran := app(t, gatetest.Operator())
	for _, origin := range []string{"https://zhen.test", "http://zhen.test", "://zhen.test", "//zhen.test"} {
		r := httptest.NewRequest(http.MethodPost, "http://zhen.test/api/v1/remember", nil)
		for k, v := range page("Origin", origin) {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || len(*ran) != 0 {
			t.Errorf("%s: %d, ran %v", origin, w.Code, *ran)
		}
	}
}

func TestATokenDoesNotExcuseAnotherOrigin(t *testing.T) {
	for _, origin := range []string{
		"http://evil.test", "https://evil.test", "https://zhen.test.evil.test", "https://zhen.test:1", "https://zhen.test/",
		"https://zhen.test/x", "https://zhen.test?", "https://u@zhen.test", "null", "zhen.test", "//zhen.test", "file://zhen.test",
		"http://zhen.test", // the front serves https alone
		"https://localhost", "https://", "https://zhen.test https://evil.test",
	} {
		tries(t, page("Origin", origin), http.StatusForbidden)
	}
}

func TestATokenDoesNotExcuseAnotherFetchSite(t *testing.T) {
	for _, site := range []string{"cross-site", "same-site", "none", "Same-Origin", "x"} {
		tries(t, page("Sec-Fetch-Site", site), http.StatusForbidden)
	}
}

func TestABrowserMarkerWithoutAnOriginIsRefused(t *testing.T) {
	tries(t, page("Origin", ""), http.StatusForbidden)
}

func TestAHeaderGivenTwiceIsRefused(t *testing.T) {
	for _, name := range []string{"Origin", "Sec-Fetch-Site", "X-Zhen-CSRF"} {
		h, ran := app(t, gatetest.Operator())
		w := askWith(h, http.MethodPost, "/api/v1/remember", func(r *http.Request) {
			for k, v := range page() {
				r.Header.Set(k, v)
			}
			r.Header.Add(name, r.Header.Get(name))
		})
		if w.Code != http.StatusForbidden || len(*ran) != 0 {
			t.Errorf("two of %s: %d, ran %v", name, w.Code, *ran)
		}
	}
}

// TestOnlyChatTakesARequestWithNoBrowserHeader: a request with no browser
// header has no browser state to ride, so a script may ask a question; it
// still needs a login. Every other write is the page's alone.
func TestOnlyChatTakesARequestWithNoBrowserHeader(t *testing.T) {
	want := []string{"POST /api/v1/query"}
	if got := names(func(r gate.Route) bool { return r.Scripted }); !slices.Equal(got, want) {
		t.Errorf("scripted routes %v, want %v", got, want)
	}
	for _, r := range gate.Table() {
		if r.Method != http.MethodPost {
			continue
		}
		_, path, _ := strings.Cut(r.String(), " ")
		h, ran := app(t, gatetest.Operator())
		code, runs := http.StatusForbidden, 0
		if slices.Contains(want, r.String()) {
			code, runs = http.StatusOK, 1
		}
		if w := ask(h, r.Method, concrete(path), nil); w.Code != code || len(*ran) != runs {
			t.Errorf("%s: %d, ran %v", r, w.Code, *ran)
		}
	}
	h, ran := app(t, nil)
	if w := ask(h, http.MethodPost, "/api/v1/query", nil); w.Code != http.StatusUnauthorized || len(*ran) != 0 {
		t.Errorf("a script without a login: %d, ran %v", w.Code, *ran)
	}
	// One browser header, even an empty one, and it is a browser's.
	h, ran = app(t, gatetest.Operator())
	for _, name := range []string{"Origin", "Sec-Fetch-Site"} {
		for _, value := range []string{"", "https://evil.test", "cross-site", "same-origin"} {
			w := askWith(h, http.MethodPost, "/api/v1/query", func(r *http.Request) { r.Header[name] = []string{value} })
			if w.Code != http.StatusForbidden || len(*ran) != 0 {
				t.Errorf("%s: %q: %d, ran %v", name, value, w.Code, *ran)
			}
		}
	}
	// Nor is another method on the path excused.
	if w := ask(h, http.MethodDelete, "/api/v1/query", nil); w.Code != http.StatusForbidden {
		t.Errorf("DELETE: %d", w.Code)
	}
}

func TestAReadIsNeverBlocked(t *testing.T) {
	h, _ := app(t, gatetest.Viewer())
	cross := map[string]string{"Origin": "http://evil.test", "Sec-Fetch-Site": "cross-site"}
	for _, r := range gate.Table() {
		if r.Method != http.MethodGet {
			continue
		}
		_, path, _ := strings.Cut(r.String(), " ")
		if w := ask(h, r.Method, concrete(path), cross); w.Code != http.StatusOK {
			t.Errorf("%s: %d", r, w.Code)
		}
	}
}

func TestNoCORSGrantAndNoPreflightGrant(t *testing.T) {
	for _, who := range []gate.Person{nil, gatetest.Operator()} {
		h, _ := app(t, who)
		for _, method := range []string{http.MethodGet, http.MethodOptions, http.MethodPost} {
			for _, path := range []string{"/health", "/", "/api/v1/conversations", "/api/v1/query"} {
				w := ask(h, method, path, map[string]string{
					"Origin": "http://evil.example", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "x-zhen-csrf",
				})
				for name := range w.Header() {
					if strings.HasPrefix(name, "Access-Control-") {
						t.Errorf("%s %s: %s", method, path, name)
					}
				}
			}
		}
	}
}

// ── the cookie ──────────────────────────────────────────────────────────

func csrfCookie(t *testing.T, header map[string]string) *http.Cookie {
	t.Helper()
	h, _ := app(t, nil)
	cookies := ask(h, http.MethodGet, "/", header).Result().Cookies()
	switch len(cookies) {
	case 0:
		return nil
	case 1:
		return cookies[0]
	}
	t.Fatalf("GET / set %d cookies", len(cookies))
	return nil
}

func TestThePageSetsARandomStrictCookie(t *testing.T) {
	a, b := csrfCookie(t, nil), csrfCookie(t, map[string]string{"Cookie": "zhen_csrf="})
	if a == nil || b == nil {
		t.Fatal("GET / set no cookie")
	}
	if a.Name != "zhen_csrf" || a.SameSite != http.SameSiteStrictMode || !a.Secure || a.Path != "/" || a.Domain != "" || a.MaxAge != 0 {
		t.Errorf("%+v", a)
	}
	if a.HttpOnly { // the page's script reads it
		t.Error("the page cannot read its token")
	}
	if len(a.Value) < 43 || a.Value == b.Value { // 32 bytes
		t.Errorf("values %q and %q", a.Value, b.Value)
	}
	// Sent back, it is the token.
	tries(t, page("Cookie", "zhen_csrf="+a.Value, "X-Zhen-CSRF", a.Value), http.StatusOK)
	// A page opened in a second tab does not take the first tab's away.
	if c := csrfCookie(t, map[string]string{"Cookie": "zhen_csrf=" + a.Value}); c != nil {
		t.Errorf("a browser with a token was given another: %v", c)
	}
}

func TestOnlyThePageSetsACookie(t *testing.T) {
	h, _ := app(t, gatetest.Operator())
	for _, r := range gate.Table() {
		_, path, _ := strings.Cut(r.String(), " ")
		if w := ask(h, r.Method, concrete(path), page("Cookie", "")); path != "/" && w.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s set %q", r, w.Header().Get("Set-Cookie"))
		}
	}
}

// TestThePageSpeaksTheGatesNames: the cookie and the header are written in
// the page's script too.
func TestThePageSpeaksTheGatesNames(t *testing.T) {
	js, err := os.ReadFile(filepath.Join("..", "web", "static", "chat.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{gate.CSRFCookie + "=([^;]+)", "'" + gate.CSRFHeader + "'"} {
		if !strings.Contains(string(js), want) {
			t.Errorf("chat.js does not hold %s", want)
		}
	}
}

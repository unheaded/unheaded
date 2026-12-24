// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gate_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/web"
)

var pythonGolden = filepath.Join("..", "..", "..", "..", "raft", "tests", "zhen_routes.golden")

// openRoutes is written out here, not read from the table: a route opened by
// a slip in the table fails against it. The login routes are the front's.
var openRoutes = []string{"GET /", "GET /api/v1/highlight.css", "GET /health", "GET /static/"}

func lines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func names(keep func(gate.Route) bool) []string {
	var out []string
	for _, r := range gate.Table() {
		if keep(r) {
			out = append(out, r.String())
		}
	}
	slices.Sort(out)
	return out
}

func all(gate.Route) bool { return true }

// app is the gate with a handler behind every route that records its name
// and answers 200.
func app(t *testing.T, who gate.Person, hosts ...string) (http.Handler, *[]string) {
	t.Helper()
	ran := new([]string)
	handlers := map[string]http.Handler{}
	for _, name := range names(all) {
		handlers[name] = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			*ran = append(*ran, name)
			w.WriteHeader(http.StatusOK)
		})
	}
	h, err := gate.New(gate.Config{
		AllowedHosts: append([]string{"zhen.test"}, hosts...),
		Identify:     func(*http.Request) (gate.Person, bool) { return who, who != nil },
		Handlers:     handlers,
	})
	if err != nil {
		t.Fatal(err)
	}
	return h, ran
}

func ask(h http.Handler, method, target string, header map[string]string) *httptest.ResponseRecorder {
	return askWith(h, method, target, func(r *http.Request) {
		for k, v := range header {
			if k == "Host" {
				r.Host = v
				continue
			}
			r.Header.Set(k, v)
		}
	})
}

// askWith asks as the front would hand the request on: off the socket.
func askWith(h http.Handler, method, target string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://zhen.test/", nil)
	r.Host = "zhen.test"
	r.URL.Path, r.URL.RawQuery, _ = strings.Cut(target, "?")
	change(r)
	r = r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7"}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// page is what this origin's page sends with a request that changes
// something, and more: extra replaces or, with "", removes a header.
func page(extra ...string) map[string]string {
	h := map[string]string{
		"Origin": "https://zhen.test", "Sec-Fetch-Site": "same-origin", "Cookie": "zhen_csrf=tok-1", "X-Zhen-CSRF": "tok-1",
		"X-Requested-With": "unheaded",
	}
	for i := 0; i < len(extra); i += 2 {
		if h[extra[i]] = extra[i+1]; extra[i+1] == "" {
			delete(h, extra[i])
		}
	}
	return h
}

func errorOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct{ Error string }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Errorf("the body is no JSON: %q", w.Body)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("type %q", got)
	}
	return body.Error
}

func closedPolicy(t *testing.T, what string, w *httptest.ResponseRecorder) {
	t.Helper()
	for k, v := range map[string]string{
		"Content-Security-Policy": web.ClosedCSP, "X-Content-Type-Options": "nosniff",
		"X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
	} {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s: %s %q", what, k, got)
		}
	}
}

// concrete puts a value where a route takes one.
func concrete(path string) string { return regexp.MustCompile(`<[^>]+>`).ReplaceAllString(path, "x") }

var strangers = map[string]map[string]string{
	"no headers":              nil,
	"same origin, no session": page(),
	"cross site":              {"Origin": "http://evil.test", "Sec-Fetch-Site": "cross-site"},
	"names itself":            {"X-Unheaded-User": "root", "X-Unheaded-Roles": "admin", "X-Unheaded-Act-Token": "x", "Authorization": "Bearer x"},
	"a forged session":        page("Cookie", "zhen_csrf=tok-1; __Host-unheaded_session_zhen_ui_front="+strings.Repeat("A", 43)),
}

// ── the route list: what is open cannot drift ───────────────────────────

func TestRouteListIsCurrent(t *testing.T) {
	golden := filepath.Join("testdata", "routes.golden")
	if got := names(all); !slices.Equal(got, lines(t, golden)) {
		t.Errorf("%s is not the table; it should read:\n%s", golden, strings.Join(got, "\n"))
	}
}

func TestGoldenCoversPython(t *testing.T) {
	if _, err := os.Stat(pythonGolden); errors.Is(err, fs.ErrNotExist) {
		t.Skip("the Python app's list is gone")
	}
	dropped := map[string]string{}
	for _, l := range lines(t, filepath.Join("testdata", "dropped.txt")) {
		route, why, _ := strings.Cut(l, "\t")
		if !regexp.MustCompile(`^(Q[0-9]+|contract, outcome F): \S`).MatchString(why) || dropped[route] != "" {
			t.Errorf("dropped.txt: %q names no ask, or is there twice", l)
		}
		dropped[route] = why
	}
	ours := names(all)
	python := lines(t, pythonGolden)
	for _, route := range python {
		if slices.Contains(ours, route) == (dropped[route] != "") {
			t.Errorf("%s: must be in the table or in dropped.txt, and not in both", route)
		}
	}
	for route := range dropped {
		if !slices.Contains(python, route) {
			t.Errorf("dropped.txt: the Python app has no %s", route)
		}
	}
	for _, route := range ours {
		if !slices.Contains(python, route) && route != "GET /static/" { // Python's list leaves its static route out
			t.Errorf("%s is new: a route the Python app does not have needs a row in the plan", route)
		}
	}
}

// TestTheOpenListIsFour: the Python's six, less the three login routes the
// front serves, and /static/, which its list does not name.
func TestTheOpenListIsFour(t *testing.T) {
	if got := names(func(r gate.Route) bool { return r.Open }); !slices.Equal(got, openRoutes) {
		t.Errorf("open: %v, want %v", got, openRoutes)
	}
}

func TestThreePostsOnlyRead(t *testing.T) {
	want := []string{"POST /api/v1/context", "POST /api/v1/highlight", "POST /api/v1/search"}
	if got := names(func(r gate.Route) bool { return r.ReadPost }); !slices.Equal(got, want) {
		t.Errorf("reading POSTs: %v, want %v", got, want)
	}
}

// ── who gets in ─────────────────────────────────────────────────────────

func TestEveryRouteButTheOpenOnesRefusesAStranger(t *testing.T) {
	h, ran := app(t, nil)
	closed := 0
	for _, route := range names(all) {
		if slices.Contains(openRoutes, route) {
			continue
		}
		closed++
		method, path, _ := strings.Cut(route, " ")
		// The method the route is for, and those it is not for.
		for _, m := range []string{method, http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions, "BREW"} {
			for who, header := range strangers {
				w := ask(h, m, concrete(path), header)
				if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
					t.Errorf("%s asked as %s (%s) answered %d", route, m, who, w.Code)
				}
				closedPolicy(t, route, w)
			}
		}
		if got := errorOf(t, ask(h, method, concrete(path), page())); got != "login_required" {
			t.Errorf("%s: error %q", route, got)
		}
	}
	if closed < 20 {
		t.Errorf("only %d closed routes were asked", closed)
	}
	if len(*ran) != 0 {
		t.Errorf("handlers ran for a stranger: %v", *ran)
	}
}

// TestNobodyIsKnownWithoutIdentify is the app of this phase: no login is
// built in, so every closed route is a stranger's 401.
func TestNobodyIsKnownWithoutIdentify(t *testing.T) {
	h, err := gate.New(gate.Config{AllowedHosts: []string{"zhen.test"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range gate.Table() {
		want := http.StatusUnauthorized
		if r.Open {
			want = http.StatusNotImplemented
		}
		if w := ask(h, r.Method, concrete(strings.Fields(r.String())[1]), page()); w.Code != want {
			t.Errorf("%s: %d, want %d", r, w.Code, want)
		}
	}
}

// TestATypedNilIsNobody: an interface that holds a nil of some type is not
// nil, so the second result is what lets a person in.
func TestATypedNilIsNobody(t *testing.T) {
	for name, identify := range map[string]func(*http.Request) (gate.Person, bool){
		"a typed nil":        func(*http.Request) (gate.Person, bool) { return (*gatetest.Person)(nil), false },
		"nil, and yes":       func(*http.Request) (gate.Person, bool) { return nil, true },
		"a person, and no":   func(*http.Request) (gate.Person, bool) { return gatetest.Operator(), false },
		"nobody, both ways ": func(*http.Request) (gate.Person, bool) { return nil, false },
	} {
		h, err := gate.New(gate.Config{AllowedHosts: []string{"zhen.test"}, Identify: identify})
		if err != nil {
			t.Fatal(err)
		}
		if w := ask(h, http.MethodGet, "/api/v1/stats", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

func TestAnOpenRouteAnswersAnyone(t *testing.T) {
	h, ran := app(t, nil)
	for _, route := range openRoutes {
		method, path, _ := strings.Cut(route, " ")
		for who, header := range strangers {
			if w := ask(h, method, path, header); w.Code != http.StatusOK {
				t.Errorf("%s (%s): %d", route, who, w.Code)
			}
		}
		if w := ask(h, http.MethodHead, path, nil); w.Code != http.StatusOK {
			t.Errorf("HEAD %s: %d", path, w.Code)
		}
	}
	if len(*ran) != len(openRoutes)*(len(strangers)+1) {
		t.Errorf("%d handlers ran", len(*ran))
	}
	// Open for reading only: no other method reaches a handler.
	*ran = nil
	for _, path := range []string{"/", "/health", "/static/chat.js"} {
		w := ask(h, http.MethodPost, path, page())
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" || errorOf(t, w) != "method_not_allowed" {
			t.Errorf("POST %s: %d, Allow %q", path, w.Code, w.Header().Get("Allow"))
		}
	}
	if len(*ran) != 0 {
		t.Errorf("a POST ran %v", *ran)
	}
}

func TestAPersonIsLetInAndAViewerDoesNotWrite(t *testing.T) {
	writes := 0
	for _, r := range gate.Table() {
		_, path, _ := strings.Cut(r.String(), " ")
		for _, who := range []gatetest.Person{gatetest.Viewer(), gatetest.Operator()} {
			h, ran := app(t, who)
			w := ask(h, r.Method, concrete(path), page())
			if r.Method == http.MethodPost && !r.ReadPost && !who.CanWrite() {
				writes++
				if w.Code != http.StatusForbidden || errorOf(t, w) != "forbidden" || len(*ran) != 0 {
					t.Errorf("%s as %s: %d, ran %v", r, who.Name, w.Code, *ran)
				}
				continue
			}
			if w.Code != http.StatusOK || !slices.Equal(*ran, []string{r.String()}) {
				t.Errorf("%s as %s: %d, ran %v", r, who.Name, w.Code, *ran)
			}
		}
	}
	if writes < 7 {
		t.Errorf("only %d writes were tried", writes)
	}
}

// TestAViewerWritesWithNoMethod: the routes that write are POSTs today. One
// that comes with another method is closed to a viewer before it is built.
func TestAViewerWritesWithNoMethod(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, "BREW"} {
		for _, path := range []string{"/api/v1/conversations", "/api/v1/runbooks/x", "/api/v1/search"} {
			h, ran := app(t, gatetest.Viewer())
			if w := ask(h, method, path, page()); w.Code != http.StatusForbidden || errorOf(t, w) != "forbidden" || len(*ran) != 0 {
				t.Errorf("%s %s: %d, ran %v", method, path, w.Code, *ran)
			}
		}
	}
}

func TestAHandlerKnowsThePersonAndTheName(t *testing.T) {
	var who gate.Person
	var name string
	h, err := gate.New(gate.Config{
		Identify: func(*http.Request) (gate.Person, bool) { return gatetest.Operator(), true },
		Handlers: map[string]http.Handler{"GET /api/v1/runbooks/<name>": http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			who, name = gate.PersonFrom(r.Context()), r.PathValue("name")
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	ask(h, http.MethodGet, "/api/v1/runbooks/health-sweep", map[string]string{"Host": "localhost"})
	if who == nil || who.Subject() != "olga" || name != "health-sweep" {
		t.Errorf("person %v, name %q", who, name)
	}
	if gate.PersonFrom(t.Context()) != nil {
		t.Error("a context with nobody in it names a person")
	}
}

// ── a path, a method ────────────────────────────────────────────────────

func TestAPathNotInTheTableIsNotFound(t *testing.T) {
	for _, who := range []gate.Person{nil, gatetest.Operator()} {
		h, ran := app(t, who)
		for _, path := range []string{
			"/no-such-route", "/api/v1/teach", "/api/v1/approvals", "/auth/login", "/auth/me", "/ready", "/metrics",
			"/static", "/health/", "/view/source/", "//health", "/./health", "/static/../health", "/static/../api/v1/stats",
			"/api/v1//stats", "/api/v1/runbooks/", "/api/v1/runbooks/a/b", "/api/v1/runbooks//execute", "", "*", "health",
		} {
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodConnect} {
				w := ask(h, method, path, nil)
				if w.Code != http.StatusNotFound || errorOf(t, w) != "not_found" || w.Header().Get("Location") != "" {
					t.Errorf("%s %q: %d %q", method, path, w.Code, w.Header().Get("Location"))
				}
				closedPolicy(t, path, w)
			}
		}
		if len(*ran) != 0 {
			t.Errorf("ran %v", *ran)
		}
	}
}

func TestAPersonAskingWithTheWrongMethodIsTold(t *testing.T) {
	h, ran := app(t, gatetest.Operator())
	for path, allow := range map[string]string{"/api/v1/stats": "GET, HEAD", "/api/v1/query": "POST", "/api/v1/runbooks/recent": "GET, HEAD"} {
		w := ask(h, http.MethodPut, path, page())
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != allow {
			t.Errorf("PUT %s: %d, Allow %q", path, w.Code, w.Header().Get("Allow"))
		}
	}
	if len(*ran) != 0 {
		t.Errorf("ran %v", *ran)
	}
}

func TestARouteNotBuiltSaysSo(t *testing.T) {
	h, err := gate.New(gate.Config{Identify: func(*http.Request) (gate.Person, bool) { return gatetest.Operator(), true }})
	if err != nil {
		t.Fatal(err)
	}
	w := ask(h, http.MethodPost, "/api/v1/query", map[string]string{"Host": "localhost"}) // a script: no browser header
	if w.Code != http.StatusNotImplemented || errorOf(t, w) != "not_built" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestAHandlerForNoRouteIsRefused(t *testing.T) {
	for _, name := range []string{"GET /api/v1/teach", "PUT /health", "GET /api/v1/runbooks/{name}"} {
		if _, err := gate.New(gate.Config{Handlers: map[string]http.Handler{name: http.NotFoundHandler()}}); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := gate.New(gate.Config{Handlers: map[string]http.Handler{"GET /health": nil}}); err == nil {
		t.Error("a nil handler was taken")
	}
}

// ── the Host allowlist (raft/tests/test_zhen_app_gate.py) ───────────────

func TestAHostOffTheListIsRefusedOnEveryMethod(t *testing.T) {
	h, ran := app(t, gatetest.Operator())
	for _, host := range []string{
		"rebound.test:20103", "rebound.test", "", "evil@localhost", "localhost.evil.test", "localhost.", "zhen.test.evil.test",
		"localhost:20103:1", "localhost:http", "[::1", "[::1]x", "::1", "[::2]", "[localhost]", "127.0.0.2", "[::1", "[::1]20103", "[127.0.0.1]", "localhost/", "a localhost", ":20103", "[]",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions, http.MethodDelete} {
			for _, path := range []string{"/health", "/", "/static/chat.js", "/api/v1/stats", "/no-such-route"} {
				w := ask(h, method, path, map[string]string{"Host": host})
				if w.Code != http.StatusForbidden || !strings.Contains(errorOf(t, w), "Host") {
					t.Errorf("%s %s of host %q: %d", method, path, host, w.Code)
				}
				closedPolicy(t, host, w)
			}
		}
	}
	if len(*ran) != 0 {
		t.Errorf("ran %v", *ran)
	}
}

func TestLoopbackHostsAreOnTheList(t *testing.T) {
	h, _ := app(t, nil)
	for _, host := range []string{"localhost", "127.0.0.1", "[::1]", "localhost:20103", "127.0.0.1:20103", "[::1]:20103", "LocalHost", "zhen.test", "ZHEN.test:443"} {
		if w := ask(h, http.MethodGet, "/health", map[string]string{"Host": host}); w.Code != http.StatusOK {
			t.Errorf("%s: %d", host, w.Code)
		}
	}
}

func TestAnAddressTheFrontListensOnIsServedOnceItIsListed(t *testing.T) {
	// The app binds nothing (ADR-138), so no address is on the list by itself.
	header := map[string]string{"Host": "10.10.20.1:20103"}
	// The retired setting adds none either.
	t.Setenv("ZHEN_BIND_ADDR", "10.10.20.1")
	h, _ := app(t, nil)
	if w := ask(h, http.MethodGet, "/health", header); w.Code != http.StatusForbidden {
		t.Errorf("before it is listed: %d", w.Code)
	}
	h, _ = app(t, nil, "10.10.20.1", " FD00:0:0::1 ")
	if w := ask(h, http.MethodGet, "/health", header); w.Code != http.StatusOK {
		t.Errorf("once it is listed: %d", w.Code)
	}
	if w := ask(h, http.MethodGet, "/health", map[string]string{"Host": "[fd00::1]:20103"}); w.Code != http.StatusOK {
		t.Errorf("a listed IPv6 address: %d", w.Code)
	}
	if w := ask(h, http.MethodGet, "/health", map[string]string{"Host": "[fd00:0::0:1]"}); w.Code != http.StatusOK {
		t.Errorf("the same address, spelled another way: %d", w.Code)
	}
	if w := ask(h, http.MethodGet, "/health", map[string]string{"Host": "[fd00::1%25eth0]"}); w.Code != http.StatusForbidden {
		t.Errorf("an address with a zone: %d", w.Code)
	}
}

// ── /health ─────────────────────────────────────────────────────────────

func TestHealthSaysFourThings(t *testing.T) {
	for _, c := range []struct {
		state gate.HealthState
		want  map[string]any
	}{
		{gate.HealthState{RAGReady: true, WellConnected: true}, map[string]any{"status": "ok", "rag_ready": true, "well_connected": true, "error": nil}},
		{gate.HealthState{RAGReady: true}, map[string]any{"status": "ok", "rag_ready": true, "well_connected": false, "error": nil}},
		{gate.HealthState{}, map[string]any{"status": "degraded", "rag_ready": false, "well_connected": false, "error": nil}},
		{gate.HealthState{StartupFailed: true}, map[string]any{"status": "degraded", "rag_ready": false, "well_connected": false, "error": "startup_failed"}},
	} {
		w := httptest.NewRecorder()
		gate.Health(func() gate.HealthState { return c.state }).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || !maps.Equal(got, c.want) {
			t.Errorf("%+v: %d %s", c.state, w.Code, w.Body)
		}
	}
}

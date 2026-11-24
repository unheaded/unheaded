// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"unheaded/pkg/auth"
)

func TestValidBasePath(t *testing.T) {
	for _, ok := range []string{"", "/kanban", "/a/b", "/tools/kanban-2", "/a.b_c~d"} {
		if err := validBasePath(ok); err != nil {
			t.Errorf("validBasePath(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{
		"/", "kanban", "/kanban/", "//evil.example", "/a//b", "/..", "/a/../b", "/.", "/a/.",
		"https://evil.example", `/"><script>`, "/a b", "/a%2fb", "/a?b", "/a#b", "/a\\b", "/a\nb", "/é",
		"/" + strings.Repeat("a", 300),
	} {
		if err := validBasePath(bad); err == nil {
			t.Errorf("validBasePath(%q) accepted", bad)
		}
	}
}

// page serves one GET through the whole handler, as a proxy would hand it on.
func page(t *testing.T, base, path string, prefixes ...string) *httptest.ResponseRecorder {
	t.Helper()
	s := createTestServer(t)
	s.config.BasePath = base
	h, err := s.buildHandler(auth.ServiceAuthConfig{ServiceName: "kanban-app"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, path, nil)
	for _, p := range prefixes {
		r.Header.Add("X-Forwarded-Prefix", p)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestIndexBase: the page's <base> is "/" unless a proxy says it stripped
// exactly the configured path; what a client puts in the header never
// reaches the page.
func TestIndexBase(t *testing.T) {
	const root, sub = `<base href="/">`, `<base href="/kanban/">`
	cases := []struct {
		name, base string
		prefixes   []string
		want       string
	}{
		{"direct", "/kanban", nil, root},
		{"through the proxy", "/kanban", []string{"/kanban"}, sub},
		{"a client's own value beside the proxy's", "/kanban", []string{"/evil", "/kanban"}, sub},
		{"another prefix", "/kanban", []string{"/evil"}, root},
		{"markup in the header", "/kanban", []string{`/"><script>alert(1)</script>`}, root},
		{"trailing slash is not the configured value", "/kanban", []string{"/kanban/"}, root},
		{"key not set", "", []string{"/kanban"}, root},
		{"key not set, empty header", "", []string{""}, root},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := page(t, tc.base, "/", tc.prefixes...)
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("status %d, type %q", w.Code, w.Header().Get("Content-Type"))
			}
			body := w.Body.String()
			if n := strings.Count(body, "<base "); n != 1 || !strings.Contains(body, tc.want) {
				t.Errorf("%d base elements; want exactly one, %s", n, tc.want)
			}
			if i, j := strings.Index(body, "<base "), strings.Index(body, "css/main.css"); i > j {
				t.Error("base comes after the first relative URL")
			}
			for _, p := range tc.prefixes {
				if strings.Contains(p, "evil") && strings.Contains(body, p) || strings.Contains(body, "alert(1)") {
					t.Errorf("the header's value %q is in the page", p)
				}
			}
			if !strings.Contains(strings.Join(w.Header().Values("Vary"), ","), "X-Forwarded-Prefix") {
				t.Error("no Vary: X-Forwarded-Prefix")
			}
		})
	}
}

func TestIndexMethods(t *testing.T) {
	s := createTestServer(t)
	h, err := s.buildHandler(auth.ServiceAuthConfig{ServiceName: "kanban-app"})
	if err != nil {
		t.Fatal(err)
	}
	for m, want := range map[string]int{http.MethodHead: 200, http.MethodGet: 200, http.MethodPost: 405, http.MethodDelete: 405} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(m, "/", nil))
		if w.Code != want {
			t.Errorf("%s / = %d, want %d", m, w.Code, want)
		}
		if m == http.MethodHead && w.Body.Len() != 0 {
			t.Error("HEAD has a body")
		}
	}
	if w := page(t, "/kanban", "/nothing-here"); w.Code != http.StatusNotFound {
		t.Errorf("unknown path = %d, want 404", w.Code)
	}
	if w := page(t, "/kanban", "/js/api.js"); w.Code != http.StatusOK {
		t.Errorf("asset = %d, want 200", w.Code)
	}
	if csp := page(t, "", "/").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "base-uri 'self'") {
		t.Errorf("CSP lets a base point elsewhere: %q", csp)
	}
}

func TestBuildHandlerRefusesBadBasePath(t *testing.T) {
	s := createTestServer(t)
	s.config.BasePath = "//evil.example"
	if _, err := s.buildHandler(auth.ServiceAuthConfig{ServiceName: "kanban-app"}); err == nil || !strings.Contains(err.Error(), "KANBAN_BASE_PATH") {
		t.Fatalf("err = %v, want one naming KANBAN_BASE_PATH", err)
	}
}

// TestStaticHasNoRootedURL: a URL that starts at the root leaves the board
// when it is served under a path.
func TestStaticHasNoRootedURL(t *testing.T) {
	rooted := regexp.MustCompile("(['\"`])/(api|auth|ws|css|js|health|metrics|ready|static)\\b|(location\\.(origin|host)\\b)")
	err := fs.WalkDir(staticFiles, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !(strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".html") || strings.HasSuffix(p, ".css")) {
			return err
		}
		b, err := staticFiles.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if m := rooted.FindString(line); m != "" && !strings.Contains(line, "request('GET', '/health'") {
				t.Errorf("%s:%d: rooted URL %s: %s", p, i+1, m, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

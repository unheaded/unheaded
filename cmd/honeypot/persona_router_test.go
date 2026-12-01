// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const threePersonas = `personas:
  - {name: router, kind: router}
  - {name: bastion, kind: bastion}
  - {name: web, kind: web}
  - {name: spare, kind: web, enabled: false}
`

// testPersona builds one persona of the given config with its state in a
// temporary directory, and the buffer its log goes to.
func testPersona(t *testing.T, src, name string) (*persona, *lockedBuf) {
	t.Helper()
	c, err := parseConfig(strings.NewReader("persona_state_dir: " + t.TempDir() + "\n" + src))
	if err != nil {
		t.Fatal(err)
	}
	log := &lockedBuf{}
	ps, err := newPersona(c, name, log)
	if err != nil {
		t.Fatal(err)
	}
	return ps, log
}

// Real makers' names never appear in what a persona serves (ADR-154 D6).
var makers = []string{"netgear", "linksys", "tp-link", "tplink", "d-link", "dlink", "asus", "cisco", "juniper", "mikrotik",
	"ubiquiti", "unifi", "huawei", "zyxel", "belkin", "arris", "motorola", "technicolor", "sagemcom", "fritz", "openwrt", "dd-wrt", "synology"}

func noMakers(t *testing.T, where, s string) {
	t.Helper()
	low := strings.ToLower(s)
	for _, m := range makers {
		if strings.Contains(low, m) {
			t.Errorf("%s names %q", where, m)
		}
	}
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func dump(t *testing.T, r *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var h strings.Builder
	_ = r.Header.Write(&h)
	return h.String() + "\n" + string(b)
}

func TestRouterLogin(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "router")
	srv := httptest.NewServer(ps.routerHTTP())
	defer srv.Close()
	cl := &http.Client{CheckRedirect: noRedirect, Timeout: 5 * time.Second}

	r, err := cl.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	page := dump(t, r)
	if r.StatusCode != 200 || !strings.Contains(page, `name="password"`) || r.Header.Get("Server") == "" {
		t.Fatalf("login page: %d\n%s", r.StatusCode, page)
	}
	noMakers(t, "the login page", page)

	// A wrong pair: the page again, counted, the password kept as an HMAC.
	r, err = cl.PostForm(srv.URL+"/login", url.Values{"username": {"admin"}, "password": {"hunter2-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	if page := dump(t, r); r.StatusCode != 200 || !strings.Contains(page, "Login failed") || strings.Contains(page, "hunter2") {
		t.Fatalf("a wrong pair: %d\n%s", r.StatusCode, page)
	}
	if v := ps.m.auth["http-form"].Value(); v != 1 {
		t.Fatalf("http-form attempts %v", v)
	}
	if ps.m.taken["default-login"].Value() != 0 {
		t.Fatal("a wrong pair counted as the bait taken")
	}
	if l := log.String(); strings.Contains(l, "hunter2") || !strings.Contains(l, `"pw_hmac"`) || !strings.Contains(l, `"pw_len":14`) {
		t.Fatalf("log: %s", l)
	}

	// Not logged in: the status page sends you back.
	r, err = cl.Get(srv.URL + "/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = dump(t, r)
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/" {
		t.Fatalf("status without a login: %d %q", r.StatusCode, r.Header.Get("Location"))
	}

	// Both default pairs are taken.
	for i, pw := range []string{"admin", "password"} {
		r, err = cl.PostForm(srv.URL+"/login", url.Values{"username": {"admin"}, "password": {pw}})
		if err != nil {
			t.Fatal(err)
		}
		_ = dump(t, r)
		if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/status" || len(r.Cookies()) != 1 {
			t.Fatalf("admin/%s: %d %v", pw, r.StatusCode, r.Header)
		}
		if v := ps.m.taken["default-login"].Value(); v != float64(i+1) {
			t.Fatalf("bait taken %v", v)
		}
		req, _ := http.NewRequest("GET", srv.URL+"/status", nil)
		req.AddCookie(r.Cookies()[0])
		s, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		page := dump(t, s)
		for _, want := range []string{"bastion", "10.99.13.2", "web", "10.99.13.3", "Uptime", "Firmware"} {
			if !strings.Contains(page, want) {
				t.Errorf("status page lacks %q:\n%s", want, page)
			}
		}
		if strings.Contains(page, "spare") || strings.Contains(page, "10.99.13.4") {
			t.Errorf("a persona switched off is in the DHCP table")
		}
		noMakers(t, "the status page", page)
	}

	r, err = cl.Get(srv.URL + "/cgi-bin/luci")
	if err != nil {
		t.Fatal(err)
	}
	if page := dump(t, r); r.StatusCode != 404 {
		t.Fatalf("unknown path: %d", r.StatusCode)
	} else {
		noMakers(t, "the 404 page", page)
	}

	// A body over read_bytes is not read.
	big := strings.NewReader("username=admin&password=" + strings.Repeat("x", 8192))
	r, err = cl.Post(srv.URL+"/login", "application/x-www-form-urlencoded", big)
	if err == nil {
		_ = dump(t, r)
		if r.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("a large body: %d", r.StatusCode)
		}
	}
	if ps.m.taken["default-login"].Value() != 2 {
		t.Fatal("a large body counted as a login")
	}
}

// A forged or expired cookie is no login.
func TestRouterSession(t *testing.T) {
	ps, _ := testPersona(t, threePersonas, "router")
	id, err := ps.newSession()
	if err != nil || !ps.session(id) {
		t.Fatalf("%q %v", id, err)
	}
	if ps.session(strings.Repeat("0", 32)) || ps.session("") || ps.session(id+"x") {
		t.Fatal("a forged cookie is accepted")
	}
	ps.now = func() time.Time { return time.Now().Add(sessionLife + time.Second) }
	if ps.session(id) {
		t.Fatal("an expired cookie is accepted")
	}
	ps.now = time.Now
	for range maxSessions + 10 {
		if _, err := ps.newSession(); err != nil {
			t.Fatal(err)
		}
	}
	if len(ps.sessions) > maxSessions {
		t.Fatalf("%d sessions kept", len(ps.sessions))
	}
}

// Telnet asks for a login and refuses every one, default pairs included,
// then hangs up after three.
func TestRouterTelnet(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "router")
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); ps.telnet(b) }()
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(a)
	expect := func(s string) {
		t.Helper()
		var got []byte
		for !strings.HasSuffix(string(got), s) {
			c, err := rd.ReadByte()
			if err != nil {
				t.Fatalf("waiting for %q after %q: %v", s, got, err)
			}
			got = append(got, c)
		}
	}
	for _, pair := range [][2]string{{"admin", "admin"}, {"root", "\xff\xfb\x01x"}, {"admin", "password"}} {
		expect("login: ")
		_, _ = io.WriteString(a, pair[0]+"\r\n")
		expect("Password: ")
		_, _ = io.WriteString(a, pair[1]+"\r\n")
		expect("Login incorrect\r\n")
	}
	if _, err := rd.ReadByte(); err == nil {
		t.Fatal("still open after three tries")
	}
	<-done
	if v := ps.m.auth["telnet"].Value(); v != 3 {
		t.Fatalf("telnet attempts %v", v)
	}
	if ps.m.taken["default-login"].Value() != 0 {
		t.Fatal("telnet let a default pair in")
	}
	if l := log.String(); strings.Contains(l, "\xff") || strings.Contains(l, `"password"`) || !strings.Contains(l, `root`) {
		t.Fatalf("log: %s", l)
	}
}

// Many logins at once share the session table safely.
func TestRouterConcurrent(t *testing.T) {
	ps, _ := testPersona(t, threePersonas, "router")
	srv := httptest.NewServer(ps.routerHTTP())
	defer srv.Close()
	cl := &http.Client{CheckRedirect: noRedirect, Timeout: 10 * time.Second}
	errs := make(chan error, 40)
	for i := range 40 {
		go func() {
			pw := "admin"
			if i%2 == 1 {
				pw = "nope"
			}
			r, err := cl.PostForm(srv.URL+"/login", url.Values{"username": {"admin"}, "password": {pw}})
			if err == nil {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
			}
			errs <- err
		}()
	}
	for range 40 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if ps.m.auth["http-form"].Value() != 40 || ps.m.taken["default-login"].Value() != 20 {
		t.Fatalf("%v %v", ps.m.auth["http-form"].Value(), ps.m.taken["default-login"].Value())
	}
}

// Whatever a form holds, the router never panics, never echoes it, and
// answers small.
func FuzzRouterForm(f *testing.F) {
	f.Add("username=admin&password=admin", "/login")
	f.Add("username=%ff%00&password=\x00\xff", "/login")
	f.Add("", "/status")
	f.Add(strings.Repeat("a=", 3000), "/login")
	ps, _ := testPersona(&testing.T{}, threePersonas, "router")
	h := ps.routerHTTP()
	f.Fuzz(func(t *testing.T, body, path string) {
		if u, err := url.ParseRequestURI(path); err != nil || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " ?#%") || u.Path != path {
			return
		}
		req := httptest.NewRequest("POST", "http://router"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		out := w.Body.String()
		if len(out) > 16<<10 {
			t.Fatalf("%d bytes out", len(out))
		}
		if len(body) >= 6 && strings.Contains(out, body) {
			t.Fatalf("the body is echoed: %q", body)
		}
		for i := range len(out) {
			if c := out[i]; (c < 0x20 && c != '\n') || c > 0x7e {
				t.Fatalf("byte %#x in the answer", c)
			}
		}
	})
}

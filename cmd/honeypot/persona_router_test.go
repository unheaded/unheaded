// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bufio"
	"bytes"
	"go/parser"
	"go/token"
	"io"
	"net"
	"strconv"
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

// routerDo sends one raw request to the router's web port and returns the
// raw answer.
func routerDo(t *testing.T, ps *persona, req string) string {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); ps.routerWeb(b) }()
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	go func() { _, _ = io.WriteString(a, req) }()
	out, _ := io.ReadAll(a)
	_ = a.Close()
	<-done
	return string(out)
}

func header(resp, name string) string {
	head, _, _ := strings.Cut(resp, "\r\n\r\n")
	for _, l := range strings.Split(head, "\r\n")[1:] {
		if k, v, ok := strings.Cut(l, ": "); ok && strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func post(path, body, cookie string) string {
	c := ""
	if cookie != "" {
		c = "Cookie: " + cookie + "\r\n"
	}
	return "POST " + path + " HTTP/1.1\r\nHost: r\r\nContent-Type: application/x-www-form-urlencoded\r\n" + c +
		"Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
}

func getWith(path, cookie string) string {
	return "GET " + path + " HTTP/1.1\r\nHost: r\r\nCookie: " + cookie + "\r\n\r\n"
}

func TestRouterLogin(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "router")
	r := routerDo(t, ps, get("/"))
	if status(r) != 200 || !strings.Contains(r, `name="password"`) || header(r, "Server") != routerServer || header(r, "Date") == "" {
		t.Fatalf("login page: %q", r)
	}
	noMakers(t, "the login page", r)

	// A wrong pair: the page again, counted, the password kept as an HMAC.
	r = routerDo(t, ps, post("/login", "username=admin&password=hunter2-secret", ""))
	if status(r) != 200 || !strings.Contains(r, "Login failed") || strings.Contains(r, "hunter2") {
		t.Fatalf("a wrong pair: %q", r)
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
	r = routerDo(t, ps, get("/status"))
	if status(r) != 303 || header(r, "Location") != "/" {
		t.Fatalf("status without a login: %q", r)
	}

	// Both default pairs are taken.
	for i, pw := range []string{"admin", "password"} {
		r = routerDo(t, ps, post("/login", "username=admin&password="+pw, ""))
		cookie, _, _ := strings.Cut(header(r, "Set-Cookie"), ";")
		if status(r) != 303 || header(r, "Location") != "/status" || !strings.HasPrefix(cookie, "sid=") || !strings.Contains(header(r, "Set-Cookie"), "HttpOnly") {
			t.Fatalf("admin/%s: %q", pw, r)
		}
		if v := ps.m.taken["default-login"].Value(); v != float64(i+1) {
			t.Fatalf("bait taken %v", v)
		}
		page := routerDo(t, ps, getWith("/status", "theme=dark; "+cookie))
		for _, want := range []string{"bastion", "10.99.13.2", "web", "10.99.13.3", "Uptime", "Firmware"} {
			if !strings.Contains(page, want) {
				t.Errorf("status page lacks %q:\n%s", want, page)
			}
		}
		if strings.Contains(page, "spare") || strings.Contains(page, "10.99.13.4") {
			t.Errorf("a persona switched off is in the DHCP table")
		}
		noMakers(t, "the status page", page)
		if r := routerDo(t, ps, getWith("/", cookie)); status(r) != 303 || header(r, "Location") != "/status" {
			t.Fatalf("logged in, / goes to the status page: %q", r)
		}
	}

	if r := routerDo(t, ps, get("/cgi-bin/luci")); status(r) != 404 {
		t.Fatalf("unknown path: %q", r)
	} else {
		noMakers(t, "the 404 page", r)
	}
	if r := routerDo(t, ps, "DELETE /login HTTP/1.1\r\n\r\n"); status(r) != 405 {
		t.Fatalf("DELETE /login: %q", r)
	}
	if r := routerDo(t, ps, "HEAD / HTTP/1.1\r\n\r\n"); status(r) != 200 || body(r) != "" || header(r, "Content-Length") == "0" {
		t.Fatalf("HEAD: %q", r)
	}

	// A body over read_bytes is not read; a broken head is a 400.
	if r := routerDo(t, ps, post("/login", "username=admin&password="+strings.Repeat("x", 8192), "")); status(r) != 413 {
		t.Fatalf("a large body: %q", r)
	}
	for _, bad := range []string{"GARBAGE\r\n\r\n", "GET / HTTP/1.1\r\nno colon\r\n\r\n", "POST /login HTTP/1.1\r\nContent-Length: -1\r\n\r\n",
		"GET / HTTP/1.1\r\nX: " + strings.Repeat("a", 5000) + "\r\n\r\n"} {
		if r := routerDo(t, ps, bad); status(r) != 400 {
			t.Errorf("%.30q: %q", bad, r)
		}
	}
	if ps.m.taken["default-login"].Value() != 2 {
		t.Fatal("a refused request counted as a login")
	}
}

// The router answers on its connection only: no net/http, whose answers to
// odd requests are Go's own.
func TestRouterImports(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "persona_router.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range f.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p == "net/http" || p == "os" || p == "os/exec" {
			t.Errorf("persona_router.go imports %s", p)
		}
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
	ids := []string{}
	at := time.Now()
	ps.now = func() time.Time { return at }
	for range maxSessions + 10 {
		at = at.Add(time.Second)
		id, err := ps.newSession()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if len(ps.sessions) > maxSessions {
		t.Fatalf("%d sessions kept", len(ps.sessions))
	}
	if ps.session(ids[9]) || !ps.session(ids[10]) || !ps.session(ids[len(ids)-1]) {
		t.Error("past the bound the oldest login goes, and no other")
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
	errs := make(chan string, 40)
	for i := range 40 {
		go func() {
			pw := "admin"
			if i%2 == 1 {
				pw = "nope"
			}
			a, b := net.Pipe()
			go ps.routerWeb(b)
			_ = a.SetDeadline(time.Now().Add(10 * time.Second))
			go func() { _, _ = io.WriteString(a, post("/login", "username=admin&password="+pw, "")) }()
			out, _ := io.ReadAll(a)
			_ = a.Close()
			errs <- string(out)
		}()
	}
	for range 40 {
		if r := <-errs; status(r) != 200 && status(r) != 303 {
			t.Fatalf("%q", r)
		}
	}
	if ps.m.auth["http-form"].Value() != 40 || ps.m.taken["default-login"].Value() != 20 {
		t.Fatalf("%v %v", ps.m.auth["http-form"].Value(), ps.m.taken["default-login"].Value())
	}
}

// Whatever the request, the router never panics, never echoes it, and
// answers small and printable.
func FuzzRouterForm(f *testing.F) {
	f.Add("POST /login HTTP/1.1\r\nContent-Length: 29\r\n\r\nusername=admin&password=admin")
	f.Add("POST /login HTTP/1.1\r\nContent-Length: 20\r\n\r\nusername=%ff%00&pass")
	f.Add("GET /status HTTP/1.1\r\nCookie: sid=;;;=\r\n\r\n")
	f.Add("GET / HTTP/1.0\r\n\r\n")
	ps, _ := testPersona(&testing.T{}, threePersonas, "router")
	f.Fuzz(func(t *testing.T, req string) {
		if len(req) > 6000 {
			return
		}
		c := &memConn{in: strings.NewReader(req)}
		ps.routerWeb(c)
		r := c.out.String()
		if len(r) > 16<<10 {
			t.Fatalf("%d bytes out", len(r))
		}
		_, reqBody, _ := strings.Cut(req, "\r\n\r\n")
		// The router's own pages may hold the same words ("username"); only
		// text that none of them holds counts as an echo.
		known := routerLoginPage(false) + routerLoginPage(true) + routerNotFound + ps.routerStatusPage()
		for _, c := range []int{400, 405, 413, 500} {
			known += routerError(c).body
		}
		if len(reqBody) >= 8 && strings.Contains(r, reqBody) && !strings.Contains(known, reqBody) {
			t.Fatalf("the body is echoed: %q", reqBody)
		}
		for i := range len(r) {
			if c := r[i]; (c < 0x20 && c != '\r' && c != '\n') || c > 0x7e {
				t.Fatalf("byte %#x in the answer", c)
			}
		}
	})
}

// memConn is a connection whose input ends after what it was given.
type memConn struct {
	in  io.Reader
	out bytes.Buffer
}

func (m *memConn) Read(p []byte) (int, error)       { return m.in.Read(p) }
func (m *memConn) Write(p []byte) (int, error)      { return m.out.Write(p) }
func (m *memConn) Close() error                     { return nil }
func (m *memConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (m *memConn) RemoteAddr() net.Addr             { return &net.TCPAddr{Port: 1} }
func (m *memConn) SetDeadline(time.Time) error      { return nil }
func (m *memConn) SetReadDeadline(time.Time) error  { return nil }
func (m *memConn) SetWriteDeadline(time.Time) error { return nil }

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"go/parser"
	"go/token"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
)

// webDo sends one raw request to the web persona and returns the raw answer.
func webDo(t *testing.T, ps *persona, req string) string {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); ps.web(b) }()
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	go func() { _, _ = io.WriteString(a, req) }()
	out, _ := io.ReadAll(a)
	_ = a.Close()
	<-done
	return string(out)
}

func status(resp string) int {
	f := strings.Fields(resp)
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

func body(resp string) string {
	_, b, _ := strings.Cut(resp, "\r\n\r\n")
	return b
}

func get(target string) string {
	return "GET " + target + " HTTP/1.1\r\nHost: anything\r\nUser-Agent: x\r\n\r\n"
}

func TestWebItWorks(t *testing.T) {
	ps, _ := testPersona(t, threePersonas, "web")
	r := webDo(t, ps, get("/"))
	if status(r) != 200 || !strings.Contains(r, "\r\nServer: Apache/2.4.49 (Unix)\r\n") || !strings.Contains(body(r), "It works!") || !strings.Contains(r, "\r\nDate: ") {
		t.Fatalf("%q", r)
	}
	h := webDo(t, ps, "HEAD / HTTP/1.1\r\nHost: x\r\n\r\n")
	if status(h) != 200 || body(h) != "" || !strings.Contains(h, "Content-Length: "+strconv.Itoa(len(body(r)))) {
		t.Fatalf("HEAD: %q", h)
	}
	o := webDo(t, ps, "OPTIONS / HTTP/1.1\r\nHost: x\r\n\r\n")
	if status(o) != 200 || !strings.Contains(o, "Allow: GET,POST,OPTIONS,HEAD") {
		t.Fatalf("OPTIONS: %q", o)
	}
	for _, bad := range []string{"GARBAGE\r\n\r\n", "GET /\r\n\r\n", "GET / HTTP/9.9\r\n\r\n", "GET " + strings.Repeat("a", 5000) + " HTTP/1.1\r\n\r\n"} {
		if r := webDo(t, ps, bad); status(r) != 400 || !strings.Contains(r, "Apache/2.4.49") {
			t.Errorf("%.20q: %q", bad, r)
		}
	}
	nf := webDo(t, ps, get("/admin/<script>"))
	if status(nf) != 404 || !strings.Contains(nf, "The requested URL was not found on this server.") || strings.Contains(nf, "script") || strings.Contains(nf, "anything") {
		t.Fatalf("404: %q", nf)
	}
}

// CVE-2021-41773 and -42013 in their known spellings reach the planted home;
// a plain ../ does not (Apache cleans it before the bug).
func TestWebTraversal(t *testing.T) {
	ps, log := testPersona(t, threePersonas, "web")
	key, err := os.ReadFile(filepath.Join(ps.state, "canary.key"))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"/cgi-bin/.%2e/.%2e/.%2e/.%2e/home/deploy/.env",
		"/icons/.%2e/%2e%2e/%2e%2e/%2e%2e/home/deploy/.env",
		"/cgi-bin/.%%32%65/.%%32%65/.%%32%65/.%%32%65/home/deploy/.env",
		"/icons/%%32%65%%32%65/%%32%65%%32%65/%%32%65%%32%65/%%32%65%%32%65/home/deploy/.env?x=1",
	} {
		r := webDo(t, ps, get(target))
		if status(r) != 200 || !strings.Contains(body(r), "UNHEADED_API_KEY="+strings.TrimSpace(string(key))) {
			t.Fatalf("%s: %q", target, r)
		}
	}
	if v := ps.m.read["env"].Value(); v != 4 {
		t.Fatalf("env reads %v", v)
	}
	r := webDo(t, ps, get("/icons/.%2e/%2e%2e/%2e%2e/%2e%2e/etc/passwd"))
	if status(r) != 200 || !strings.Contains(body(r), "deploy:x:1000") || ps.m.read["passwd"].Value() != 1 {
		t.Fatalf("passwd: %q", r)
	}
	r = webDo(t, ps, get("/icons/.%2e/%2e%2e/%2e%2e/%2e%2e/home/deploy/.ssh/config"))
	if !strings.Contains(body(r), "Host bastion") || !strings.Contains(body(r), "10.99.13.2") {
		t.Fatalf("ssh config: %q", r)
	}
	r = webDo(t, ps, get("/icons/.%2e/%2e%2e/%2e%2e/%2e%2e/home/deploy/"))
	if status(r) != 200 || !strings.Contains(body(r), "Index of /home/deploy") || !strings.Contains(body(r), ".env") {
		t.Fatalf("listing: %q", r)
	}
	for _, target := range []string{"/../../../../home/deploy/.env", "/home/deploy/.env", "/cgi-bin/../../../../etc/passwd", "/icons/.%2e/%2e%2e/%2e%2e/%2e%2e/etc/shadow"} {
		if r := webDo(t, ps, get(target)); status(r) == 200 {
			t.Errorf("%s: %q", target, r)
		}
	}
	if l := log.String(); strings.Contains(l, strings.TrimSpace(string(key))) || !strings.Contains(l, `"bait":"env"`) {
		t.Fatalf("log: %s", l)
	}
}

// The canary is a uhk_ key in every way pkg/auth checks, made once, kept
// 0600, with its hash beside it for the auth layer (P5).
func TestCanaryFiles(t *testing.T) {
	ps, _ := testPersona(t, threePersonas, "web")
	k, err := os.ReadFile(filepath.Join(ps.state, "canary.key"))
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(k))
	if !auth.IsAPIKey(key) || key != ps.canary {
		t.Fatalf("%q is not a uhk_ key", key)
	}
	h, err := os.ReadFile(filepath.Join(ps.state, "canary.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(key))
	if strings.TrimSpace(string(h)) != hex.EncodeToString(sum[:]) || strings.TrimSpace(string(h)) != auth.LegacyAPIKeyHash(key) {
		t.Fatal("canary.sha256 is not the key's hash")
	}
	for name, mode := range map[string]os.FileMode{"canary.key": 0o600, "canary.sha256": 0o600} {
		st, err := os.Stat(filepath.Join(ps.state, name))
		if err != nil || st.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v", name, st.Mode(), err)
		}
	}
	again, err := loadCanary(ps.state)
	if err != nil || again != key {
		t.Fatalf("not kept across a restart: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ps.state, "canary.key"), []byte("uhk_short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCanary(ps.state); err == nil {
		t.Fatal("a malformed canary is accepted")
	}
	// Other personas have none.
	r, _ := testPersona(t, threePersonas, "router")
	if r.canary != "" {
		t.Fatal("the router has a canary")
	}
}

// The web persona reaches the host through nothing but its connection: no
// file, no file server (ADR-154 P1).
func TestWebImports(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "persona_web.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		switch p {
		case "os", "os/exec", "syscall", "io/fs", "path/filepath", "net/http", "io/ioutil", "embed":
			t.Errorf("persona_web.go imports %s", p)
		}
	}
}

// Whatever the request line, the web persona never panics, never answers 200
// for a path that is not planted, and never echoes the target.
func FuzzWebPath(f *testing.F) {
	f.Add("GET /cgi-bin/.%2e/.%2e/.%2e/.%2e/home/deploy/.env HTTP/1.1")
	f.Add("GET /%%32%65 HTTP/1.0")
	f.Add("HEAD /icons/ HTTP/1.1")
	f.Add("GET /%zz%%%2 HTTP/1.1")
	ps, _ := testPersona(&testing.T{}, threePersonas, "web")
	planted := ps.webFiles()
	f.Fuzz(func(t *testing.T, line string) {
		if strings.ContainsAny(line, "\r\n") || len(line) > 3000 {
			return
		}
		target, fsPath, ok := ps.resolve(line)
		_ = target
		if ok {
			if _, file := planted[fsPath]; !file && !webDirs[fsPath] && fsPath != webRoot {
				t.Fatalf("%q resolved to %q, not planted", line, fsPath)
			}
		}
		r, _, _ := ps.webRespond(line)
		// An error answer is one of the fixed pages: nothing of the request
		// is in it (405 names the method, which is [A-Z]{1,16}).
		fixed := map[int]string{
			400: ps.page(400, "Bad Request", "Your browser sent a request that this server could not understand.<br />\n"),
			403: ps.page(403, "Forbidden", "You don't have permission to access this resource."),
			404: ps.page(404, "Not Found", "The requested URL was not found on this server."),
		}
		if want, ok := fixed[status(r)]; ok && body(r) != want && !strings.HasPrefix(line, "HEAD ") {
			t.Fatalf("%q: the %d page is not the fixed one:\n%s", line, status(r), body(r))
		}
		for i := range len(r) {
			if c := r[i]; (c < 0x20 && c != '\r' && c != '\n') || c > 0x7e {
				t.Fatalf("byte %#x", c)
			}
		}
	})
}

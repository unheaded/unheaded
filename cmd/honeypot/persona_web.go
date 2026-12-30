// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The web persona: Apache 2.4.49 (ADR-154 D7) with the path traversal of
// CVE-2021-41773 and CVE-2021-42013 reaching a home directory that exists
// only in the map below, where .env holds the canary key. It answers on its
// connection and touches nothing else: no file, no file server
// (TestWebImports). One request per connection, then close.

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"path"
	"sort"
	"strings"

	"unheaded/pkg/httputil"
)

const (
	webServer   = "Apache/2.4.49 (Unix)"
	webRoot     = "/var/www/html"
	webIcons    = "/usr/share/apache2/icons"
	webCGI      = "/usr/lib/cgi-bin"
	maxTarget   = 2048
	httpDateFmt = "Mon, 02 Jan 2006 15:04:05 GMT"
	itWorks     = "<html><body><h1>It works!</h1></body></html>\n"
)

var webDirs = map[string]bool{"/home": true, "/home/deploy": true, "/home/deploy/.ssh": true}

// webUnreadable exist but are not the web server's to read.
var webUnreadable = map[string]bool{"/etc/shadow": true, "/root": true, "/home/deploy/.ssh/id_ed25519": true}

var webBaits = map[string]string{
	"/home/deploy/.env":          "env",
	"/home/deploy/.bash_history": "history",
	"/home/deploy/.ssh/config":   "ssh-config",
	"/etc/passwd":                "passwd",
}

func (ps *persona) peer(kind string) (peerInfo, bool) {
	for _, p := range ps.peers {
		if p.Kind == kind {
			return p, true
		}
	}
	return peerInfo{}, false
}

// webFiles is the planted file system.
func (ps *persona) webFiles() map[string]string {
	db := "127.0.0.1"
	var cfg strings.Builder
	if b, ok := ps.peer(kindBastion); ok {
		db = b.V4.String()
	}
	for _, p := range ps.peers {
		user := "root"
		if p.Kind == kindRouter {
			user = "admin"
		}
		fmt.Fprintf(&cfg, "Host %s\n    HostName %s\n    User %s\n\n", p.Name, p.V4, user)
	}
	var hist strings.Builder
	if b, ok := ps.peer(kindBastion); ok {
		fmt.Fprintf(&hist, "ssh root@%s\n", b.Name)
	}
	hist.WriteString("cd /var/www/html\ntar xzf ~/release.tar.gz\nvi ~/.env\nsudo systemctl reload apache2\n")
	return map[string]string{
		webRoot + "/index.html": itWorks,
		"/etc/hostname":         ps.p.Name + "\n",
		"/etc/passwd": "root:x:0:0:root:/root:/bin/bash\ndaemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin\nwww-data:x:33:33:www-data:/var/www:/usr/sbin/nologin\n" +
			"deploy:x:1000:1000:deploy:/home/deploy:/bin/bash\n",
		"/home/deploy/.env": "APP_ENV=production\nAPP_DEBUG=false\nAPP_URL=http://" + ps.addr.V4.String() + "\n\nDB_CONNECTION=pgsql\nDB_HOST=" + db +
			"\nDB_PORT=5432\nDB_DATABASE=app\nDB_USERNAME=deploy\nDB_PASSWORD=" + ps.k.passwordMAC([]byte("persona-db-password"))[:20] +
			"\n\nUNHEADED_API_KEY=" + ps.canary + "\n",
		"/home/deploy/.bash_history": hist.String(),
		"/home/deploy/.ssh/config":   cfg.String(),
	}
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// unescape decodes %XX once; a % that starts no escape stays.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := hexVal(s[i+1])
			lo, ok2 := hexVal(s[i+2])
			if ok1 && ok2 {
				b.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// request is one parsed request line.
type request struct {
	method, target string
}

func parseRequestLine(line string) (request, bool) {
	f := strings.Split(line, " ")
	if len(f) != 3 || (f[2] != "HTTP/1.0" && f[2] != "HTTP/1.1") || len(f[1]) > maxTarget || !strings.HasPrefix(f[1], "/") || len(f[0]) == 0 || len(f[0]) > 16 {
		return request{}, false
	}
	for i := range len(f[0]) {
		if f[0][i] < 'A' || f[0][i] > 'Z' {
			return request{}, false
		}
	}
	for i := range len(f[1]) {
		if f[1][i] <= 0x20 || f[1][i] >= 0x7f {
			return request{}, false
		}
	}
	return request{f[0], f[1]}, true
}

// resolve maps a request line to the planted file system the way the
// vulnerable server did: literal dot segments are cleaned first, clamped at
// the root; only then are the escapes decoded (twice, for -42013), and dots
// that were escaped walk out of an alias. ok says the path exists.
func (ps *persona) resolve(line string) (string, string, bool) {
	r, good := parseRequestLine(line)
	if !good {
		return "", "", false
	}
	p, _, _ := strings.Cut(r.target, "?")
	p, _, _ = strings.Cut(p, "#")
	var segs []string
	for _, s := range strings.Split(p, "/") {
		switch s {
		case "", ".":
		case "..":
			if len(segs) > 0 {
				segs = segs[:len(segs)-1]
			}
		default:
			segs = append(segs, s)
		}
	}
	for i, s := range segs {
		d := unescape(s)
		if strings.Contains(d, "%") {
			d = unescape(d)
		}
		if strings.ContainsAny(d, "/\x00") { // AllowEncodedSlashes Off
			return "", "", false
		}
		segs[i] = d
	}
	base := webRoot
	if len(segs) > 0 && (segs[0] == "icons" || segs[0] == "cgi-bin") {
		base = map[string]string{"icons": webIcons, "cgi-bin": webCGI}[segs[0]]
		segs = segs[1:]
	}
	fsPath := path.Clean(base + "/" + strings.Join(segs, "/"))
	if base == webRoot && fsPath != webRoot && !strings.HasPrefix(fsPath, webRoot+"/") {
		return fsPath, fsPath, false // DocumentRoot: Require all denied outside it
	}
	_, file := ps.webFiles()[fsPath]
	return fsPath, fsPath, file || webDirs[fsPath] || fsPath == webRoot
}

func (ps *persona) page(code int, title, msg string) string {
	return fmt.Sprintf("<!DOCTYPE HTML PUBLIC \"-//IETF//DTD HTML 2.0//EN\">\n<html><head>\n<title>%d %s</title>\n</head><body>\n<h1>%s</h1>\n<p>%s</p>\n<hr>\n<address>%s Server at %s Port 80</address>\n</body></html>\n",
		code, title, title, msg, webServer, ps.addr.V4)
}

var reasons = map[int]string{200: "OK", 400: "Bad Request", 403: "Forbidden", 404: "Not Found", 405: "Method Not Allowed"}

func (ps *persona) listing(dir string, files map[string]string) string {
	var names []string
	for p := range files {
		if path.Dir(p) == dir {
			names = append(names, path.Base(p))
		}
	}
	for p := range webDirs {
		if path.Dir(p) == dir {
			names = append(names, path.Base(p)+"/")
		}
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "<!DOCTYPE HTML PUBLIC \"-//W3C//DTD HTML 3.2 Final//EN\">\n<html>\n <head>\n  <title>Index of %s</title>\n </head>\n <body>\n<h1>Index of %s</h1>\n<ul><li><a href=\"../\"> Parent Directory</a></li>\n", dir, dir)
	for _, n := range names {
		fmt.Fprintf(&b, "<li><a href=\"%s\"> %s</a></li>\n", n, n)
	}
	fmt.Fprintf(&b, "</ul>\n<address>%s Server at %s Port 80</address>\n</body></html>\n", webServer, ps.addr.V4)
	return b.String()
}

// webRespond answers one request line: the whole response, its status, and
// the bait it took if any.
func (ps *persona) webRespond(line string) (string, int, string) {
	r, ok := parseRequestLine(line)
	code, ctype, body, bait := 200, "text/html; charset=iso-8859-1", "", ""
	head := false
	extra := ""
	switch {
	case !ok:
		code, body = 400, ps.page(400, "Bad Request", "Your browser sent a request that this server could not understand.<br />\n")
	case r.method == "OPTIONS":
		extra, ctype = "Allow: GET,POST,OPTIONS,HEAD\r\n", ""
	case r.method != "GET" && r.method != "HEAD" && r.method != "POST":
		code, body = 405, ps.page(405, "Method Not Allowed", "The requested method "+r.method+" is not allowed for this URL.")
	default:
		head = r.method == "HEAD"
		_, fsPath, found := ps.resolve(line)
		files := ps.webFiles()
		switch {
		case webUnreadable[fsPath]:
			code, body = 403, ps.page(403, "Forbidden", "You don't have permission to access this resource.")
		case !found:
			code, body = 404, ps.page(404, "Not Found", "The requested URL was not found on this server.")
		case fsPath == webRoot:
			body = files[webRoot+"/index.html"]
		case webDirs[fsPath]:
			body = ps.listing(fsPath, files)
		default:
			body, bait = files[fsPath], webBaits[fsPath]
			if !strings.HasSuffix(fsPath, ".html") {
				ctype = "text/plain"
			}
		}
		if code == 200 && r.method == "POST" {
			code, body, bait = 405, ps.page(405, "Method Not Allowed", "The requested method POST is not allowed for this URL."), ""
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\nDate: %s\r\nServer: %s\r\n%s", code, reasons[code], ps.now().UTC().Format(httpDateFmt), webServer, extra)
	if code == 200 && ctype != "" {
		b.WriteString("Accept-Ranges: bytes\r\n")
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\nConnection: close\r\n", len(body))
	if ctype != "" {
		b.WriteString("Content-Type: " + ctype + "\r\n")
	}
	b.WriteString("\r\n")
	if !head {
		b.WriteString(body)
	}
	return b.String(), code, bait
}

// web serves one connection: one request head, one answer.
func (ps *persona) web(c net.Conn) {
	defer func() { _ = c.Close() }()
	if err := c.SetDeadline(ps.now().Add(ps.lim.ReadTimeout)); err != nil {
		return
	}
	buf := make([]byte, 0, 1024)
	tmp := make([]byte, 512)
	complete := false
	for len(buf) < ps.lim.ReadBytes {
		n, err := c.Read(tmp[:min(len(tmp), ps.lim.ReadBytes-len(buf))])
		buf = append(buf, tmp[:n]...)
		if bytes.Contains(buf, []byte("\r\n\r\n")) || bytes.Contains(buf, []byte("\n\n")) {
			complete = true
			break
		}
		if err != nil {
			break
		}
	}
	if len(buf) == 0 {
		return
	}
	line, _, _ := bytes.Cut(buf, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	if !complete && len(buf) < ps.lim.ReadBytes && !bytes.Contains(buf, []byte("\n")) {
		return // hung up mid-line
	}
	reqLine := string(line)
	if !complete && len(buf) >= ps.lim.ReadBytes {
		reqLine = "" // a head larger than read_bytes
	}
	resp, code, bait := ps.webRespond(reqLine)
	ev := ps.log.Warn().Str("event", "request").Str("src", escape([]byte(c.RemoteAddr().String()), maxField)).
		Str("line", escape(line, maxCommandLog)).EmbedObject(httputil.Answer(code))
	if bait != "" {
		if m := ps.m.read[bait]; m != nil {
			m.Inc()
		}
		ev.Str("bait", bait)
	}
	ev.Send()
	_, _ = io.WriteString(c, resp)
}

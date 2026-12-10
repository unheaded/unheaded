// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"html"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The router persona, on a small raw responder like the web persona's (Go's
// net/http would answer odd requests the way only Go does): a small home
// router's web login that takes the
// default pairs, then shows a DHCP table naming the other personas; and a
// telnet login that takes nothing. No maker's name anywhere (ADR-154 D6).

const (
	routerServer   = "httpd"
	routerModel    = "AC1200 Dual Band Wireless Router"
	routerFirmware = "V2.4.17 build 230914"
	routerTries    = 3
	maxLine        = 64
)

var routerDefaults = [][2]string{{"admin", "admin"}, {"admin", "password"}}

func defaultPair(user, pw string) bool {
	ok := 0
	for _, p := range routerDefaults {
		ok |= subtle.ConstantTimeCompare([]byte(user), []byte(p[0])) & subtle.ConstantTimeCompare([]byte(pw), []byte(p[1]))
	}
	return ok == 1
}

const routerHead = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>%s</title>
<style>body{font-family:sans-serif;background:#eef1f4;margin:0}.box{width:380px;margin:80px auto;background:#fff;padding:24px;border:1px solid #c8ced6}
h1{font-size:18px}label{display:block;margin-top:10px}input{width:100%%;padding:6px}table{border-collapse:collapse;width:100%%}
td,th{border:1px solid #c8ced6;padding:4px 8px;font-size:13px;text-align:left}.err{color:#b00}</style></head><body><div class="box">
`

const routerFoot = `<p style="font-size:11px;color:#777">` + routerModel + ` &middot; Firmware ` + routerFirmware + `</p></div></body></html>
`

func routerLoginPage(failed bool) string {
	msg := ""
	if failed {
		msg = `<p class="err">Login failed. Check the user name and password.</p>`
	}
	return fmt.Sprintf(routerHead, "Router Login") + `<h1>Router Login</h1>` + msg + `
<form method="post" action="/login"><label>User name<input name="username" autocomplete="username"></label>
<label>Password<input type="password" name="password" autocomplete="current-password"></label>
<p><button type="submit">Log in</button></p></form>
` + routerFoot
}

// fakeMAC is a locally administered address made from a name: stable, and
// no maker's.
func fakeMAC(name string) string {
	h := sha256.Sum256([]byte("unheaded-persona-mac:" + name))
	return fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", h[0], h[1], h[2], h[3], h[4])
}

func (ps *persona) routerStatusPage() string {
	up := ps.now().Sub(ps.start).Truncate(time.Second)
	var b strings.Builder
	fmt.Fprintf(&b, routerHead, "Status")
	fmt.Fprintf(&b, `<h1>Status</h1><table>
<tr><th>Model</th><td>%s</td></tr><tr><th>Firmware</th><td>%s</td></tr>
<tr><th>Uptime</th><td>%d days %02d:%02d:%02d</td></tr><tr><th>LAN address</th><td>%s</td></tr>
<tr><th>WAN</th><td>Connected (DHCP)</td></tr></table>
<h1>DHCP clients</h1><table><tr><th>Host name</th><th>Address</th><th>MAC</th><th>Lease</th></tr>
`, routerModel, routerFirmware, int(up.Hours())/24, int(up.Hours())%24, int(up.Minutes())%60, int(up.Seconds())%60, html.EscapeString(ps.addr.V4.String()))
	for _, p := range ps.peers {
		fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td><td>%s</td><td>23:41:07</td></tr>\n", html.EscapeString(p.Name), html.EscapeString(p.V4.String()), fakeMAC(p.Name))
	}
	b.WriteString("</table>\n" + routerFoot)
	return b.String()
}

const routerNotFound = `<!DOCTYPE html><html><head><title>404 Not Found</title></head><body><h1>404 Not Found</h1><p>The page was not found on this server.</p></body></html>
`

// httpReq is one request as the router reads it.
type httpReq struct {
	method, path string
	header       map[string]string // lower-case names, the first value
	body         []byte
	src          string
}

// readRouterRequest reads one request head and its body, at most limit
// octets in all. status is 0 for a request, 400 or 413 for one refused, -1
// when the peer went away first.
func readRouterRequest(c net.Conn, limit int) (httpReq, int) {
	var r httpReq
	buf := make([]byte, 0, 1024)
	tmp := make([]byte, 512)
	end := -1
	for end < 0 {
		if len(buf) >= limit {
			return r, 400
		}
		n, err := c.Read(tmp[:min(len(tmp), limit-len(buf))])
		buf = append(buf, tmp[:n]...)
		end = bytes.Index(buf, []byte("\r\n\r\n"))
		if end < 0 && err != nil {
			if len(buf) == 0 {
				return r, -1
			}
			return r, 400
		}
	}
	lines := strings.Split(string(buf[:end]), "\r\n")
	req, ok := parseRequestLine(lines[0])
	if !ok {
		return r, 400
	}
	r.method = req.method
	r.path, _, _ = strings.Cut(req.target, "?")
	r.header = map[string]string{}
	for _, l := range lines[1:] {
		k, v, ok := strings.Cut(l, ":")
		if !ok || k == "" || strings.ContainsAny(k, " \t") {
			return r, 400
		}
		k = strings.ToLower(k)
		if _, seen := r.header[k]; !seen {
			r.header[k] = strings.TrimSpace(v)
		}
	}
	rest := buf[end+4:]
	if cl, ok := r.header["content-length"]; ok {
		n, err := strconv.Atoi(cl)
		switch {
		case err != nil || n < 0:
			return r, 400
		case n > limit-end-4:
			return r, 413
		}
		body := make([]byte, n)
		got := copy(body, rest)
		if _, err := io.ReadFull(c, body[got:]); err != nil {
			return r, 400
		}
		r.body = body
	}
	return r, 0
}

func (r httpReq) cookie(name string) string {
	for _, part := range strings.Split(r.header["cookie"], ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok && k == name {
			return v
		}
	}
	return ""
}

// routerResponse is what the router sends back.
type routerResponse struct {
	code      int
	body      string
	location  string
	setCookie string
}

var routerReasons = map[int]string{200: "OK", 303: "See Other", 400: "Bad Request", 404: "Not Found", 405: "Method Not Allowed", 413: "Request Entity Too Large", 500: "Internal Server Error"}

func routerError(code int) routerResponse {
	return routerResponse{code: code, body: fmt.Sprintf("<!DOCTYPE html><html><head><title>%d %s</title></head><body><h1>%d %s</h1></body></html>\n", code, routerReasons[code], code, routerReasons[code])}
}

// routerRespond answers one request.
func (ps *persona) routerRespond(r httpReq) routerResponse {
	get := r.method == "GET" || r.method == "HEAD"
	logged := ps.session(r.cookie("sid"))
	switch {
	case r.path == "/" && get:
		if logged {
			return routerResponse{code: 303, location: "/status"}
		}
		return routerResponse{code: 200, body: routerLoginPage(false)}
	case r.path == "/login" && r.method == "POST":
		return ps.routerLogin(r)
	case r.path == "/status" && get:
		if !logged {
			return routerResponse{code: 303, location: "/"}
		}
		return routerResponse{code: 200, body: ps.routerStatusPage()}
	case r.path == "/" || r.path == "/login" || r.path == "/status":
		return routerError(405)
	}
	return routerResponse{code: 404, body: routerNotFound}
}

func (ps *persona) routerLogin(r httpReq) routerResponse {
	form, _ := url.ParseQuery(string(r.body)) // a malformed body is a login with what parsed
	user, pw := form.Get("username"), form.Get("password")
	ps.m.auth["http-form"].Inc()
	ev := ps.log.Warn().Str("event", "login").Str("method", "http-form").Str("src", escape([]byte(r.src), maxField)).
		Str("user", escape([]byte(user), maxField)).Str("pw_hmac", ps.k.passwordMAC([]byte(pw))).Int("pw_len", len(pw))
	if !defaultPair(user, pw) {
		ev.Str("outcome", "refused").Send()
		return routerResponse{code: 200, body: routerLoginPage(true)}
	}
	id, err := ps.newSession()
	if err != nil {
		ev.Str("outcome", "error").Send()
		return routerError(500)
	}
	ps.m.taken["default-login"].Inc()
	ev.Str("outcome", "bait_taken").Send()
	return routerResponse{code: 303, location: "/status", setCookie: "sid=" + id + "; Path=/; HttpOnly; SameSite=Strict"}
}

func (ps *persona) routerWrite(resp routerResponse, head bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\nServer: %s\r\nDate: %s\r\n", resp.code, routerReasons[resp.code], routerServer, ps.now().UTC().Format(httpDateFmt))
	if resp.location != "" {
		b.WriteString("Location: " + resp.location + "\r\n")
	}
	if resp.setCookie != "" {
		b.WriteString("Set-Cookie: " + resp.setCookie + "\r\n")
	}
	fmt.Fprintf(&b, "Content-Type: text/html; charset=utf-8\r\nCache-Control: no-store\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(resp.body))
	if !head {
		b.WriteString(resp.body)
	}
	return b.String()
}

// routerWeb serves one connection: one request, one answer, then close.
func (ps *persona) routerWeb(c net.Conn) {
	defer func() { _ = c.Close() }()
	if err := c.SetDeadline(ps.now().Add(ps.lim.ReadTimeout)); err != nil {
		return
	}
	r, status := readRouterRequest(c, ps.lim.ReadBytes)
	if status < 0 {
		return
	}
	r.src = c.RemoteAddr().String()
	resp := routerError(status)
	if status == 0 {
		resp = ps.routerRespond(r)
	}
	_, _ = io.WriteString(c, ps.routerWrite(resp, r.method == "HEAD"))
}

// telnet asks for a login three times, refuses each, and hangs up.
func (ps *persona) telnet(c net.Conn) {
	defer func() { _ = c.Close() }()
	if err := c.SetDeadline(ps.now().Add(ps.lim.ReadTimeout)); err != nil {
		return
	}
	in := &lineReader{r: c, left: ps.lim.ReadBytes}
	_, _ = io.WriteString(c, "\r\n"+routerModel+"\r\n")
	for range routerTries {
		if _, err := io.WriteString(c, "login: "); err != nil {
			return
		}
		user, err := in.line()
		if err != nil {
			return
		}
		if _, err := io.WriteString(c, "Password: "); err != nil {
			return
		}
		pw, err := in.line()
		if err != nil {
			return
		}
		ps.m.auth["telnet"].Inc()
		ps.log.Warn().Str("event", "login").Str("method", "telnet").Str("src", escape([]byte(c.RemoteAddr().String()), maxField)).
			Str("user", escape(user, maxField)).Str("pw_hmac", ps.k.passwordMAC(pw)).Int("pw_len", len(pw)).Str("outcome", "refused").Send()
		time.Sleep(200 * time.Millisecond)
		if _, err := io.WriteString(c, "Login incorrect\r\n"); err != nil {
			return
		}
	}
}

// lineReader reads lines a byte at a time, drops telnet commands (IAC and
// the two bytes after it) and control bytes, keeps maxLine bytes of each
// line, and stops at the read limit.
type lineReader struct {
	r    io.Reader
	left int
}

func (l *lineReader) line() ([]byte, error) {
	var out []byte
	var b [1]byte
	skip := 0
	for {
		if l.left <= 0 {
			return nil, io.EOF
		}
		if _, err := io.ReadFull(l.r, b[:]); err != nil {
			return nil, err
		}
		l.left--
		c := b[0]
		switch {
		case skip > 0:
			skip--
		case c == 0xff:
			skip = 2
		case c == '\n':
			return out, nil
		case c < 0x20 || c == 0x7f:
		case len(out) < maxLine:
			out = append(out, c)
		}
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// The router persona: a small home router's web login that takes the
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

func (ps *persona) routerHTTP() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", routerServer)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, int64(ps.lim.ReadBytes))
		switch {
		case r.URL.Path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			if c, err := r.Cookie("sid"); err == nil && ps.session(c.Value) {
				http.Redirect(w, r, "/status", http.StatusSeeOther)
				return
			}
			_, _ = io.WriteString(w, routerLoginPage(false))
		case r.URL.Path == "/login" && r.Method == http.MethodPost:
			ps.routerLogin(w, r)
		case r.URL.Path == "/status" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			if c, err := r.Cookie("sid"); err != nil || !ps.session(c.Value) {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			_, _ = io.WriteString(w, ps.routerStatusPage())
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, routerNotFound)
		}
	})
}

func (ps *persona) routerLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		var tooBig *http.MaxBytesError
		w.Header().Set("Connection", "close")
		if errors.As(err, &tooBig) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	user, pw := r.PostForm.Get("username"), r.PostForm.Get("password")
	ps.m.auth["http-form"].Inc()
	ev := ps.log.Warn().Str("event", "login").Str("method", "http-form").Str("src", escape([]byte(r.RemoteAddr), maxField)).
		Str("user", escape([]byte(user), maxField)).Str("pw_hmac", ps.k.passwordMAC([]byte(pw))).Int("pw_len", len(pw))
	if !defaultPair(user, pw) {
		ev.Str("outcome", "refused").Send()
		_, _ = io.WriteString(w, routerLoginPage(true))
		return
	}
	id, err := ps.newSession()
	if err != nil {
		ev.Str("outcome", "error").Send()
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	ps.m.taken["default-login"].Inc()
	ev.Str("outcome", "bait_taken").Send()
	http.SetCookie(w, &http.Cookie{Name: "sid", Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/status", http.StatusSeeOther)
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

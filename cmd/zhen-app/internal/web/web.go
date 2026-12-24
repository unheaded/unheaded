// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package web holds the Zhen web UI's two pages and their static files, and
// the headers every response of the app carries.
//
// The pages show text that can come from a model or an `external` source.
// The viewer's renderer emits a fixed set of tags and its page checks them
// again; the chat page escapes what it shows. PageCSP is the layer under
// both. The files are constant and in the binary: nothing from a request is
// written into one.
package web

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"unheaded/pkg/httputil"
)

const (
	// PageCSP is the two pages' policy: no inline script, style or handler,
	// nothing loaded but this origin's own scripts and stylesheets, no
	// image, no font (the pages use the system's), no form target (the login
	// form is sent by script), no framing. It names no host.
	PageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; " +
		"connect-src 'self'; img-src 'none'; base-uri 'none'; " +
		"form-action 'none'; frame-ancestors 'none'"
	// ClosedCSP is every other response's (JSON, a stylesheet, a script, an
	// error): nothing is allowed if a browser is ever made to render it as a
	// document.
	ClosedCSP = "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

	// ChatPage and SourcePage are the pages Page serves. They live outside
	// static/, so they are only ever served with PageCSP.
	ChatPage   = "chat.html"
	SourcePage = "source-view.html"

	staticPrefix = "/static/"
)

//go:embed pages static
var files embed.FS

// contentTypes are set here and not guessed: the standard library asks the
// host's MIME tables, and with nosniff a script under another type does not
// run.
var contentTypes = map[string]string{
	".js":  "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8",
}

// Page serves one constant page with PageCSP.
func Page(name string) (http.Handler, error) {
	body, err := files.ReadFile("pages/" + name)
	if err != nil {
		return nil, fmt.Errorf("page %s: %w", name, err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", PageCSP)
		h.Set("Cache-Control", "no-cache")
		_, _ = w.Write(body) // a failed write means the client left
	}), nil
}

// Static serves the files under /static/, each under its exact name. Any
// other path is not found: no directory, no redirect, no index.
func Static() (http.Handler, error) {
	root, err := fs.Sub(files, "static")
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	err = fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			known[p] = true
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	serve := http.StripPrefix(staticPrefix, httputil.Files(http.FS(root)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutPrefix(r.URL.Path, staticPrefix)
		if !ok || !known[name] {
			httputil.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		ctype, ok := contentTypes[path.Ext(name)]
		if !ok {
			ctype = "text/plain; charset=utf-8"
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Cache-Control", "no-cache")
		serve.ServeHTTP(w, r)
	}), nil
}

// Closed gives every response of next the closed policy, nosniff,
// no-referrer and X-Frame-Options: DENY. A page sets its own policy over it.
func Closed(next http.Handler) http.Handler {
	h := httputil.SecurityHeaders(next, httputil.WithCSP(ClosedCSP))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// SecurityHeaders leaves a WebSocket upgrade alone. The app has no
		// WebSocket, so an Upgrade header is only a way round the headers.
		r.Header.Del("Upgrade")
		h.ServeHTTP(w, r)
	})
}

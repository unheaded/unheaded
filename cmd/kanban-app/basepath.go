// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The board behind a path (KANBAN_BASE_PATH, asks 2026-11-24 question 7).
//
// A reverse proxy may serve the board under a path and strip it before
// passing the request on (Traefik's StripPrefix). The server then sees the
// same requests as ever; only the page has to know, because the browser
// resolves its URLs. Every URL in static/ is relative, and the page carries
// one <base>: "/" for a browser that came straight here, the configured path
// for one whose proxy named it in X-Forwarded-Prefix. The header only chooses
// between those two, so its content never reaches the page.

const (
	basePathEnv        = "KANBAN_BASE_PATH"
	forwardedPrefixHdr = "X-Forwarded-Prefix"
	maxBasePath        = 128
	baseAnchor         = "<head>"
)

// basePathRE: segments of RFC 3986 unreserved characters. One may not begin
// with a dot, so "." and ".." cannot appear; nothing in the set needs escaping
// in an HTML attribute.
var basePathRE = regexp.MustCompile(`^(/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)+$`)

// validBasePath accepts "" (the board is at the root) or a path such as
// "/kanban": a leading slash, no trailing one.
func validBasePath(p string) error {
	if p == "" {
		return nil
	}
	if len(p) > maxBasePath || !basePathRE.MatchString(p) {
		return fmt.Errorf("%s: %q is not a path like /kanban (leading slash, no trailing slash, letters, digits, . _ ~ -, at most %d)", basePathEnv, p, maxBasePath)
	}
	return nil
}

// indexHandler serves static/index.html with its base at "/", and passes
// every other path to files.
func indexHandler(static fs.FS, basePath string, files http.Handler) (http.Handler, error) {
	if err := validBasePath(basePath); err != nil {
		return nil, err
	}
	src, err := fs.ReadFile(static, "index.html")
	if err != nil {
		return nil, fmt.Errorf("index.html: %w", err)
	}
	if bytes.Count(src, []byte(baseAnchor)) != 1 || bytes.Contains(src, []byte("<base ")) {
		return nil, errors.New("index.html: want one <head> and no <base>")
	}
	render := func(base string) []byte {
		return []byte(strings.Replace(string(src), baseAnchor, baseAnchor+"\n    <base href=\""+base+"/\">", 1))
	}
	atRoot, atPath := render(""), render(basePath)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			files.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body := atRoot
		if basePath != "" && slices.Contains(r.Header.Values(forwardedPrefixHdr), basePath) {
			body = atPath
		}
		w.Header().Add("Vary", forwardedPrefixHdr)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method == http.MethodGet {
			_, _ = w.Write(body) // the client hung up; nothing to do
		}
	}), nil
}

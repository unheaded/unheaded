// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
)

// fuzzApp is newApp for a fuzz target: one BFF in front of a protected
// route, built once.
func fuzzApp(f *testing.F) (http.Handler, string) {
	f.Helper()
	is := bfftest.NewIssuer(f, "unheaded", svc)
	is.AddUser(f, "stevie", "admin")
	b, err := bff.New(bff.Config{ServiceName: svc, IssuerURL: is.URL, Now: time.Now})
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(b.Close)
	mux := http.NewServeMux()
	mux.Handle("/auth/", b.Handler())
	mux.HandleFunc("/api/v1/thing", func(w http.ResponseWriter, r *http.Request) {
		if auth.IdentityFromContext(r.Context()) == nil {
			w.WriteHeader(http.StatusTeapot) // reached without an identity
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	chain, err := auth.NewServiceChain(auth.ServiceAuthConfig{Enabled: true, ServiceName: svc},
		auth.ServiceRoutes{OpenPaths: []string{"/auth"}, Authenticators: []auth.Authenticator{b.Authenticator()}})
	if err != nil {
		f.Fatal(err)
	}
	return chain(mux), b.CookieName()
}

// Kingdom audit 2026-12-02: the login front takes every browser's cookie,
// headers and login body. Whatever arrives: no panic, no 5xx other than the
// issuer being unreachable, the protected route never reached without an
// identity, and no session cookie without a login the issuer accepted (the
// fuzzer does not know the user's password).
func FuzzBFFHandler(f *testing.F) {
	h, cookie := fuzzApp(f)
	for _, s := range []struct{ method, path, cookie, ct, xrw, body string }{
		{"POST", "/auth/login", "", "application/json", bff.RequestedWithValue, `{"username":"stevie","password":"x"}`},
		{"GET", "/auth/me", "abc", "", "", ""},
		{"POST", "/auth/logout", strings.Repeat("A", 43), "", bff.RequestedWithValue, ""},
		{"GET", "/api/v1/thing", "\x00\xff", "", "", ""},
		{"POST", "/auth/login", "", "application/json; charset=utf-8", bff.RequestedWithValue, `{"username":"a","password":"b","x":1}`},
		{"POST", "/auth/login", "", "application/json", bff.RequestedWithValue, `{"username":"a","password":"b"} {}`},
		{"GET", "/auth/../api/v1/thing", "", "", "", ""},
	} {
		f.Add(s.method, s.path, s.cookie, s.ct, s.xrw, s.body)
	}
	f.Fuzz(func(t *testing.T, method, path, cval, ct, xrw, body string) {
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \r\n\t?#") || method == "" || strings.ContainsAny(method, " \r\n\t") {
			return // not a request line httptest can build
		}
		for _, r := range method { // an RFC 9110 token
			if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
				return
			}
		}
		if _, err := url.ParseRequestURI(path); err != nil {
			return // the server refuses it before any handler
		}
		req := httptest.NewRequest(method, "http://front"+path, strings.NewReader(body))
		if ct != "" && !strings.ContainsAny(ct, "\r\n") {
			req.Header.Set("Content-Type", ct)
		}
		if xrw != "" && !strings.ContainsAny(xrw, "\r\n") {
			req.Header.Set(bff.HeaderRequestedWith, xrw)
		}
		if cval != "" && !strings.ContainsAny(cval, "\r\n;") {
			req.Header.Set("Cookie", cookie+"="+cval)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		switch {
		case rec.Code == http.StatusTeapot:
			t.Fatalf("%s %s reached the protected route without an identity", method, path)
		case rec.Code >= 500 && rec.Code != http.StatusBadGateway && rec.Code != http.StatusServiceUnavailable:
			t.Fatalf("%s %s: %d", method, path, rec.Code)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == cookie && c.Value != "" && c.MaxAge >= 0 {
				t.Fatalf("%s %s set a session without a valid login", method, path)
			}
		}
	})
}

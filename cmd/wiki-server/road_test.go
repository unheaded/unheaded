// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http/httptest"
	"net/netip"
	"testing"

	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/bff/bfftest"
)

func TestRoad_WikiWithIssuer(t *testing.T) {
	is := bfftest.NewIssuer(t, "unheaded", "wiki-server")
	t.Setenv("AUTH_ISSUER_URL", is.URL)
	t.Setenv(envOpenReads, "true")
	f := authtest.New(t, "wiki-server")
	cfg := f.Config("wiki-server")
	cfg.AnonymousFrom = []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")}
	cfg.ClientCerts = authtest.NetworkAlone(t, "wiki-server") // the road decides, not a missing certificate
	ws := setupTestWiki(t)
	h, err := wrapAuth(ws, setupMux(ws), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/metrics", "/metrics/", "/wiki/", "/wiki/Home", "/wiki/Home?x", "/api/v1/search?q=x"} {
		for _, acc := range []string{"", "text/html"} {
			r := httptest.NewRequest("GET", p, nil)
			r.RemoteAddr = "172.17.0.1:1"
			r.Header.Set("Accept", acc)
			r.Header.Set("Via", "x")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code == 200 {
				t.Errorf("%s %q: 200", p, acc)
			}
		}
	}
}

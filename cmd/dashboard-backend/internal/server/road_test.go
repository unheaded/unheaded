// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/auth/authtest"
)

func TestRoad_DashboardBeforeTheChain(t *testing.T) {
	t.Setenv("AUTH_ANONYMOUS_FROM", "127.0.0.0/8,172.16.0.0/12")
	t.Setenv("HTTP_TRUSTED_PROXIES", "172.28.1.9")
	authtest.NetworkAlone(t, "dashboard-backend") // the road decides, not a missing certificate
	e := newBFFEnv(t, nil)
	for _, p := range []string{"/metrics", "/metrics/", "//metrics", "/%6detrics", "/x/../metrics", "/metrics;x", "/METRICS", "/metrics/x", "/api/v1/metrics", "/ws", "/ws/metrics", "/ws/logs", "/api/v1/services", "/static/../metrics", "/static/%2e%2e/metrics", "/logs/../api/v1/logs"} {
		for _, remote := range []string{"192.168.50.50:1", "172.28.1.1:1"} {
			for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions, http.MethodConnect} {
				r := httptest.NewRequest(m, "http://127.0.0.1/", nil)
				u, err := r.URL.Parse("http://127.0.0.1" + p)
				if err != nil {
					t.Fatal(err)
				}
				r.URL.Path, r.URL.RawPath = u.Path, u.RawPath
				if strings.HasPrefix(p, "//") || strings.Contains(p, "..") {
					r.URL.Path, r.URL.RawPath = p, ""
				}
				r.RemoteAddr = remote
				if strings.HasPrefix(remote, "172") {
					r.Header.Set("Cf-Ray", "1")
				}
				rec := httptest.NewRecorder()
				e.h.ServeHTTP(rec, r)
				if rec.Code == 200 {
					t.Errorf("%s %s from %s: 200 %.80q", m, p, remote, rec.Body.String())
				}
			}
		}
	}
}

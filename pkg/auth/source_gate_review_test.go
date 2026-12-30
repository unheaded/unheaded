// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics"
)

func gateCode(h http.Handler, r *http.Request) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

var gateOK = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})

// A declared proxy that dropped the header it wrote (named in Connection) shows
// its own certificate, not its client's (ADR-168 D10), also where no network is
// named.
func TestProgramReads_ADeclaredProxysOwnCertificate(t *testing.T) {
	f := authtest.New(t, "svc", "caller")
	c := authtest.NewClientCerts(t, "svc", "true")
	cfg := f.Config("svc", "caller")
	cfg.ClientCerts = c.Rule
	var err error
	if cfg.Proxies, err = httputil.ParseTrustedProxies("172.28.1.4"); err != nil {
		t.Fatal(err)
	}
	h, err := auth.NewServiceHandler(gateOK, cfg, auth.ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	for peer, want := range map[string]int{"172.28.1.4:1": 401, "172.28.1.5:1": 200} {
		r := httptest.NewRequest("GET", "/metrics", nil)
		r.RemoteAddr, r.TLS = peer, c.Allowed
		if got := gateCode(h, r); got != want {
			t.Errorf("/metrics from %s: %d, want %d", peer, got, want)
		}
	}
}

// SetupMiddleware cannot exit: a list it cannot read opens /metrics to nobody.
func TestSetupMiddleware_AMistypedNetworkOpensNothing(t *testing.T) {
	f := authtest.New(t, "svc", "caller")
	f.Config("svc", "caller")
	t.Setenv("UNHEADED_TLS_ENABLED", "")
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("AUTH_ANONYMOUS_FROM", "127.0.0.0/8,,")
	h := auth.WrapHandler(gateOK, auth.SetupMiddleware(auth.LoadServiceAuthConfig("svc")))
	for path, want := range map[string]int{"/metrics": 401, "/health": 200, "/ready": 200} {
		for _, peer := range []string{"203.0.113.9:1", "127.0.0.1:1"} {
			r := httptest.NewRequest("GET", path, nil)
			r.RemoteAddr = peer
			if got := gateCode(h, r); got != want {
				t.Errorf("%s from %s: %d, want %d", path, peer, got, want)
			}
		}
	}
	if _, err := auth.ProgramReadsConfig("svc"); err == nil {
		t.Error("ProgramReadsConfig took it")
	}
}

// Seven programs have the chain and no httputil.Instrument: the chain counts.
func TestChainsCountUnknownProxies(t *testing.T) {
	f := authtest.New(t, "svc", "caller")
	for name, wrap := range map[string]func(auth.ServiceAuthConfig) (http.Handler, error){
		"count_chain": func(c auth.ServiceAuthConfig) (http.Handler, error) {
			return auth.NewServiceHandler(gateOK, c, auth.ServiceRoutes{OpenReads: []string{"/open"}})
		},
		"count_setup": func(c auth.ServiceAuthConfig) (http.Handler, error) {
			return auth.WrapHandler(gateOK, auth.SetupMiddleware(c)), nil
		},
	} {
		cfg := f.Config("svc", "caller")
		cfg.ServiceName = name
		h, err := wrap(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/metrics", "/open", "/health"} {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("CF-Connecting-IP", "203.0.113.9")
			gateCode(h, r)
		}
		gateCode(h, httptest.NewRequest("GET", "/metrics", nil))
		var b strings.Builder
		if err := metrics.DefaultRegistry.Gather(&b); err != nil {
			t.Fatal(err)
		}
		if want := `unheaded_http_unknown_proxy_requests_total{service="` + name + `"} 3`; !strings.Contains(b.String(), want+"\n") {
			t.Errorf("no %s", want)
		}
	}
}

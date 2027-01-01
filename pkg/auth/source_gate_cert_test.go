// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth_test

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics"
	pqtls "unheaded/pkg/tls"
)

// session is an operator's session, as pkg/bff's authenticator gives one.
type session struct{}

func (session) Authenticate(_ context.Context, r *http.Request) (*auth.Identity, error) {
	if c, err := r.Cookie("s"); err == nil && c.Value == "operator" {
		return &auth.Identity{Subject: "a-person", Roles: []string{auth.RoleOperator}}, nil
	}
	return nil, auth.ErrUnauthenticated
}

func gateOpened(service, by string) float64 {
	name, labels := "unheaded_auth_source_gate_opened_total", map[string]string{"service": service, "by": by}
	var b strings.Builder
	if err := metrics.DefaultRegistry.Gather(&b); err != nil {
		return -1
	}
next:
	for _, line := range strings.Split(b.String(), "\n") {
		if !strings.HasPrefix(line, name+"{") {
			continue
		}
		for k, v := range labels {
			if !strings.Contains(line, k+`="`+v+`"`) {
				continue next
			}
		}
		f, err := strconv.ParseFloat(line[strings.LastIndexByte(line, ' ')+1:], 64)
		if err != nil {
			return -1
		}
		return f
	}
	return 0
}

// ADR-168 D5, D8, D10: what opens a source-gated route, in each mode.
func TestSourceGate_ACertAndANetwork(t *testing.T) {
	const inside, outside, proxy = "172.28.6.9:40000", "192.168.50.50:1", "172.28.1.4:40000"
	allowed := func(c *authtest.ClientCerts) *tls.ConnectionState { return c.Allowed }
	unnamed := func(c *authtest.ClientCerts) *tls.ConnectionState { return c.Unnamed }
	foreign := func(c *authtest.ClientCerts) *tls.ConnectionState { return c.Foreign }
	nothing := func(*authtest.ClientCerts) *tls.ConnectionState { return &tls.ConnectionState{} }
	fwd := func(name, v string) http.Header { return http.Header{name: {v}} }
	for _, c := range []struct {
		name    string
		remote  string
		cert    func(*authtest.ClientCerts) *tls.ConnectionState
		hdr     http.Header
		require int
		ask     int // and false
	}{
		{"an allowed cert from inside", inside, allowed, nil, 200, 200},
		{"an allowed cert from outside", outside, allowed, nil, 401, 401},
		{"no cert, inside", inside, nothing, nil, 401, 200},
		{"no TLS, inside", inside, nil, nil, 401, 200},
		{"a cert whose name is not allowed", inside, unnamed, nil, 401, 200},
		{"a cert of another CA", inside, foreign, nil, 401, 200},
		{"a cert and an undeclared proxy's header", inside, allowed, fwd("X-Forwarded-For", "172.28.6.9"), 401, 401},
		{"a declared proxy's own cert, its client inside", proxy, allowed, fwd("X-Forwarded-For", "172.28.6.9"), 401, 200},
		{"a declared proxy's own cert, its client outside", proxy, allowed, fwd("X-Forwarded-For", "203.0.113.9"), 401, 401},
		{"a declared proxy's own cert, a tunnel in front of it", proxy, allowed, fwd("X-Forwarded-For", "203.0.113.9, 172.28.6.9"), 401, 401},
		{"a declared proxy's own cert, no client named", proxy, allowed, nil, 401, 401},
		{"X-Client-Cert stands for nothing", inside, nothing, fwd("X-Client-Cert", "prober"), 401, 200},
		{"X-SSL-Client-Verify stands for nothing", inside, nothing, fwd("X-Ssl-Client-Verify", "SUCCESS"), 401, 200},
		{"X-Forwarded-Client-Cert stands for nothing", inside, nothing, fwd("X-Forwarded-Client-Cert", "By=x;Subject=prober"), 401, 401},
		{"... from a declared proxy", proxy, nothing, http.Header{"X-Forwarded-For": {"172.28.6.9"}, "X-Client-Cert": {"prober"}, "X-Ssl-Client-Verify": {"SUCCESS"}}, 401, 200},
	} {
		for _, mode := range []string{"", "true", "ask", "false"} {
			t.Run(c.name+", mode "+mode, func(t *testing.T) {
				certs := authtest.NewClientCerts(t, "gate-test", mode)
				t.Setenv("AUTH_ENABLED", "true")
				t.Setenv("AUTH_ANONYMOUS_FROM", "172.28.0.0/16")
				t.Setenv(httputil.EnvTrustedProxies, "172.28.1.4/32")
				cfg := auth.LoadServiceAuthConfig("gate-test")
				h, err := auth.NewServiceHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), cfg, auth.ServiceRoutes{
					OpenReads: []string{"/"}, SourceGated: []string{"/api", "/metrics"}, AnonymousFrom: cfg.AnonymousFrom,
					Authenticators: []auth.Authenticator{session{}},
				})
				if err != nil {
					t.Fatal(err)
				}
				want, by := c.require, "cert"
				if mode == "ask" || mode == "false" {
					want, by = c.ask, "network"
				}
				before := gateOpened("gate-test", by)
				for _, path := range []string{"/api/v1/tasks", "/metrics"} {
					for _, signedIn := range []bool{false, true} {
						r := httptest.NewRequest(http.MethodGet, path, nil)
						r.RemoteAddr = c.remote
						if c.hdr != nil {
							r.Header = c.hdr.Clone()
						}
						if c.cert != nil {
							r.TLS = c.cert(certs)
						}
						want := want
						if signedIn {
							r.AddCookie(&http.Cookie{Name: "s", Value: "operator"})
							want = http.StatusOK
						}
						w := httptest.NewRecorder()
						h.ServeHTTP(w, r)
						if w.Code != want {
							t.Errorf("%s, signed in %v: %d, want %d", path, signedIn, w.Code, want)
						}
					}
				}
				opened := 0.0
				if want == http.StatusOK {
					opened = 4
				}
				if got := gateOpened("gate-test", by) - before; got != opened {
					t.Errorf("opened by %s: %v counted, want %v", by, got, opened)
				}
			})
		}
	}
}

// With certificates required, a cert alone from anywhere is not enough either:
// AUTH_ANONYMOUS_FROM has to name a network (Q11).
func TestSourceGate_NoNetworkNamed(t *testing.T) {
	for mode, want := range map[string]int{"": 401, "ask": 200} {
		certs := authtest.NewClientCerts(t, "gate-test", mode)
		t.Setenv("AUTH_ENABLED", "true")
		t.Setenv("AUTH_ANONYMOUS_FROM", "")
		h, err := auth.NewServiceHandler(http.NotFoundHandler(), auth.LoadServiceAuthConfig("gate-test"),
			auth.ServiceRoutes{SourceGated: []string{"/metrics"}, Authenticators: []auth.Authenticator{session{}}})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		r.TLS = certs.Allowed
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); (w.Code == 401) != (want == 401) {
			t.Errorf("mode %q: %d", mode, w.Code)
		}
	}
}

// A bad setting stops a service that has a source gate, by the key's name; a
// configuration nobody filled in opens nothing.
func TestSourceGate_BadSettingsAndNone(t *testing.T) {
	gated := auth.ServiceRoutes{SourceGated: []string{"/metrics"}, Authenticators: []auth.Authenticator{session{}}}
	for k, v := range map[string]string{pqtls.EnvMTLS: "asks", pqtls.EnvClientNames: "*", pqtls.EnvCACert: "/nonexistent/ca.pem"} {
		t.Run(k, func(t *testing.T) {
			authtest.NewClientCerts(t, "gate-test", "")
			t.Setenv("AUTH_ENABLED", "true")
			t.Setenv(k, v)
			if _, err := auth.NewServiceChain(auth.LoadServiceAuthConfig("gate-test"), gated); err == nil || !strings.Contains(err.Error(), k) {
				t.Errorf("%v, want an error naming %s", err, k)
			}
		})
	}
	routes := gated
	routes.AnonymousFrom = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")} // httptest's address
	if !routes.GatesRequest(httptest.NewRequest(http.MethodGet, "/metrics", nil)) {
		t.Error("a gate without a rule for certificates opened to a network alone")
	}
}

// /metrics of a service without a source gate, and what else it leaves open to
// programs, on both ways a service puts auth in front (review of Phase 3 and 4,
// F6): never through a proxy nobody declared; with a certificate where the
// listener is TLS and requires one; by the network alone where it is not.
func TestProgramReads(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	chain := func(t *testing.T, cfg auth.ServiceAuthConfig) http.Handler {
		h, err := auth.NewServiceHandler(ok, cfg, auth.ServiceRoutes{OpenReads: []string{"/api/v1/state"}, ProgramReads: []string{"/api/v1/state"}})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	middleware := func(_ *testing.T, cfg auth.ServiceAuthConfig) http.Handler {
		return auth.SkipProgramReads(cfg, auth.SetupMiddleware(cfg), "/api/v1/state")(ok)
	}
	const lan, proxy = "192.168.50.50:1", "172.28.1.4:40000"
	nobody := func(*authtest.ClientCerts) *tls.ConnectionState { return &tls.ConnectionState{} }
	allowed := func(c *authtest.ClientCerts) *tls.ConnectionState { return c.Allowed }
	unnamed := func(c *authtest.ClientCerts) *tls.ConnectionState { return c.Unnamed }
	for _, c := range []struct {
		name     string
		mode     string
		networks string
		remote   string
		cert     func(*authtest.ClientCerts) *tls.ConnectionState
		xff      string
		want     int
	}{
		{"no TLS, direct", "", "", lan, nil, "", 200},
		{"no TLS, an undeclared proxy", "", "", lan, nil, "203.0.113.9", 401},
		{"no TLS, an undeclared proxy, mode false", "false", "", lan, nil, "203.0.113.9", 401},
		{"no TLS, outside the networks", "", "172.28.0.0/16", lan, nil, "", 401},
		{"no TLS, a declared proxy", "", "", proxy, nil, "203.0.113.9", 200},
		{"TLS, an allowed cert, no networks named", "", "", lan, allowed, "", 200},
		{"TLS, an allowed cert, outside the networks", "", "172.28.0.0/16", lan, allowed, "", 401},
		{"TLS, no cert", "", "", lan, nobody, "", 401},
		{"TLS, no cert, mode ask", "ask", "", lan, nobody, "", 200},
		{"TLS, no cert, mode false", "false", "", lan, nobody, "", 200},
		{"TLS, a name that is not allowed", "", "", lan, unnamed, "", 401},
		{"TLS, an allowed cert, an undeclared proxy", "", "", lan, allowed, "203.0.113.9", 401},
		{"TLS, a declared proxy's own cert", "", "", proxy, allowed, "203.0.113.9", 401},
	} {
		for way, build := range map[string]func(*testing.T, auth.ServiceAuthConfig) http.Handler{"chain": chain, "middleware": middleware} {
			t.Run(c.name+", "+way, func(t *testing.T) {
				certs := authtest.NewClientCerts(t, "reads-test", c.mode)
				f := authtest.New(t, "reads-test", "caller")
				t.Setenv("AUTH_ENABLED", "true")
				t.Setenv("AUTH_TRUST_DIR", f.Trust)
				t.Setenv("AUTH_ALLOW_CALLERS", "caller")
				t.Setenv("AUTH_ANONYMOUS_FROM", c.networks)
				t.Setenv(httputil.EnvTrustedProxies, "172.28.1.4/32")
				h := build(t, auth.LoadServiceAuthConfig("reads-test"))
				ask := func(path, authz string) int {
					r := httptest.NewRequest(http.MethodGet, path, nil)
					r.RemoteAddr = c.remote
					if c.xff != "" {
						r.Header.Set("X-Forwarded-For", c.xff)
					}
					if c.cert != nil {
						r.TLS = c.cert(certs)
					}
					if authz != "" {
						r.Header.Set("Authorization", authz)
					}
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					return w.Code
				}
				for _, p := range []string{"/metrics", "/api/v1/state"} {
					if got := ask(p, ""); got != c.want {
						t.Errorf("GET %s: %d, want %d", p, got, c.want)
					}
					if got := ask(p, f.Bearer("caller", "reads-test")); got != 200 {
						t.Errorf("GET %s with a token: %d, want 200", p, got)
					}
				}
				for _, p := range []string{"/health", "/ready"} {
					if got := ask(p, ""); got != 200 {
						t.Errorf("GET %s: %d, want 200", p, got)
					}
				}
				if got := ask("/api/v1/other", ""); got != 401 {
					t.Errorf("another path: %d, want 401", got)
				}
			})
		}
	}
}

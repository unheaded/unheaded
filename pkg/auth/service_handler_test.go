// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package auth

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/httputil"
	pqtls "unheaded/pkg/tls"
)

// serviceHandlerFixture: keys for "svc" (the service), "caller" (trusted and
// allowlisted) and "other" (trusted, not allowlisted).
func serviceHandlerFixture(t *testing.T) (cfg ServiceAuthConfig, bearer func(name string) string) {
	t.Helper()
	keys, trust := t.TempDir(), t.TempDir()
	for _, n := range []string{"svc", "caller", "other"} {
		if _, err := GenerateKeyPair(keys, n); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(keys, n+".pub"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(trust, n+".pub"), b, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	cfg = ServiceAuthConfig{Enabled: true, ServiceName: "svc", TrustDir: trust,
		KeyFile: filepath.Join(keys, "svc.key"), AllowCallers: []string{"caller"}}
	bearer = func(name string) string {
		m, err := LoadServiceTokenMinter(name, filepath.Join(keys, name+".key"))
		if err != nil {
			t.Fatal(err)
		}
		h, err := m.AuthorizationHeader("svc")
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	return cfg, bearer
}

func doReq(h http.Handler, method, target, authz string) int {
	r := httptest.NewRequest(method, target, nil)
	if authz != "" {
		r.Header.Set("Authorization", authz)
	}
	return codeOf(h, r)
}

func TestNewServiceHandler_Off(t *testing.T) {
	h, err := NewServiceHandler(okHandler(), ServiceAuthConfig{ServiceName: "svc"}, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	if c := doReq(h, http.MethodPost, "/api/v1/x", ""); c != http.StatusOK {
		t.Errorf("auth off: %d, want 200", c)
	}
}

func TestNewServiceHandler_RefusesBadConfig(t *testing.T) {
	_, err := NewServiceHandler(okHandler(), ServiceAuthConfig{Enabled: true, ServiceName: "svc"}, ServiceRoutes{})
	if err == nil {
		t.Fatal("auth on with no credentials: no error, want one so the service refuses to start")
	}
}

func TestNewServiceHandler_WritesAndReads(t *testing.T) {
	cfg, bearer := serviceHandlerFixture(t)
	h, err := NewServiceHandler(okHandler(), cfg, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/health", "/ready", "/metrics"} {
		if c := doReq(h, http.MethodGet, p, ""); c != http.StatusOK {
			t.Errorf("GET %s anonymous: %d, want 200", p, c)
		}
	}
	cases := []struct {
		method, path, authz string
		want                int
	}{
		{http.MethodPost, "/api/v1/x", "", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/x", "", http.StatusUnauthorized},
		{http.MethodPost, "/api/v1/x", bearer("caller"), http.StatusOK},
		{http.MethodGet, "/api/v1/x", bearer("caller"), http.StatusOK},
		{http.MethodPost, "/api/v1/x", bearer("other"), http.StatusForbidden},
		// A write outside /api/v1/ still needs authentication and a write role.
		{http.MethodPost, "/timeline", bearer("caller"), http.StatusOK},
		{http.MethodDelete, "/timeline", "", http.StatusUnauthorized},
	}
	for _, c := range cases {
		if got := doReq(h, c.method, c.path, c.authz); got != c.want {
			t.Errorf("%s %s (authz=%t): %d, want %d", c.method, c.path, c.authz != "", got, c.want)
		}
	}
}

// ServicePolicies is what the chain enforces, for a caller judged a second
// time under another name: the defaults or the override, and the closing
// rule after either.
func TestServicePolicies(t *testing.T) {
	judge := func(cfg RBACConfig, method, path string, roles ...string) int {
		t.Helper()
		h := Middleware(fixedIdentity{&Identity{Subject: "dev", Roles: roles}})(RBACMiddleware(cfg)(okHandler()))
		return doReq(h, method, path, "")
	}
	def := ServicePolicies("svc", nil)
	if def.ServiceName != "svc" {
		t.Errorf("service name %q", def.ServiceName)
	}
	for _, c := range []struct {
		method, path, role string
		want               int
	}{
		{http.MethodGet, "/api/v1/x", RoleViewer, http.StatusOK},
		{http.MethodPost, "/api/v1/x", RoleViewer, http.StatusForbidden},
		{http.MethodPost, "/api/v1/x", RoleOperator, http.StatusOK},
		{http.MethodGet, "/api/v1/x", RoleGuest, http.StatusForbidden},
		// The closing rule: a write no policy names.
		{http.MethodPost, "/timeline", RoleObserver, http.StatusForbidden},
		{http.MethodDelete, "/timeline", RoleAdmin, http.StatusOK},
		{http.MethodGet, "/api/v1/admin/x", RoleOperator, http.StatusForbidden},
	} {
		if got := judge(def, c.method, c.path, c.role); got != c.want {
			t.Errorf("default: %s %s as %s: %d, want %d", c.method, c.path, c.role, got, c.want)
		}
	}
	// An override replaces the defaults and still gets the closing rule.
	own := ServicePolicies("svc", &RBACConfig{ServiceName: "own", Policies: []EndpointPolicy{{PathPrefix: "/api/v1/", RequiredRoles: []string{RoleAdmin}}}})
	if got := judge(own, http.MethodGet, "/api/v1/x", RoleOperator); got != http.StatusForbidden {
		t.Errorf("override: GET /api/v1/x as operator: %d, want 403", got)
	}
	if got := judge(own, http.MethodPost, "/elsewhere", RoleViewer); got != http.StatusForbidden {
		t.Errorf("override: the closing rule is missing: POST /elsewhere as viewer: %d", got)
	}
	if got := judge(own, http.MethodGet, "/elsewhere", RoleViewer); got != http.StatusOK {
		t.Errorf("override: GET /elsewhere as viewer: %d, want 200 (no default policy in it)", got)
	}
	if n := len(DefaultServicePolicies("svc").Policies); len(def.Policies) != n+1 {
		t.Errorf("default: %d policies, want the %d defaults and the closing rule", len(def.Policies), n)
	}
	// The caller's own list is not written into, spare room or not.
	mine := make([]EndpointPolicy, 1, 4)
	mine[0] = EndpointPolicy{PathPrefix: "/api/v1/", RequiredRoles: []string{RoleAdmin}}
	_ = ServicePolicies("svc", &RBACConfig{Policies: mine})
	if spare := mine[:2][1]; spare.PathPrefix != "" {
		t.Errorf("the closing rule was appended into the caller's slice: %+v", spare)
	}
}

// A service that keeps a trail of its own decisions hands the chain its
// audit function: the chain's decisions land there and nowhere else.
func TestNewServiceChain_UsesTheAuditItIsGiven(t *testing.T) {
	cfg, bearer := serviceHandlerFixture(t)
	cfg.AuditLog = filepath.Join(t.TempDir(), "never-opened", "audit.log") // a path NewServiceAudit could not open
	var got []AuditEvent
	h, err := NewServiceHandler(okHandler(), cfg, ServiceRoutes{Audit: func(e AuditEvent) { got = append(got, e) }})
	if err != nil {
		t.Fatalf("with an audit function given, the chain still opened its own: %v", err)
	}
	if c := doReq(h, http.MethodPost, "/api/v1/x", bearer("caller")); c != http.StatusOK {
		t.Fatalf("an allowed call: %d", c)
	}
	if c := doReq(h, http.MethodPost, "/api/v1/x", bearer("other")); c != http.StatusForbidden {
		t.Fatalf("a caller not on the list: %d", c)
	}
	var kinds []string
	for _, e := range got {
		kinds = append(kinds, e.EventType+":"+e.Result+":"+e.Subject)
	}
	joined := strings.Join(kinds, " ")
	for _, want := range []string{AuditAuthenticated + ":allowed:caller", AuditRBACAllowed + ":allowed:caller"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the given audit function did not get %q; it got: %s", want, joined)
		}
	}
	if !strings.Contains(joined, ":denied:") {
		t.Errorf("the refusal of a caller not on the list did not reach the given audit function: %s", joined)
	}
	// Without one, the unusable path is an error as before.
	if _, err := NewServiceHandler(okHandler(), cfg, ServiceRoutes{}); err == nil {
		t.Fatal("an audit log that cannot be opened was accepted")
	}
}

// fixedIdentity is an Authenticator that answers one identity.
type fixedIdentity struct{ id *Identity }

func (f fixedIdentity) Authenticate(context.Context, *http.Request) (*Identity, error) {
	return f.id, nil
}

// An observer (read-only) identity may read but not write, also outside
// /api/v1/, where DefaultServicePolicies has no write rule of its own.
func TestNewServiceHandler_ObserverCannotWriteAnywhere(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apikeys.jsonl")
	store, err := NewFileAPIKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := store.Create(t.Context(), "watcher", RoleObserver, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewServiceHandler(okHandler(), ServiceAuthConfig{Enabled: true, ServiceName: "svc", APIKeyStore: "file:" + path}, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	try := func(method, p string) int {
		r := httptest.NewRequest(method, p, nil)
		r.Header.Set("X-API-Key", key)
		return codeOf(h, r)
	}
	if c := try(http.MethodGet, "/timeline"); c != http.StatusOK {
		t.Errorf("observer GET /timeline: %d, want 200", c)
	}
	if c := try(http.MethodPost, "/timeline"); c != http.StatusForbidden {
		t.Errorf("observer POST /timeline: %d, want 403", c)
	}
	if c := try(http.MethodPost, "/api/v1/x"); c != http.StatusForbidden {
		t.Errorf("observer POST /api/v1/x: %d, want 403", c)
	}
}

func TestNewServiceHandler_OpenReadsAndPaths(t *testing.T) {
	cfg, _ := serviceHandlerFixture(t)
	h, err := NewServiceHandler(okHandler(), cfg, ServiceRoutes{
		OpenReads: []string{"/api/v1/tasks"},
		OpenPaths: []string{"/events"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/v1/tasks", http.StatusOK},
		{http.MethodHead, "/api/v1/tasks/1", http.StatusOK},
		{http.MethodPost, "/api/v1/tasks", http.StatusUnauthorized},
		{http.MethodPut, "/api/v1/tasks/1", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/tasksx", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/tasks/../admin", http.StatusUnauthorized},
		{http.MethodPost, "/events", http.StatusOK},
		{http.MethodGet, "/api/v1/other", http.StatusUnauthorized},
	}
	for _, c := range cases {
		if got := doReq(h, c.method, c.path, ""); got != c.want {
			t.Errorf("%s %s anonymous: %d, want %d", c.method, c.path, got, c.want)
		}
	}
}

func TestNewServiceHandler_AllReadsOpen(t *testing.T) {
	cfg, _ := serviceHandlerFixture(t)
	h, err := NewServiceHandler(okHandler(), cfg, ServiceRoutes{OpenReads: []string{"/"}})
	if err != nil {
		t.Fatal(err)
	}
	if c := doReq(h, http.MethodGet, "/wiki/Home", ""); c != http.StatusOK {
		t.Errorf("GET anonymous with every read open: %d, want 200", c)
	}
	if c := doReq(h, http.MethodPost, "/wiki/Home", ""); c != http.StatusUnauthorized {
		t.Errorf("POST anonymous with every read open: %d, want 401", c)
	}
}

// RBAC replaces the defaults: here a service token may use /api/v1/deploy,
// which DefaultServicePolicies keeps for admin and operator.
func TestNewServiceHandler_CustomPolicies(t *testing.T) {
	cfg, bearer := serviceHandlerFixture(t)
	def, err := NewServiceHandler(okHandler(), cfg, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	if c := doReq(def, http.MethodPost, "/api/v1/deploy", bearer("caller")); c != http.StatusForbidden {
		t.Fatalf("default policies, service token on /api/v1/deploy: %d, want 403", c)
	}
	rbac := DefaultServicePolicies("svc")
	rbac.Policies = append([]EndpointPolicy{{PathPrefix: "/api/v1/deploy", RequiredRoles: []string{RoleAdmin, RoleOperator, RoleService}}}, rbac.Policies...)
	h, err := NewServiceHandler(okHandler(), cfg, ServiceRoutes{RBAC: &rbac})
	if err != nil {
		t.Fatal(err)
	}
	if c := doReq(h, http.MethodPost, "/api/v1/deploy", bearer("caller")); c != http.StatusOK {
		t.Errorf("custom policies, service token on /api/v1/deploy: %d, want 200", c)
	}
}

// L13: a method the policies do not name is judged as a write, so a
// read-only identity cannot use one to reach a handler that does not check
// its method.
func TestNewServiceHandler_UnknownMethodIsAWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.jsonl")
	store, err := NewFileAPIKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	observer, _, err := store.Create(t.Context(), "watcher", RoleObserver, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	operator, _, err := store.Create(t.Context(), "hand", RoleOperator, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewServiceHandler(okHandler(), ServiceAuthConfig{Enabled: true, ServiceName: "svc", APIKeyStore: "file:" + path}, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, target, key string) int {
		req := httptest.NewRequest(method, target, nil)
		req.Header.Set("X-API-Key", key)
		return codeOf(h, req)
	}
	for _, target := range []string{"/timeline", "/api/v1/timeline"} {
		for _, method := range []string{"PROPFIND", "MERGE", "post", "CONNECT"} {
			if got := do(method, target, observer); got != http.StatusForbidden {
				t.Errorf("observer %s %s = %d, want 403", method, target, got)
			}
			if got := do(method, target, operator); got != http.StatusOK {
				t.Errorf("operator %s %s = %d, want 200", method, target, got)
			}
		}
		if got := do(http.MethodGet, target, observer); got != http.StatusOK {
			t.Errorf("observer GET %s = %d, want 200", target, got)
		}
	}
}

// goodBearer accepts exactly "Authorization: Bearer good" as an observer.
type goodBearer struct{}

func (goodBearer) Authenticate(_ context.Context, r *http.Request) (*Identity, error) {
	if r.Header.Get("Authorization") == "Bearer good" {
		return &Identity{Subject: "tester", Roles: []string{RoleObserver}}, nil
	}
	return nil, ErrUnauthenticated
}

// S-WEST-GROUND Phase 3 (ADR-147 decision 16): routes named in SourceGated are
// open only to clients in AnonymousFrom; anyone else needs
// a credential. Empty AnonymousFrom changes nothing. That is the rule where
// client certificates are not required (ADR-168 D8);
// TestSourceGate_ACertAndANetwork has the one where they are.
func TestSourceGatedOpenRoutes(t *testing.T) {
	t.Setenv(pqtls.EnvMTLS, "false")
	certs, err := pqtls.ClientCertsFromEnv("svc")
	if err != nil {
		t.Fatal(err)
	}
	inside := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12")}
	cases := []struct {
		name      string
		anonymous []netip.Prefix
		gated     []string
		openReads []string
		target    string
		remote    string
		authz     string
		xff       string
		want      int
	}{
		{"unset: /metrics stays open to the LAN", nil, []string{"/metrics"}, nil, "/metrics", "192.168.50.50:1234", "", "", http.StatusOK},
		{"a bridge address reads /metrics", inside, []string{"/metrics"}, nil, "/metrics", "172.28.1.9:40000", "", "", http.StatusOK},
		{"the LAN needs a credential for /metrics", inside, []string{"/metrics"}, nil, "/metrics", "192.168.50.50:1234", "", "", http.StatusUnauthorized},
		{"the LAN with a credential reads /metrics", inside, []string{"/metrics"}, nil, "/metrics", "192.168.50.50:1234", "Bearer good", "", http.StatusOK},
		{"a wrong credential from the LAN", inside, []string{"/metrics"}, nil, "/metrics", "192.168.50.50:1234", "Bearer bad", "", http.StatusUnauthorized},
		{"/health is not gated", inside, []string{"/metrics"}, nil, "/health", "192.168.50.50:1234", "", "", http.StatusOK},
		{"the LAN needs a credential for the task list", inside, []string{"/api"}, []string{"/"}, "/api/v1/tasks", "192.168.50.50:1234", "", "", http.StatusUnauthorized},
		{"the page loads so a person can log in", inside, []string{"/api"}, []string{"/"}, "/", "192.168.50.50:1234", "", "", http.StatusOK},
		{"loopback reads the task list", inside, []string{"/api"}, []string{"/"}, "/api/v1/tasks", "127.0.0.1:5555", "", "", http.StatusOK},
		{"a mapped IPv4 address is unwrapped", inside, []string{"/metrics"}, nil, "/metrics", "[::ffff:172.28.1.9]:40000", "", "", http.StatusOK},
		{"an address that does not parse is outside", inside, []string{"/metrics"}, nil, "/metrics", "not-an-address", "", "", http.StatusUnauthorized},
		{"X-Forwarded-For from a peer nobody declared is never read", inside, []string{"/metrics"}, nil, "/metrics", "192.168.50.50:1234", "", "127.0.0.1", http.StatusUnauthorized},
		{"a path below a gated prefix is gated", inside, []string{"/api"}, []string{"/"}, "/api", "192.168.50.50:1234", "", "", http.StatusUnauthorized},
		{"a prefix match is per segment", inside, []string{"/api"}, []string{"/"}, "/apix", "192.168.50.50:1234", "", "", http.StatusOK},
		{"a dot segment never opens a gated path", inside, []string{"/metrics"}, nil, "/x/../metrics", "192.168.50.50:1234", "", "", http.StatusUnauthorized},
		{"a trailing slash is still gated", inside, []string{"/metrics"}, nil, "/metrics/", "192.168.50.50:1234", "", "", http.StatusUnauthorized},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := ServiceAuthConfig{Enabled: true, ServiceName: "svc", ClientCerts: certs}
			h, err := NewServiceHandler(okHandler(), cfg, ServiceRoutes{
				OpenReads:      c.openReads,
				AnonymousFrom:  c.anonymous,
				SourceGated:    c.gated,
				Authenticators: []Authenticator{goodBearer{}},
			})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, c.target, nil)
			r.RemoteAddr = c.remote
			if c.authz != "" {
				r.Header.Set("Authorization", c.authz)
			}
			if c.xff != "" {
				r.Header.Set("X-Forwarded-For", c.xff)
			}
			if got := codeOf(h, r); got != c.want {
				t.Errorf("GET %s from %s: %d, want %d", c.target, c.remote, got, c.want)
			}
		})
	}
}

// The request of 2026-12-25 and its neighbours (ADR-168 D4, D5): a tunnel
// client on the host reached a service from the Docker gateway, inside the
// networks, and every visitor of it counted as local.
func TestSourceGate_UnknownProxyIsOutside(t *testing.T) {
	const gw = "172.28.1.1:40000"
	inside := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12")}
	for _, c := range []struct {
		name      string
		trusted   string
		header    string
		anonymous []netip.Prefix
		remote    string
		hdr       [][2]string
		authz     string
		want      int
	}{
		{"a tunnel client at the gateway", "", "", inside, gw, [][2]string{{"CF-Connecting-IP", "203.0.113.9"}}, "", http.StatusUnauthorized},
		{"... at loopback", "", "", inside, "127.0.0.1:40000", [][2]string{{"X-Forwarded-For", "203.0.113.9"}}, "", http.StatusUnauthorized},
		{"... whose visitor claims to be local", "", "", inside, gw, [][2]string{{"X-Forwarded-For", "127.0.0.1"}}, "", http.StatusUnauthorized},
		{"... with an empty value", "", "", inside, gw, [][2]string{{"X-Forwarded-For", ""}}, "", http.StatusUnauthorized},
		{"... where no networks are named", "", "", nil, gw, [][2]string{{"CF-Connecting-IP", "203.0.113.9"}}, "", http.StatusUnauthorized},
		{"... with a credential", "", "", inside, gw, [][2]string{{"CF-Connecting-IP", "203.0.113.9"}}, "Bearer good", http.StatusOK},
		{"no header, as ever", "", "", inside, gw, nil, "", http.StatusOK},

		{"a declared proxy, client inside", "172.28.1.1", "", inside, gw, [][2]string{{"X-Forwarded-For", "172.28.3.4"}}, "", http.StatusOK},
		{"a declared proxy, client outside", "172.28.1.1", "", inside, gw, [][2]string{{"X-Forwarded-For", "203.0.113.9"}}, "", http.StatusUnauthorized},
		{"a declared proxy, a client that wrote a local hop", "172.28.1.1", "", inside, gw, [][2]string{{"X-Forwarded-For", "127.0.0.1, 203.0.113.9"}}, "", http.StatusUnauthorized},
		{"... or a line of its own", "172.28.1.1", "", inside, gw, [][2]string{{"X-Forwarded-For", "127.0.0.1"}, {"X-Forwarded-For", "203.0.113.9"}}, "", http.StatusUnauthorized},
		{"a declared proxy that names nobody", "172.28.1.1", "", inside, gw, nil, "", http.StatusUnauthorized},
		{"a declared proxy, only X-Real-IP", "172.28.1.1", "", inside, gw, [][2]string{{"X-Real-IP", "127.0.0.1"}}, "", http.StatusUnauthorized},
		{"a declared proxy, a named header the client sent", "172.28.1.1", "CF-Connecting-IP", inside, gw,
			[][2]string{{"CF-Connecting-IP", "127.0.0.1"}, {"X-Forwarded-For", "203.0.113.9"}}, "", http.StatusUnauthorized},
		{"a tunnel client in front of the declared proxy", "172.28.1.1", "", inside, gw, [][2]string{{"X-Forwarded-For", "203.0.113.9, 127.0.0.1"}}, "", http.StatusUnauthorized},
		{"... whose mark the proxy passed on", "172.28.1.1", "", inside, gw, [][2]string{{"X-Forwarded-For", "127.0.0.1"}, {"CF-Connecting-IP", "203.0.113.9"}}, "", http.StatusUnauthorized},
		{"... where no networks are named", "172.28.1.1", "", nil, gw, [][2]string{{"X-Forwarded-For", "203.0.113.9, 127.0.0.1"}}, "", http.StatusUnauthorized},
		{"... with a credential", "172.28.1.1", "", inside, gw, [][2]string{{"X-Forwarded-For", "203.0.113.9, 127.0.0.1"}}, "Bearer good", http.StatusOK},
		{"a declared proxy, where no networks are named", "172.28.1.1", "", nil, gw, [][2]string{{"X-Forwarded-For", "203.0.113.9"}}, "", http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("AUTH_ENABLED", "true")
			t.Setenv(pqtls.EnvMTLS, "false") // the network alone decides (ADR-168 D8)
			t.Setenv(httputil.EnvTrustedProxies, c.trusted)
			t.Setenv(httputil.EnvClientAddrHeader, c.header)
			h, err := NewServiceHandler(okHandler(), LoadServiceAuthConfig("svc"), ServiceRoutes{
				OpenReads:      []string{"/"},
				AnonymousFrom:  c.anonymous,
				SourceGated:    []string{"/api"},
				Authenticators: []Authenticator{goodBearer{}},
			})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
			r.RemoteAddr = c.remote
			for _, kv := range c.hdr {
				r.Header.Add(kv[0], kv[1])
			}
			if c.authz != "" {
				r.Header.Set("Authorization", c.authz)
			}
			if got := codeOf(h, r); got != c.want {
				t.Errorf("%d, want %d", got, c.want)
			}
		})
	}
}

func TestParseAnonymousFrom(t *testing.T) {
	got, err := ParseAnonymousFrom(" 127.0.0.0/8 , fd00::/8 ")
	if err != nil || len(got) != 2 || got[0] != netip.MustParsePrefix("127.0.0.0/8") || got[1] != netip.MustParsePrefix("fd00::/8") {
		t.Errorf("two prefixes: %v, %v", got, err)
	}
	if got, err := ParseAnonymousFrom(""); err != nil || got != nil {
		t.Errorf("empty: %v, %v; want nil, nil", got, err)
	}
	for _, bad := range []string{"10.0.0.0/33", "127.0.0.1", "127.0.0.0/8,,::1/128", "not-a-prefix/8", "127.0.0.0/8,"} {
		if _, err := ParseAnonymousFrom(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// A bad AUTH_ANONYMOUS_FROM refuses to start, like any bad auth setting.
func TestAnonymousFromBadValueRefusesToStart(t *testing.T) {
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("AUTH_ANONYMOUS_FROM", "192.168.0.0/99")
	cfg := LoadServiceAuthConfig("svc")
	if _, err := NewServiceChain(cfg, ServiceRoutes{Authenticators: []Authenticator{goodBearer{}}}); err == nil {
		t.Fatal("AUTH_ANONYMOUS_FROM that does not parse: no error, want the service to refuse to start")
	}
	t.Setenv("AUTH_ANONYMOUS_FROM", "127.0.0.0/8,::1/128")
	cfg = LoadServiceAuthConfig("svc")
	if len(cfg.AnonymousFrom) != 2 {
		t.Fatalf("AnonymousFrom = %v, want two prefixes", cfg.AnonymousFrom)
	}
	if _, err := NewServiceChain(cfg, ServiceRoutes{Authenticators: []Authenticator{goodBearer{}}}); err != nil {
		t.Fatalf("a good value: %v", err)
	}
}

// With auth off nothing is gated, so AUTH_ANONYMOUS_FROM does nothing; an
// operator who set it must hear that at startup (review 2026-11-15, REV-3).
// Not parallel: it swaps the package-wide logger.
func TestAnonymousFromWithAuthOffWarns(t *testing.T) {
	var buf bytes.Buffer
	saved := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = saved })

	for _, tc := range []struct {
		name, value string
		warn        bool
	}{
		{"unset: silent", "", false},
		{"set: warns", "127.0.0.0/8", true},
		{"set and malformed: warns", "192.168.0.0/99", true},
	} {
		buf.Reset()
		t.Setenv("AUTH_ENABLED", "false")
		t.Setenv("AUTH_ANONYMOUS_FROM", tc.value)
		mw, err := NewServiceChain(LoadServiceAuthConfig("svc"), ServiceRoutes{SourceGated: []string{"/metrics"}})
		if mw != nil || err != nil {
			t.Fatalf("%s: auth off: got (%v, %v), want (nil, nil)", tc.name, mw != nil, err)
		}
		out := buf.String()
		got := strings.Contains(out, `"level":"warn"`) && strings.Contains(out, "AUTH_ANONYMOUS_FROM") && strings.Contains(out, `"service":"svc"`)
		if got != tc.warn {
			t.Errorf("%s: warning logged = %v, want %v; log: %q", tc.name, got, tc.warn, out)
		}
	}

	// routes.AnonymousFrom set by the caller with auth off: the same warning.
	buf.Reset()
	t.Setenv("AUTH_ANONYMOUS_FROM", "")
	routes := ServiceRoutes{AnonymousFrom: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, SourceGated: []string{"/metrics"}}
	if mw, err := NewServiceChain(LoadServiceAuthConfig("svc"), routes); mw != nil || err != nil {
		t.Fatalf("routes: got (%v, %v), want (nil, nil)", mw != nil, err)
	}
	if !strings.Contains(buf.String(), "AUTH_ANONYMOUS_FROM") {
		t.Errorf("routes.AnonymousFrom with auth off: no warning; log: %q", buf.String())
	}

	// Auth on: no such warning.
	buf.Reset()
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("AUTH_ANONYMOUS_FROM", "127.0.0.0/8")
	if _, err := NewServiceChain(LoadServiceAuthConfig("svc"), ServiceRoutes{Authenticators: []Authenticator{goodBearer{}}}); err != nil {
		t.Fatalf("auth on: %v", err)
	}
	if strings.Contains(buf.String(), "has no effect") {
		t.Errorf("auth on: warned anyway; log: %q", buf.String())
	}
}

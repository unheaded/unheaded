// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"unheaded/pkg/httputil"
)

// Every line of the trail keeps the peer in ip, for whoever read it before,
// and names the client and the road beside it (ADR-168 D6): an accepted
// credential, a refusal, a role that does not reach, a canary.
func TestAuditLine_NamesTheClientAndTheRoad(t *testing.T) {
	const proxy, client = "172.28.1.9", "203.0.113.9"
	trail := filepath.Join(t.TempDir(), "audit.log")
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("AUTH_AUDIT_LOG", trail)
	t.Setenv(httputil.EnvTrustedProxies, proxy)
	h, err := NewServiceHandler(okHandler(), LoadServiceAuthConfig("svc"), ServiceRoutes{
		Authenticators: []Authenticator{goodBearer{}},
		RBAC: &RBACConfig{ServiceName: "svc", Policies: []EndpointPolicy{
			{PathPrefix: "/admin", RequiredRoles: []string{RoleAdmin}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	do := func(path, remote, authz, header string) {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = remote + ":40000"
		if authz != "" {
			r.Header.Set("Authorization", authz)
		}
		if header != "" {
			r.Header.Set("X-Forwarded-For", header)
		}
		codeOf(h, r)
	}
	for _, c := range []struct {
		name, path, remote, authz, header string
		ip, client, via                   string
		status                            int // of the refusal
	}{
		{"direct, accepted", "/x", "192.0.2.1", "Bearer good", "", "192.0.2.1", "192.0.2.1", "direct", 0},
		{"direct, refused", "/x", "192.0.2.1", "", "", "192.0.2.1", "192.0.2.1", "direct", 401},
		{"a declared proxy, accepted", "/x", proxy, "Bearer good", client, proxy, client, "trusted", 0},
		{"a declared proxy, refused", "/x", proxy, "", client, proxy, client, "trusted", 401},
		{"a declared proxy, the role does not reach", "/admin", proxy, "Bearer good", client, proxy, client, "trusted", 403},
		{"an undeclared proxy, refused", "/x", "172.28.1.1", "", client, "172.28.1.1", "172.28.1.1", "unknown", 401},
		{"an undeclared proxy behind the declared one, refused", "/x", proxy, "", client + ", 172.28.1.1", proxy, "172.28.1.1", "relayed", 401},
	} {
		if err := os.Truncate(trail, 0); err != nil {
			t.Fatal(err)
		}
		do(c.path, c.remote, c.authz, c.header)
		raw, err := os.ReadFile(trail)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
		for _, line := range lines {
			// What a reader from before knows of a line.
			var old struct {
				IP     string `json:"ip"`
				Method string `json:"method"`
			}
			var now AuditEvent
			if err := json.Unmarshal(line, &old); err != nil {
				t.Fatalf("%s: %v in %q", c.name, err, line)
			}
			if err := json.Unmarshal(line, &now); err != nil {
				t.Fatal(err)
			}
			if old.IP != c.ip || old.Method != http.MethodGet {
				t.Errorf("%s: an old reader sees ip %q, want the peer %q: %s", c.name, old.IP, c.ip, line)
			}
			status, class := 0, ""
			if now.Result != resultAllowed {
				status, class = c.status, httputil.StatusClass(c.status)
			}
			if now.Status != status || now.StatusClass != class {
				t.Errorf("%s: status %d %q, want %d %q: %s", c.name, now.Status, now.StatusClass, status, class, line)
			}
			if now.Client != c.client || now.Via != c.via {
				t.Errorf("%s: client %q via %q, want %q %q: %s", c.name, now.Client, now.Via, c.client, c.via, line)
			}
		}
		if c.path == "/admin" && !bytes.Contains(raw, []byte(AuditRBACDenied)) {
			t.Errorf("%s: no line of the role's refusal: %s", c.name, raw)
		}
	}
}

// The canary's line is made before any authenticator runs.
func TestCanaryLine_NamesTheClient(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "172.28.1.9:1"
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	p, err := httputil.ParseTrustedProxies("172.28.1.9")
	if err != nil {
		t.Fatal(err)
	}
	var got AuditEvent
	recordCanary(r, "svc", p, func(e AuditEvent) { got = e })
	if got.Status != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", got.Status)
	}
	if got.IP != "172.28.1.9" || got.Client != "203.0.113.9" || got.Via != "trusted" {
		t.Errorf("%+v", got)
	}
}

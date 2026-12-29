// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/httputil"
)

// A setting that says which proxies to believe, and cannot be used, stops the
// start on every road to an authenticator, and names its key (ADR-168 D1).
func TestBadProxySettingRefusesToStart(t *testing.T) {
	for key, bad := range map[string]string{
		httputil.EnvTrustedProxies:   "0.0.0.0/1,128.0.0.0/1",
		httputil.EnvClientAddrHeader: "X_Real_IP",
		httputil.EnvClientIPv6Prefix: "0",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("AUTH_ENABLED", "true")
			t.Setenv("AUTH_API_KEYS", "a-key-for-this-test")
			t.Setenv("AUTH_TRUST_DIR", t.TempDir())
			t.Setenv(key, bad)
			cfg := LoadServiceAuthConfig("svc")
			names := func(road string, err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), key) {
					t.Errorf("%s: error %v, want one that names %s", road, err, key)
				}
			}
			_, err := NewServiceChain(cfg, ServiceRoutes{Authenticators: []Authenticator{goodBearer{}}})
			names("NewServiceChain", err)
			_, err = NewServiceMiddleware(cfg)
			names("NewServiceMiddleware", err)
			_, err = NewServiceAuthenticator(cfg.ServiceTokensOnly(t.TempDir(), nil))
			names("ServiceTokensOnly", err)

			// The caller that cannot exit refuses everything.
			r := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
			r.Header.Set("X-API-Key", "a-key-for-this-test")
			if got := codeOf(SetupMiddleware(cfg)(okHandler()), r); got != http.StatusUnauthorized {
				t.Errorf("SetupMiddleware with a bad %s: %d, want 401", key, got)
			}
		})
	}
}

// Unset and empty are the same, and change nothing: no proxy is believed.
func TestEmptyProxySettingsAreTheDefault(t *testing.T) {
	for _, key := range []string{httputil.EnvTrustedProxies, httputil.EnvClientAddrHeader, httputil.EnvClientIPv6Prefix} {
		t.Setenv(key, "")
	}
	t.Setenv("AUTH_ENABLED", "true")
	cfg := LoadServiceAuthConfig("svc")
	if cfg.Proxies.Declared() {
		t.Error("nothing set, a proxy declared")
	}
	if _, err := NewServiceChain(cfg, ServiceRoutes{Authenticators: []Authenticator{goodBearer{}}}); err != nil {
		t.Errorf("empty settings: %v", err)
	}
}

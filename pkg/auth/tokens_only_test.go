// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"reflect"
	"testing"
)

// Every other credential the environment names is left behind.
func TestServiceTokensOnly(t *testing.T) {
	for k, v := range map[string]string{
		"AUTH_ENABLED": "false", "AUTH_API_KEYS": "k", "AUTH_API_KEY_FILE": "/keys", "AUTH_APIKEY_STORE": "file:/x",
		"AUTH_OIDC_ISSUER_URL": "https://issuer", "AUTH_JWT_KEY": "x", "AUTH_ANONYMOUS_FROM": "127.0.0.0/8",
		"AUTH_ALLOW_CALLERS": "anyone", "AUTH_TRUST_DIR": "/elsewhere", "AUTH_AUDIT_LOG": "/a.log", "AUTH_CANARY_FILE": "/c",
	} {
		t.Setenv(k, v)
	}
	got := LoadServiceAuthConfig("svc").ServiceTokensOnly("/trust.d", []string{"warden-west"})
	want := ServiceAuthConfig{Enabled: true, ServiceName: "svc", TrustDir: "/trust.d", AllowCallers: []string{"warden-west"},
		CanaryFile: "/c", AuditLog: "/a.log"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

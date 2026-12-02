// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import "testing"

// Kingdom audit 2026-12-02 (KA-06): east's dashboard, board and Cuirass ran
// with AUTH_ENABLED unset, every route open, and nothing said so. Building a
// service's auth chain sets unheaded_auth_enabled{service} to 1 or 0, so the
// state shows on /metrics and ServiceAuthDisabled can see it.
func TestAuthEnabledGauge(t *testing.T) {
	if _, err := NewServiceChain(ServiceAuthConfig{Enabled: false, ServiceName: "ka06-off"}, ServiceRoutes{}); err != nil {
		t.Fatal(err)
	}
	if v := authEnabled.WithLabelValues("ka06-off").Value(); v != 0 {
		t.Fatalf("auth off: %v", v)
	}
	// On: set before the chain is built, so a service that then refuses to
	// start for a bad configuration has said which it meant.
	_, _ = NewServiceChain(ServiceAuthConfig{Enabled: true, ServiceName: "ka06-on"}, ServiceRoutes{})
	if v := authEnabled.WithLabelValues("ka06-on").Value(); v != 1 {
		t.Fatalf("auth on: %v", v)
	}
}

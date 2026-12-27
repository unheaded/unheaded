// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRBACMiddleware_NoPolicy(t *testing.T) {
	cfg := RBACConfig{ServiceName: "test"}
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/anything", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestRBACMiddleware_RequiresRole_NoIdentity(t *testing.T) {
	cfg := RBACConfig{
		ServiceName:   "test",
		DefaultPolicy: []string{RoleAdmin},
	}
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/api/v1/data", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestRBACMiddleware_RequiresRole_WrongRole(t *testing.T) {
	cfg := RBACConfig{
		ServiceName:   "test",
		DefaultPolicy: []string{RoleAdmin},
	}
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/api/v1/data", nil)
	ctx := context.WithValue(req.Context(), identityKey, &Identity{
		Subject: "observer-user",
		Roles:   []string{RoleObserver},
	})
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestRBACMiddleware_RequiresRole_CorrectRole(t *testing.T) {
	cfg := RBACConfig{
		ServiceName:   "test",
		DefaultPolicy: []string{RoleAdmin},
	}
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/api/v1/data", nil)
	ctx := context.WithValue(req.Context(), identityKey, &Identity{
		Subject: "admin-user",
		Roles:   []string{RoleAdmin},
	})
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestRBACMiddleware_PolicyMatching(t *testing.T) {
	cfg := DefaultServicePolicies("test")
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Health endpoint — no auth required.
	req := httptest.NewRequest("GET", "/health", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("/health: expected 200, got %d", rr.Code)
	}

	// Admin endpoint — requires admin.
	req = httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	ctx := context.WithValue(req.Context(), identityKey, &Identity{
		Subject: "observer",
		Roles:   []string{RoleObserver},
	})
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("/api/v1/admin as observer: expected 403, got %d", rr.Code)
	}

	// Admin endpoint — admin gets through.
	req = httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	ctx = context.WithValue(req.Context(), identityKey, &Identity{
		Subject: "admin",
		Roles:   []string{RoleAdmin},
	})
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("/api/v1/admin as admin: expected 200, got %d", rr.Code)
	}

	// GET /api/v1/data — observer allowed.
	req = httptest.NewRequest("GET", "/api/v1/data", nil)
	ctx = context.WithValue(req.Context(), identityKey, &Identity{
		Subject: "observer",
		Roles:   []string{RoleObserver},
	})
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("GET /api/v1/data as observer: expected 200, got %d", rr.Code)
	}

	// POST /api/v1/data — observer denied (needs operator+).
	req = httptest.NewRequest("POST", "/api/v1/data", nil)
	ctx = context.WithValue(req.Context(), identityKey, &Identity{
		Subject: "observer",
		Roles:   []string{RoleObserver},
	})
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("POST /api/v1/data as observer: expected 403, got %d", rr.Code)
	}
}

// TestRBACMiddleware_PublicPolicyBoundaries: the public policies in
// DefaultServicePolicies ("/health", "/ready", "/metrics", no role) used to
// match by bare string prefix, so "/healthz-admin", "/metrics-export" and
// "/health/../api/v1/admin" needed no identity. And role policies matched
// the raw path, so "/api/v1/./admin/users" was judged by the GET /api/v1/
// policy and an observer passed where admin is required.
func TestRBACMiddleware_PublicPolicyBoundaries(t *testing.T) {
	handler := RBACMiddleware(DefaultServicePolicies("test"))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	serve := func(target string, id *Identity) int {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if id != nil {
			req = req.WithContext(context.WithValue(req.Context(), identityKey, id))
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr.Code
	}

	for _, target := range []string{
		"/healthz-admin",
		"/metrics-export",
		"/readyset/drop",
		"/health/../api/v1/admin",
		"/health/%2e%2e/api/v1/admin",
		"/api/v1/admin/../../../health",
		"/health/../health",
	} {
		if code := serve(target, nil); code != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s = %d, want 401", target, code)
		}
	}

	observer := &Identity{Subject: "observer", Roles: []string{RoleObserver}}
	for _, target := range []string{"/api/v1/./admin/users", "/api/v1//admin/users", "/api/v1/x/../admin/users"} {
		if code := serve(target, observer); code != http.StatusForbidden {
			t.Errorf("observer GET %s = %d, want 403 (admin only)", target, code)
		}
	}

	for _, target := range []string{"/health", "/health/", "/health/db", "/ready", "/metrics"} {
		if code := serve(target, nil); code != http.StatusOK {
			t.Errorf("anonymous GET %s = %d, want 200", target, code)
		}
	}
}

// The mux matches the escaped path, segment by segment, and for CONNECT the
// path as sent: "%2F..%2F" inside one segment stays in it. A path the mux
// hands to the admin subtree needs admin, whatever it cleans to.
func TestRBACMiddleware_JudgesThePathTheMuxServes(t *testing.T) {
	var served string
	mux := http.NewServeMux()
	for _, pattern := range []string{"/api/v1/admin/", "/api/v1/", "/api/v1/deploy/{id}"} {
		mux.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) { served = pattern })
	}
	handler := RBACMiddleware(DefaultServicePolicies("test"))(mux)
	do := func(method, target, role string) (int, string) {
		served = ""
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Method = method
		req = req.WithContext(context.WithValue(req.Context(), identityKey, &Identity{Subject: "x", Roles: []string{role}}))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr.Code, served
	}
	for _, tc := range []struct{ method, target, role, allowed string }{
		{http.MethodPost, "/api/v1/admin/x%2F..%2F..%2Ffoo", RoleService, RoleAdmin},
		{http.MethodGet, "/api/v1/admin/x%2F..%2F..%2Ffoo", RoleViewer, RoleAdmin},
		{http.MethodConnect, "/api/v1/admin/../foo", RoleService, RoleAdmin},
		{http.MethodPost, "/api/v1/deploy/x%2F..%2F..%2Ffoo", RoleService, RoleOperator},
		// And the other way: what it cleans to is still judged.
		{http.MethodPost, "/api/v1/x%2F..%2Fadmin%2Fusers", RoleService, RoleAdmin},
	} {
		if code, by := do(tc.method, tc.target, tc.role); code != http.StatusForbidden || by != "" {
			t.Errorf("%s %s as %s = %d, served by %q; want 403", tc.method, tc.target, tc.role, code, by)
		}
		if code, by := do(tc.method, tc.target, tc.allowed); code != http.StatusOK || by == "" {
			t.Errorf("%s %s as %s = %d, served by %q; want it served", tc.method, tc.target, tc.allowed, code, by)
		}
	}
}

// Without a default policy an unmatched path is open: one that only cleans to
// an open path, and is served as sent by the admin subtree, is not.
func TestRBACMiddleware_NoDefaultPolicyStillJudgesThePathAsSent(t *testing.T) {
	handler := RBACMiddleware(RBACConfig{Policies: []EndpointPolicy{
		{PathPrefix: "/admin", RequiredRoles: []string{RoleAdmin}},
	}})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for target, want := range map[string]int{"/open": http.StatusOK, "/admin/x%2F..%2F..%2Fopen": http.StatusUnauthorized} {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, target, nil))
		if rr.Code != want {
			t.Errorf("anonymous GET %s = %d, want %d", target, rr.Code, want)
		}
	}
}

func TestContextWithRole(t *testing.T) {
	ctx := context.Background()

	// No existing identity.
	ctx = ContextWithRole(ctx, RoleAdmin)
	id := IdentityFromContext(ctx)
	if id == nil || !id.HasRole(RoleAdmin) {
		t.Error("expected admin role in new identity")
	}

	// Existing identity — should clone and add.
	ctx = ContextWithRole(ctx, RoleOperator)
	id = IdentityFromContext(ctx)
	if !id.HasRole(RoleAdmin) || !id.HasRole(RoleOperator) {
		t.Error("expected both admin and operator roles")
	}
}

func TestRBACMiddleware_AuditFunc(t *testing.T) {
	var events []AuditEvent
	cfg := RBACConfig{
		ServiceName:   "test",
		DefaultPolicy: []string{RoleAdmin},
		AuditFunc:     func(e AuditEvent) { events = append(events, e) },
	}
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Denied (no identity).
	req := httptest.NewRequest("GET", "/api/v1/data", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if len(events) != 1 || events[0].EventType != AuditRBACDenied {
		t.Errorf("expected 1 denied event, got %d events", len(events))
	}

	// Allowed (admin).
	events = nil
	req = httptest.NewRequest("GET", "/api/v1/data", nil)
	ctx := context.WithValue(req.Context(), identityKey, &Identity{
		Subject: "admin",
		Roles:   []string{RoleAdmin},
	})
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if len(events) != 1 || events[0].EventType != AuditRBACAllowed || events[0].Subject != "admin" {
		t.Errorf("expected 1 allowed event for admin, got %+v", events)
	}
}

// ============================================================================
// PHASE 5: RBAC ENFORCEMENT HARDENING TESTS
// ============================================================================

// TestRBACAdminFullAccess verifies admin role has full access.
func TestRBACAdminFullAccess(t *testing.T) {
	cfg := DefaultServicePolicies("test")
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	adminIdentity := &Identity{
		Subject: "admin-user",
		Roles:   []string{RoleAdmin},
	}

	tests := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/data"},
		{http.MethodPost, "/api/v1/data"},
		{http.MethodPut, "/api/v1/config/something"},
		{http.MethodDelete, "/api/v1/deploy/service"},
		{http.MethodGet, "/api/v1/admin/users"},
		{http.MethodPost, "/api/v1/admin/settings"},
	}

	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			ctx := context.WithValue(req.Context(), identityKey, adminIdentity)
			req = req.WithContext(ctx)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Errorf("expected 200, got %d", rr.Code)
			}
		})
	}
}

// TestRBACObserverReadOnly verifies observer can only read.
func TestRBACObserverReadOnly(t *testing.T) {
	cfg := DefaultServicePolicies("test")
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	observerIdentity := &Identity{
		Subject: "observer-user",
		Roles:   []string{RoleObserver},
	}

	// Observer can GET
	req := httptest.NewRequest(http.MethodGet, "/api/v1/data", nil)
	ctx := context.WithValue(req.Context(), identityKey, observerIdentity)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("observer GET /api/v1/data: expected 200, got %d", rr.Code)
	}

	// Observer cannot POST
	req = httptest.NewRequest(http.MethodPost, "/api/v1/data", nil)
	ctx = context.WithValue(req.Context(), identityKey, observerIdentity)
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("observer POST /api/v1/data: expected 403, got %d", rr.Code)
	}

	// Observer cannot access admin
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
	ctx = context.WithValue(req.Context(), identityKey, observerIdentity)
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("observer GET /api/v1/admin/users: expected 403, got %d", rr.Code)
	}
}

// TestRBACServiceInterServiceAccess verifies service role for inter-service calls.
func TestRBACServiceInterServiceAccess(t *testing.T) {
	cfg := DefaultServicePolicies("test")
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	serviceIdentity := &Identity{
		Subject: "timeguru",
		Roles:   []string{RoleService},
	}

	// Service can GET
	req := httptest.NewRequest(http.MethodGet, "/api/v1/data", nil)
	ctx := context.WithValue(req.Context(), identityKey, serviceIdentity)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("service GET /api/v1/data: expected 200, got %d", rr.Code)
	}

	// Service can POST (write via inter-service token)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/data", nil)
	ctx = context.WithValue(req.Context(), identityKey, serviceIdentity)
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("service POST /api/v1/data: expected 200, got %d", rr.Code)
	}

	// Service cannot access admin endpoints
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
	ctx = context.WithValue(req.Context(), identityKey, serviceIdentity)
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("service GET /api/v1/admin/users: expected 403, got %d", rr.Code)
	}
}

// TestRBACGuestPublicOnly verifies guest can only access public endpoints.
func TestRBACGuestPublicOnly(t *testing.T) {
	cfg := DefaultServicePolicies("test")
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	guestIdentity := &Identity{
		Subject: "public",
		Roles:   []string{RoleGuest},
	}

	// Guest can access health
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	ctx := context.WithValue(req.Context(), identityKey, guestIdentity)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("guest GET /health: expected 200, got %d", rr.Code)
	}

	// Guest cannot access API
	req = httptest.NewRequest(http.MethodGet, "/api/v1/data", nil)
	ctx = context.WithValue(req.Context(), identityKey, guestIdentity)
	req = req.WithContext(ctx)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("guest GET /api/v1/data: expected 403, got %d", rr.Code)
	}
}

// TestRBACRejectNoRole verifies that missing role is denied.
func TestRBACRejectNoRole(t *testing.T) {
	cfg := RBACConfig{
		ServiceName:   "test",
		DefaultPolicy: []string{RoleAdmin, RoleOperator},
	}
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Identity with no matching role
	guestIdentity := &Identity{
		Subject: "public",
		Roles:   []string{RoleGuest},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/data", nil)
	ctx := context.WithValue(req.Context(), identityKey, guestIdentity)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 for non-matching role, got %d", rr.Code)
	}
}

// TestRBACRoleHierarchy verifies role hierarchy: admin > operator > observer > service > guest.
func TestRBACRoleHierarchy(t *testing.T) {
	cfg := DefaultServicePolicies("test")
	mw := RBACMiddleware(cfg)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// All roles should access read-only GET /api/v1/* (except guest)
	adminIdentity := &Identity{Subject: "admin", Roles: []string{RoleAdmin}}
	operatorIdentity := &Identity{Subject: "operator", Roles: []string{RoleOperator}}
	observerIdentity := &Identity{Subject: "observer", Roles: []string{RoleObserver}}
	serviceIdentity := &Identity{Subject: "svc", Roles: []string{RoleService}}
	guestIdentity := &Identity{Subject: "guest", Roles: []string{RoleGuest}}

	identities := []struct {
		name     string
		id       *Identity
		canRead  bool
		canWrite bool
	}{
		{"admin", adminIdentity, true, true},
		{"operator", operatorIdentity, true, true},
		{"observer", observerIdentity, true, false},
		{"service", serviceIdentity, true, true},
		{"guest", guestIdentity, false, false},
	}

	for _, id := range identities {
		// Test READ
		req := httptest.NewRequest(http.MethodGet, "/api/v1/data", nil)
		ctx := context.WithValue(req.Context(), identityKey, id.id)
		req = req.WithContext(ctx)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if id.canRead && rr.Code != http.StatusOK {
			t.Errorf("%s read: expected 200, got %d", id.name, rr.Code)
		} else if !id.canRead && rr.Code != http.StatusForbidden {
			t.Errorf("%s read: expected 403, got %d", id.name, rr.Code)
		}

		// Test WRITE (POST)
		req = httptest.NewRequest(http.MethodPost, "/api/v1/data", nil)
		ctx = context.WithValue(req.Context(), identityKey, id.id)
		req = req.WithContext(ctx)
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if id.canWrite && rr.Code != http.StatusOK {
			t.Errorf("%s write: expected 200, got %d", id.name, rr.Code)
		} else if !id.canWrite && rr.Code != http.StatusForbidden {
			t.Errorf("%s write: expected 403, got %d", id.name, rr.Code)
		}
	}
}

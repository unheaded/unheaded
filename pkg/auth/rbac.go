// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package auth

import (
	"context"
	"net/http"
	"path"
	"strings"
)

// Standard RBAC role constants.
const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleObserver = "observer"
	RoleService  = "service"
	RoleGuest    = "guest"
	// RoleViewer is ADR-103's read-only human role (unheaded-auth users):
	// it reads under /api/v1/ like observer and never writes.
	RoleViewer = "viewer"
)

// EndpointPolicy defines the auth requirements for a set of endpoints.
type EndpointPolicy struct {
	// PathPrefix is the URL prefix this policy applies to (e.g. "/api/v1/deploy").
	PathPrefix string
	// Methods restricts the policy to these HTTP methods. Empty = all methods.
	Methods []string
	// RequiredRoles lists roles that may access this endpoint (any match = allow).
	RequiredRoles []string
}

// RBACConfig defines role-based access control rules for a service.
type RBACConfig struct {
	// ServiceName identifies the service for audit/logging.
	ServiceName string
	// Policies maps endpoint patterns to required roles.
	Policies []EndpointPolicy
	// DefaultPolicy is the required role when no policy matches.
	// If empty, unauthenticated requests to unmatched paths are allowed through.
	DefaultPolicy []string
	// AuditFunc is called on every RBAC decision (optional).
	AuditFunc func(event AuditEvent)
}

// RBACMiddleware enforces role-based access control on HTTP handlers.
// It expects an Identity in the request context (set by auth Middleware).
// If no identity is present and the endpoint requires a role, returns 401.
// If the identity lacks the required role, returns 403.
func RBACMiddleware(cfg RBACConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			required, alsoRequired := findRequiredRoles(cfg, r)
			if len(required) == 0 && len(alsoRequired) == 0 {
				// No role requirement — allow through.
				next.ServeHTTP(w, r)
				return
			}

			identity := IdentityFromContext(r.Context())
			if identity == nil {
				if cfg.AuditFunc != nil {
					cfg.AuditFunc(AuditEvent{
						EventType: AuditRBACDenied,
						Service:   cfg.ServiceName,
						Endpoint:  r.URL.Path,
						Method:    r.Method,
						IP:        peerIP(r),
						Result:    "denied",
						Reason:    "no identity in context",
					})
				}
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}

			if !satisfies(identity, required) || !satisfies(identity, alsoRequired) {
				if cfg.AuditFunc != nil {
					cfg.AuditFunc(AuditEvent{
						EventType: AuditRBACDenied,
						Service:   cfg.ServiceName,
						Endpoint:  r.URL.Path,
						Method:    r.Method,
						IP:        peerIP(r),
						Subject:   identity.Subject,
						Result:    "denied",
						Reason:    "insufficient role",
					})
				}
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}

			if cfg.AuditFunc != nil {
				cfg.AuditFunc(AuditEvent{
					EventType: AuditRBACAllowed,
					Service:   cfg.ServiceName,
					Endpoint:  r.URL.Path,
					Method:    r.Method,
					IP:        peerIP(r),
					Subject:   identity.Subject,
					Result:    "allowed",
				})
			}

			next.ServeHTTP(w, r)
		})
	}
}

// DefaultServicePolicies returns a standard RBAC policy set for internal services.
// Public: /health, /ready, /metrics (guest)
// Admin: /api/v1/admin/* (admin only)
// Operator: /api/v1/deploy*, /api/v1/config* (operator+admin)
// Observer: /api/v1/* read-only (observer+operator+admin)
// Service: inter-service endpoints (service role)
func DefaultServicePolicies(serviceName string) RBACConfig {
	return RBACConfig{
		ServiceName: serviceName,
		Policies: []EndpointPolicy{
			{PathPrefix: "/health", RequiredRoles: nil},
			{PathPrefix: "/ready", RequiredRoles: nil},
			{PathPrefix: "/metrics", RequiredRoles: nil},
			{PathPrefix: "/api/v1/admin", RequiredRoles: []string{RoleAdmin}},
			{PathPrefix: "/api/v1/deploy", RequiredRoles: []string{RoleAdmin, RoleOperator}},
			{PathPrefix: "/api/v1/config", RequiredRoles: []string{RoleAdmin, RoleOperator}},
			{PathPrefix: "/api/v1/", Methods: []string{"POST", "PUT", "DELETE", "PATCH"},
				RequiredRoles: []string{RoleAdmin, RoleOperator, RoleService}},
			{PathPrefix: "/api/v1/", Methods: []string{"GET"},
				RequiredRoles: []string{RoleAdmin, RoleOperator, RoleObserver, RoleViewer, RoleService}},
		},
		DefaultPolicy: []string{RoleAdmin, RoleOperator, RoleObserver, RoleViewer, RoleService},
	}
}

// policyMethod is the method a request is judged as. Policies name the
// methods they mean, so any other method counts as a write: it must not fall
// through to the read roles and reach a handler that ignores its method.
func policyMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions,
		http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return method
	}
	return http.MethodPost
}

// findRequiredRoles returns the roles r's path needs, any one of them. A path
// that is not canonical may be served as sent or as it cleans to: ServeMux
// matches the escaped path, where "x%2F..%2F.." is one segment, and does not
// clean at all for CONNECT. Such a request must satisfy both answers.
func findRequiredRoles(cfg RBACConfig, r *http.Request) (cleaned, asSent []string) {
	clean := path.Clean("/" + r.URL.Path)
	if strings.HasSuffix(r.URL.Path, "/") && clean != "/" {
		clean += "/"
	}
	if canonicalPath(r.URL) {
		return rolesFor(cfg, r.Method, clean, true), nil
	}
	return rolesFor(cfg, r.Method, clean, false), rolesFor(cfg, r.Method, r.URL.Path, false)
}

// rolesFor is the roles of the first policy that covers method and p.
func rolesFor(cfg RBACConfig, method, p string, canonical bool) []string {
	method = policyMethod(method)
	for _, policy := range cfg.Policies {
		if !policyMatches(policy, p, canonical) {
			continue
		}
		if len(policy.Methods) > 0 && !containsMethod(policy.Methods, method) {
			continue
		}
		return policy.RequiredRoles
	}
	return cfg.DefaultPolicy
}

// policyMatches reports whether policy's PathPrefix covers p.
//
// A policy that requires a role matches any path starting with its prefix:
// "/api/v1/deploy" also covers "/api/v1/deployments", which only tightens.
// A policy that requires none opens its paths to anonymous callers, so it
// matches only at a segment boundary and only a canonical path: "/health"
// covers "/health" and "/health/db", but not "/healthz-admin", nor
// "/api/v1/admin/../../../health", which a router that does not clean
// (ServeMux for CONNECT) hands to the /api/v1/admin/ handler.
func policyMatches(policy EndpointPolicy, p string, canonical bool) bool {
	if !strings.HasPrefix(p, policy.PathPrefix) {
		return false
	}
	if len(policy.RequiredRoles) > 0 {
		return true
	}
	if !canonical {
		return false
	}
	rest := p[len(policy.PathPrefix):]
	return rest == "" || rest[0] == '/' || strings.HasSuffix(policy.PathPrefix, "/")
}

func containsMethod(methods []string, method string) bool {
	for _, m := range methods {
		if m == method {
			return true
		}
	}
	return false
}

// satisfies reports whether id has one of roles; no roles asks for nothing.
func satisfies(id *Identity, roles []string) bool {
	return len(roles) == 0 || identityHasAnyRole(id, roles)
}

func identityHasAnyRole(id *Identity, roles []string) bool {
	for _, required := range roles {
		if id.HasRole(required) {
			return true
		}
	}
	return false
}

// ContextWithRole adds a role to the identity in context (for testing / internal use).
func ContextWithRole(ctx context.Context, role string) context.Context {
	id := IdentityFromContext(ctx)
	if id == nil {
		id = &Identity{Subject: "internal", Roles: []string{role}}
	} else {
		// Clone to avoid mutating shared identity.
		clone := *id
		clone.Roles = append(append([]string{}, id.Roles...), role)
		id = &clone
	}
	return context.WithValue(ctx, identityKey, id)
}

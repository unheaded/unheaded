// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"unheaded/pkg/auth"
)

// Per-IP rate limit defaults (M-019): on unless -rate-limit 0.
const (
	defaultRateLimitRPS = 5.0
	defaultRateBurst    = 10
)

// anonymousPrincipal is the principal of a request with no authenticated
// identity (the -no-auth loopback daemon). Its calls run as before, but a
// confirmation it caused cannot be redeemed (RT-03).
const anonymousPrincipal = "ui:anonymous"

// requestPrincipal is the champion.ToolCall.Principal for a request:
// "ui:"+the authenticated subject, or anonymousPrincipal. It comes only
// from the auth middleware's identity, never from the request body.
func requestPrincipal(r *http.Request) string {
	if id := auth.IdentityFromContext(r.Context()); id != nil && id.Subject != "" {
		return "ui:" + id.Subject
	}
	return anonymousPrincipal
}

// whoamiResponse is GET /api/v1/whoami.
type whoamiResponse struct {
	Subject   string   `json:"subject"`
	Roles     []string `json:"roles"`
	Principal string   `json:"principal"`
}

// handleWhoami names the caller pkg/auth verified. The web UI logs a user in
// at the issuer for this daemon's audience and asks here whose token it got:
// it holds no key and verifies nothing itself. It has no identity to give on a
// -no-auth daemon, so nobody can log in through one.
func (s *server) handleWhoami(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	id := auth.IdentityFromContext(r.Context())
	if id == nil || id.Subject == "" {
		writeJSONError(w, http.StatusUnauthorized, "no authenticated identity")
		return
	}
	roles := id.Roles
	if roles == nil {
		roles = []string{}
	}
	writeJSON(w, http.StatusOK, whoamiResponse{Subject: id.Subject, Roles: roles, Principal: requestPrincipal(r)})
}

// errNoAuthToken is why zhen-agentd will not open its listener.
var errNoAuthToken = errors.New("no auth token set; set AUTH_ENABLED=true with AUTH_API_KEYS " +
	"(or AUTH_API_KEY_FILE, or AUTH_TRUST_DIR + AUTH_ALLOW_CALLERS for service tokens), " +
	"or pass -no-auth for a loopback dev listener")

// listenerAuth decides how the HTTP listener authenticates. With auth
// configured it returns the middleware (probes and the OpenAPI spec stay
// open); with -no-auth on a loopback host it returns nil, nil; anything
// else is an error and the daemon exits 2 rather than serve the gate's
// API to whoever can reach it.
func listenerAuth(cfg auth.ServiceAuthConfig, noAuth bool, host string) (func(http.Handler) http.Handler, error) {
	return listenerAuthWith(cfg, noAuth, host, nil)
}

// listenerAuthWith is listenerAuth writing its decisions to audit, the
// trail the person gate shares (uifronts.go); nil: the chain opens its own.
func listenerAuthWith(cfg auth.ServiceAuthConfig, noAuth bool, host string, audit func(auth.AuditEvent)) (func(http.Handler) http.Handler, error) {
	if noAuth {
		if cfg.Enabled {
			return nil, errors.New("-no-auth conflicts with AUTH_ENABLED=true; pass one or the other")
		}
		if !isLoopbackHost(host) {
			return nil, fmt.Errorf("-no-auth is only allowed on a loopback -host (127.0.0.1, ::1, localhost), not %q", host)
		}
		return nil, nil
	}
	if !cfg.Enabled {
		return nil, errNoAuthToken
	}
	// NewServiceChain (NewServiceMiddleware, then RBAC), not
	// SetupMiddleware: a configuration it refuses (no credential, the
	// retired AUTH_JWT_KEY, an unreadable key file or trust dir) stops the
	// daemon instead of serving 401 to everyone. RBAC (S-IRON-GATE Phase 6)
	// keeps a read-only identity, an observer uhk_ key, off the gate's
	// writes (ask, confirm, tool exec, remember): those need admin,
	// operator or service. /health, /ready, /metrics and the spec are open,
	// so clients can learn how to authenticate.
	mw, err := auth.NewServiceChain(cfg, auth.ServiceRoutes{OpenPaths: []string{"/api/v1/openapi.json"}, Audit: audit})
	if errors.Is(err, auth.ErrNoCredentials) {
		return nil, errNoAuthToken
	}
	if err != nil {
		return nil, err
	}
	if mw == nil { // unreachable while Enabled; kept so a change there fails closed
		return nil, errNoAuthToken
	}
	return mw, nil
}

// isLoopbackHost reports whether a -host value binds loopback only.
func isLoopbackHost(host string) bool {
	h := strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"unheaded/pkg/httputil"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	pqtls "unheaded/pkg/tls"

	"github.com/rs/zerolog/log"
)

// ServiceRoutes says which of a service's routes stay open with auth on,
// and which RBAC policy guards the rest (S-IRON-GATE Phase 6).
type ServiceRoutes struct {
	// OpenPaths are served without authentication for every method: the
	// exact path or anything under path + "/". /health and
	// /ready are always open; /metrics is one of ProgramReads.
	OpenPaths []string
	// OpenReads are served without authentication for GET and HEAD only,
	// with the same matching; "/" opens every read. Writes under them
	// still need a token.
	OpenReads []string
	// RBAC replaces DefaultServicePolicies(cfg.ServiceName) when set.
	RBAC *RBACConfig
	// Authenticators are tried before the configured ones (pkg/bff's
	// session cookie, ADR-103 §4). With any set, auth on with nothing else
	// configured is not ErrNoCredentials.
	Authenticators []Authenticator
	// ProgramReads are more paths a program reads without a credential, beside
	// /metrics, which is always one. A client certificate opens them where the
	// listener is TLS and requires one; GatesRequest has the whole rule. A path
	// that is to be open to such a reader is in OpenPaths or OpenReads as well.
	ProgramReads []string
	// AnonymousFrom are the networks a program may read the routes in
	// SourceGated from without a credential, with a client certificate where
	// ClientCerts requires one (GatesRequest). Empty: nobody where it does,
	// everyone but those behind an unknown proxy where it does not (ADR-147
	// decision 16, ADR-168 D5).
	AnonymousFrom []netip.Prefix
	// ClientCerts is the rule for a caller's certificate. NewServiceChain takes
	// it from its ServiceAuthConfig, as Proxies. Left out, one is required and
	// none accepted, so only a credential opens a source-gated route.
	ClientCerts *pqtls.ClientCerts
	// Proxies is whom GatesRequest believes about the client. NewServiceChain
	// takes it from its ServiceAuthConfig; a caller that asks GatesRequest
	// itself sets it from there too. Left out, no proxy is believed.
	Proxies httputil.Proxies
	// Audit, when set, is where the chain's decisions go, in place of the
	// one NewServiceAudit(cfg) would open. For a service that makes auth
	// decisions of its own behind the chain and must record them in the
	// same trail through the same writer (cmd/zhen-agentd's person gate):
	// it calls NewServiceAudit once and hands the result to both.
	Audit func(AuditEvent)
	// SourceGated are path prefixes, matched like OpenPaths, that are open
	// (as OpenPaths, OpenReads or /health, /ready, /metrics would make them)
	// only to whom GatesRequest says; any other caller needs a credential.
	SourceGated []string
}

// ParseAnonymousFrom reads AUTH_ANONYMOUS_FROM: comma-separated CIDR
// prefixes, spaces trimmed. An empty string is nil; an empty element, an
// address without a length or a length out of range is an error.
func ParseAnonymousFrom(s string) ([]netip.Prefix, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		p, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("auth: AUTH_ANONYMOUS_FROM: %w", err)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// GatesRequest reports whether r needs a credential for a path that a program
// may otherwise read without one: a canonical path under one of SourceGated or
// ProgramReads that nothing opens. A client that came through a proxy this host
// does not know opens neither (ADR-168 D4).
//
// SourceGated (ADR-168 D5) opens
//
//   - with client certificates required, for a certificate ClientCerts takes,
//     shown by a client inside AnonymousFrom that came here directly. A
//     certificate on a connection from a proxy is the proxy's own and not its
//     clients' (D10); no header stands for one;
//   - with UNHEADED_TLS_MTLS_ENABLED at ask or false, for a client inside
//     AnonymousFrom, or any where that is empty. The service says so at start
//     and in its metrics (D8).
//
// ProgramReads open the same way, but for two things: where AnonymousFrom is
// empty the certificate alone does, from any address but a declared proxy's,
// and on a listener without TLS, where nobody can show one, the network alone
// does: with an empty AnonymousFrom that is everybody, as the start line says.
//
// The client is httputil.ClientAddr's, never the peer alone. A caller that
// serves some reads before the chain (dashboard-backend's UI) asks this first,
// with Proxies and ClientCerts set, and asks once: what it opens is counted.
func (routes ServiceRoutes) GatesRequest(r *http.Request) bool {
	if !canonicalPath(r.URL) {
		return false
	}
	strict := underAny(r.URL.Path, routes.SourceGated)
	if !strict && !underAny(r.URL.Path, routes.ProgramReads) {
		return false
	}
	from := httputil.ClientAddr(r, routes.Proxies)
	if from.ThroughUnknownProxy() {
		return true
	}
	inside := from.In(routes.AnonymousFrom)
	required := routes.ClientCerts.Mode() == pqtls.CertRequire
	if len(routes.AnonymousFrom) == 0 {
		inside = (!strict || !required) && !from.ProxyAlone()
	}
	if !inside {
		return true
	}
	by := "network"
	if required && (strict || r.TLS != nil) {
		by = "cert"
		if from.Via != httputil.ViaDirect || routes.ClientCerts.Verify(r.TLS) != nil {
			return true
		}
	}
	sourceGateOpened.WithLabelValues(routes.ClientCerts.Service(), by).Inc()
	return false
}

// programReads is the rule for /metrics and more, on a service that has cfg.
func programReads(cfg ServiceAuthConfig, more ...string) ServiceRoutes {
	return ServiceRoutes{
		ProgramReads:  append([]string{"/metrics"}, more...),
		AnonymousFrom: cfg.AnonymousFrom,
		Proxies:       cfg.Proxies,
		ClientCerts:   cfg.ClientCerts,
	}
}

// ProgramReadsConfig is service's configuration for SkipProgramReads on a server
// without a chain of this package (the issuer), or why it cannot be used: the
// server then refuses to start. It says at start how the routes open.
func ProgramReadsConfig(service string) (ServiceAuthConfig, error) {
	cfg := LoadServiceAuthConfig(service)
	if cfg.anonymousFromErr != nil {
		return cfg, cfg.anonymousFromErr
	}
	if cfg.proxiesErr != nil {
		return cfg, fmt.Errorf("auth: %w", cfg.proxiesErr)
	}
	return cfg, checkSourceGate(cfg, programReads(cfg))
}

// SkipProgramReads returns mw with /metrics and paths open to programs, as
// ServiceRoutes.ProgramReads are; whoever they are not open to goes through mw.
// mw nil (auth off) stays nil.
func SkipProgramReads(cfg ServiceAuthConfig, mw func(http.Handler) http.Handler, paths ...string) func(http.Handler) http.Handler {
	if mw == nil {
		return nil
	}
	if cfg.anonymousFromErr != nil {
		return mw // the networks are not known, so no network opens anything
	}
	routes := programReads(cfg, paths...)
	open := SkipAuthPaths(mw, routes.ProgramReads...)
	return func(next http.Handler) http.Handler {
		authed, opened := mw(next), open(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if routes.GatesRequest(r) {
				authed.ServeHTTP(w, r)
				return
			}
			opened.ServeHTTP(w, r)
		})
	}
}

// sourceGateOpened counts what the source gate let through without a
// credential: "cert", or "network" where no certificate is required.
var sourceGateOpened = auto.NewCounterVec(prom.CounterOpts{
	Name: "unheaded_auth_source_gate_opened_total",
	Help: "Requests to a source-gated route served without a credential, by what opened it: cert (a client certificate, from a named network) or network (its address alone)",
}, []string{"service", "by"})

// checkSourceGate refuses to start a service whose gate cannot follow its
// settings, and says at start how the gate opens.
func checkSourceGate(cfg ServiceAuthConfig, gate ServiceRoutes) error {
	if cfg.clientCertsErr != nil {
		return fmt.Errorf("auth: %w", cfg.clientCertsErr)
	}
	required, tls := gate.ClientCerts.Mode() == pqtls.CertRequire, pqtls.ServesTLS()
	if len(gate.SourceGated) == 0 {
		if !tls {
			to := "to a network alone"
			if len(gate.AnonymousFrom) == 0 {
				to = "to everybody: AUTH_ANONYMOUS_FROM names no network"
			}
			log.Warn().Str("service", cfg.ServiceName).Strs("routes", gate.ProgramReads).
				Msg("auth: this listener is not TLS, so nobody can show a client certificate: these routes open " + to)
		}
		return nil
	}
	gate.ClientCerts.Announce()
	why := ""
	switch {
	case !required:
		why = "client certificates are not required (" + pqtls.EnvMTLS + "): these routes open to a network alone"
	case len(gate.AnonymousFrom) == 0:
		why = "AUTH_ANONYMOUS_FROM names no network, so no client certificate opens these routes: only a session or a token does"
	case !tls:
		why = "this listener is not TLS, so nobody can show a client certificate: only a session or a token opens these routes"
	default:
		return nil
	}
	log.Warn().Str("service", cfg.ServiceName).Strs("routes", gate.SourceGated).Msg("auth: " + why)
	return nil
}

// writeMethods are what a write role guards wherever no policy is more
// specific.
var writeMethods = []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch}

// ServicePolicies are the roles a service's chain holds a caller to: override
// when given, DefaultServicePolicies(serviceName) otherwise, and after
// either the closing rule, that a write on any path no policy names needs
// admin, operator or service. NewServiceChain enforces exactly these. They
// are exported for the one case where a caller is judged a second time: a
// service that lets a named front speak for a person holds that person to
// the same rules (cmd/zhen-agentd, ZHEN_UI_FRONTS).
func ServicePolicies(serviceName string, override *RBACConfig) RBACConfig {
	cfg := DefaultServicePolicies(serviceName)
	if override != nil {
		cfg = *override
	}
	policies := make([]EndpointPolicy, 0, len(cfg.Policies)+1)
	policies = append(policies, cfg.Policies...)
	policies = append(policies, EndpointPolicy{PathPrefix: "/", Methods: writeMethods,
		RequiredRoles: []string{RoleAdmin, RoleOperator, RoleService}})
	cfg.Policies = policies
	return cfg
}

// NewServiceHandler wraps h with a service's auth: authentication
// (NewServiceAuthenticator: EdDSA service tokens from trust.d checked
// against AUTH_ALLOW_CALLERS, JWKS user tokens, API keys), then RBAC. With
// auth off it returns h unchanged. An error means auth is on but the
// configuration is unusable; the service must refuse to start rather than
// serve open (SetupMiddleware's refuse-everything fallback is for callers
// that cannot exit).
//
// RBAC is routes.RBAC or DefaultServicePolicies, plus one closing rule: a
// write (POST, PUT, DELETE, PATCH) on any path no policy names needs
// admin, operator or service, so a read-only identity cannot write through
// a route outside /api/v1/.
func NewServiceHandler(h http.Handler, cfg ServiceAuthConfig, routes ServiceRoutes) (http.Handler, error) {
	mw, err := NewServiceChain(cfg, routes)
	if err != nil {
		return nil, err
	}
	if mw == nil {
		return h, nil
	}
	return mw(h), nil
}

// authEnabled says, per service, whether its auth chain is on (Kingdom audit
// 2026-12-02, KA-06: east's fronts and Cuirass ran with every route open and
// nothing showed it). ServiceAuthDisabled in
// monitoring/prometheus/rules/compliance.yml reads it.
var authEnabled = auto.NewGaugeVec(prom.GaugeOpts{
	Name: "unheaded_auth_enabled",
	Help: "1 when this service's auth chain is on (AUTH_ENABLED=true), 0 when every route is open",
}, []string{"service"})

func setAuthEnabled(cfg ServiceAuthConfig) {
	on := 0.0
	if cfg.Enabled {
		on = 1
	}
	authEnabled.WithLabelValues(cfg.ServiceName).Set(on)
}

// WarnInertAnonymousFrom logs a warning when AUTH_ANONYMOUS_FROM (or
// routes.AnonymousFrom) is set and auth is off: nothing is gated then, so the
// networks limit nothing, and the setting must not look like protection
// (review 2026-11-15, REV-3). NewServiceChain calls it; a caller that skips
// the chain with auth off calls it itself.
func WarnInertAnonymousFrom(cfg ServiceAuthConfig, routes ServiceRoutes) {
	if cfg.Enabled {
		return
	}
	if len(cfg.AnonymousFrom) > 0 || cfg.anonymousFromErr != nil || len(routes.AnonymousFrom) > 0 {
		log.Warn().Str("service", cfg.ServiceName).
			Msg("auth: AUTH_ANONYMOUS_FROM has no effect with AUTH_ENABLED=false: every route, /metrics among them, is open to every network")
	}
}

// NewServiceChain is NewServiceHandler as a middleware, for callers that
// wrap their handler later: (nil, nil) with auth off, the middleware with
// auth on, or the configuration error.
func NewServiceChain(cfg ServiceAuthConfig, routes ServiceRoutes) (func(http.Handler) http.Handler, error) {
	setAuthEnabled(cfg)
	if !cfg.Enabled {
		WarnInertAnonymousFrom(cfg, routes)
		return nil, nil
	}
	if cfg.anonymousFromErr != nil {
		return nil, cfg.anonymousFromErr
	}
	if cfg.proxiesErr != nil {
		return nil, fmt.Errorf("auth: %w", cfg.proxiesErr)
	}
	audit := routes.Audit
	if audit == nil {
		var err error
		if audit, err = NewServiceAudit(cfg); err != nil {
			return nil, err
		}
	}
	list := append([]Authenticator(nil), routes.Authenticators...)
	a, err := configuredAuthenticator(cfg)
	switch {
	case err == nil:
		list = append(list, a)
	case errors.Is(err, ErrNoCredentials) && len(list) > 0:
		// routes.Authenticators are all this service accepts.
	default:
		return nil, err
	}
	canaries, err := loadCanaries(cfg.CanaryFile)
	if err != nil {
		return nil, err
	}
	// The canary guard stands before every authenticator (ADR-154).
	authed := auditedAuthenticator{newCanaryGuard(&MultiAuthenticator{Authenticators: list}, canaries, cfg.ServiceName, cfg.Proxies, audit), cfg.Proxies, audit}
	authn := SkipAuthPaths(Middleware(authed), "/health", "/ready", "/metrics")
	rbacCfg := ServicePolicies(cfg.ServiceName, routes.RBAC)
	if rbacCfg.AuditFunc == nil {
		rbacCfg.AuditFunc = audit
	}
	rbacCfg.Proxies = cfg.Proxies
	rbac := RBACMiddleware(rbacCfg)

	open := append([]string(nil), routes.OpenPaths...)
	reads := append([]string(nil), routes.OpenReads...)
	gate := programReads(cfg, routes.ProgramReads...)
	gate.SourceGated = append([]string(nil), routes.SourceGated...)
	if len(gate.SourceGated) > 0 {
		gate.AnonymousFrom = append([]netip.Prefix(nil), routes.AnonymousFrom...)
	}
	if err := checkSourceGate(cfg, gate); err != nil {
		return nil, err
	}
	strictAuthn := Middleware(authed) // no SkipAuthPaths: /metrics included
	return func(h http.Handler) http.Handler {
		guarded := authn(rbac(h))
		strict := strictAuthn(rbac(h))
		return httputil.CountUnknownProxies(cfg.ServiceName, cfg.Proxies, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The canary is looked for on every request, open routes and
			// /metrics among them (Kingdom audit 2026-12-02, KA-08): counted
			// and audited here, once; an open route still answers as it
			// would to anyone, so whoever holds the key learns nothing.
			if canaries.match(r) {
				recordCanary(r, cfg.ServiceName, cfg.Proxies, audit)
				r = r.WithContext(context.WithValue(r.Context(), canaryRecordedKey{}, true))
			}
			// A source-gated route that nothing opens always needs a
			// credential. A non-canonical path is never opened below, so it
			// needs one anyway.
			if gate.GatesRequest(r) {
				strict.ServeHTTP(w, r)
				return
			}
			if canonicalPath(r.URL) {
				if underAny(r.URL.Path, open) {
					h.ServeHTTP(w, r)
					return
				}
				if (r.Method == http.MethodGet || r.Method == http.MethodHead) && underAny(r.URL.Path, reads) {
					h.ServeHTTP(w, r)
					return
				}
			}
			guarded.ServeHTTP(w, r)
		}))
	}, nil
}

// underAny reports whether p is one of prefixes or below one ("/" covers
// every path).
func underAny(p string, prefixes []string) bool {
	for _, pre := range prefixes {
		if pre == "/" || p == pre || strings.HasPrefix(p, strings.TrimSuffix(pre, "/")+"/") {
			return true
		}
	}
	return false
}

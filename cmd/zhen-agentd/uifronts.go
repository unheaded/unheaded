// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
)

// A login front that speaks for a person (ADR-114 N5, note of 2026-12-24).
//
// The Zhen web UI used to hand the daemon the person's own token from the
// issuer, so a login lasted as long as that token: 15 minutes. With the
// session kept by the UI's front (cmd/zhen-ui-front, pkg/bff) there is no
// such token after the login. The front signs the person into its own
// service token instead, as the act claim with the person's roles and amr
// (bff.ForwardIdentity), and the app behind it presents that.
//
// For a front named in ZHEN_UI_FRONTS, and for no other caller, the daemon
// takes the call as the person's:
//
//   - the identity every handler sees is the person (subject, roles, amr),
//     so a held call binds to "ui:"+person as it did with the person's own
//     token (RT-03), and one person cannot redeem another's;
//   - the person's roles are held to the same rules as any caller's
//     (auth.ServicePolicies): a reader does not write, a guest gets nothing.
//     The front's service role lends the person nothing, and a claimed
//     "service" role is dropped;
//   - a token of such a front with no person in it is refused: the front
//     never acts in its own name.
//
// What this trusts is the front's key: whoever holds it can speak for any
// person, with any role. That is the trust the front already carries (it
// ends TLS and sees every password typed at it), now also in a key file.
// The list is empty unless a host sets it, and a front on it must also be
// let in by AUTH_ALLOW_CALLERS with its key in the trust directory.
//
// A front is on this list or on ZHEN_REVERT_FRONTS, not both: the revert
// asks the front and the person separately.
//
// A service that names a person is never taken as a plain service. A caller
// that AUTH_ALLOW_CALLERS lets in and that this list does not name (the key
// unset or misspelt) would otherwise run every person's call as itself:
// role service, one principal for all of them, nobody's own roles asked.
// Such a call is refused with 403, the audit trail has it, and one line a
// minute on stderr names the key to set. The one exception is a front in
// ZHEN_REVERT_FRONTS on the revert's own routes, which judge the pair
// themselves. A daemon older than this gate cannot refuse, which is why
// the front asks GET /api/v1/whoami who the daemon takes it for before it
// logs anyone in (cmd/zhen-ui-front, proof.go).
//
// What is on record: every decision about the person is in the auth audit
// trail under the person's name (authenticated, rbac_allowed, rbac_denied),
// with the front that spoke for them in the reason. The chain's own records
// of the same request are the front's, as for any service.
//
// One limit of the order: the chain judges the front's token first, as a
// service, so a path the service role is refused (/api/v1/admin) is refused
// to a person behind a front whatever their role. The daemon has no such
// route.
const envUIFronts = "ZHEN_UI_FRONTS"

// splitFronts reads a list of fronts: commas or spaces.
func splitFronts(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

// uiFrontsFromEnv reads ZHEN_UI_FRONTS. A list that cannot work is an
// error, and the daemon does not start: a name that is no service identity,
// auth off, a front the caller allowlist keeps out, or one that is also a
// revert front.
func uiFrontsFromEnv(getenv func(string) string, authOn bool, allowCallers []string) ([]string, error) {
	fronts := splitFronts(getenv(envUIFronts))
	if len(fronts) == 0 {
		return nil, nil
	}
	if !authOn {
		return nil, fmt.Errorf("%s names fronts and the listener runs with -no-auth: a front is known by its service token, which nothing would check", envUIFronts)
	}
	revert := splitFronts(getenv(envRevertFronts))
	for _, f := range fronts {
		switch {
		case !auth.ValidKeyName(f):
			return nil, fmt.Errorf("%s: %q is not a service identity", envUIFronts, f)
		case !slices.Contains(allowCallers, f):
			return nil, fmt.Errorf("%s names %s, which AUTH_ALLOW_CALLERS does not let in: add it there, with its .pub in the trust directory", envUIFronts, f)
		case slices.Contains(revert, f):
			return nil, fmt.Errorf("%s and %s both name %s: a front speaks for a person on every call or vouches for one at a revert, not both", envUIFronts, envRevertFronts, f)
		}
	}
	return fronts, nil
}

// gateWarn is where the gate tells the operator what to set: stderr, so the
// journal. A variable so a test can read it.
var gateWarn = func(line string) { fmt.Fprintln(os.Stderr, line) }

// gateWarnEvery bounds the line to one a minute per caller: a page that
// polls must not fill the journal.
const gateWarnEvery = time.Minute

// The two results of an audit record, as pkg/auth writes them.
const (
	auditAllowed = "allowed"
	auditDenied  = "denied"
)

// personGate stands between the auth chain and the handlers.
type personGate struct {
	service string
	ui      []string
	revert  []string
	audit   func(auth.AuditEvent)
	now     func() time.Time
	proxies httputil.Proxies // whom the records believe about a client

	mu     sync.Mutex
	warned map[string]time.Time
}

// newPersonGate is the gate for the fronts that speak for a person (ui) and
// the fronts of the API revert. audit is the chain's own trail; nil keeps
// no record (tests of the gate alone).
func newPersonGate(service string, ui, revert []string, audit func(auth.AuditEvent)) *personGate {
	if audit == nil {
		audit = func(auth.AuditEvent) {}
	}
	return &personGate{service: service, ui: ui, revert: revert, audit: audit, now: time.Now, warned: map[string]time.Time{}}
}

// event is an audit record of r.
func gateEvent(r *http.Request, proxies httputil.Proxies, kind, result, subject, reason string) auth.AuditEvent {
	from := httputil.ClientAddr(r, proxies)
	status := 0
	if result == auditDenied {
		status = http.StatusForbidden // the gate has no other refusal
	}
	return auth.AuditEvent{Status: status, EventType: kind, Result: result, Subject: subject, Endpoint: r.URL.Path, Method: r.Method,
		IP: from.Peer, Client: from.Client, Via: string(from.Via), Reason: reason}
}

// via names the front in a record's reason.
func via(front, reason string) string {
	if reason == "" {
		return "via " + front
	}
	return reason + "; via " + front
}

// frontPerson turns a named front's identity into the person it speaks
// for. It runs behind the auth chain, which has verified the front's token.
type frontPerson struct {
	audit   func(auth.AuditEvent)
	proxies httputil.Proxies
}

func (p frontPerson) record(e auth.AuditEvent) {
	if p.audit != nil {
		p.audit(e)
	}
}

func (p frontPerson) Authenticate(_ context.Context, r *http.Request) (*auth.Identity, error) {
	front := auth.IdentityFromContext(r.Context())
	if front == nil {
		return nil, auth.ErrUnauthenticated
	}
	person := front.Extra["act"]
	if person == "" {
		p.record(gateEvent(r, p.proxies, auth.AuditUnauthorized, auditDenied, front.Subject, "named in "+envUIFronts+" and its token names no person"))
		return nil, fmt.Errorf("%w: %s is named in %s and its token names no person", auth.ErrForbidden, front.Subject, envUIFronts)
	}
	var roles []string
	for _, role := range strings.Split(front.Extra["act_roles"], ",") {
		// A person is not a service, whatever the front says.
		if role != "" && role != auth.RoleService && !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	extra := map[string]string{"auth_method": "front", "front": front.Subject}
	if amr := front.Extra["act_amr"]; amr != "" {
		extra["amr"] = amr
	}
	p.record(gateEvent(r, p.proxies, auth.AuditAuthenticated, auditAllowed, person, via(front.Subject, "")))
	return &auth.Identity{Subject: person, Roles: roles, Extra: extra}, nil
}

// underRevert reports whether a request path is one of the API revert's,
// once dot segments are gone.
func underRevert(p string) bool {
	return strings.HasPrefix(path.Clean("/"+p)+"/", revertCallPrefix)
}

// refuse answers a service that names a person and is not named here.
func (g *personGate) refuse(w http.ResponseWriter, r *http.Request, caller string) {
	g.audit(gateEvent(r, g.proxies, auth.AuditUnauthorized, auditDenied, caller,
		"its token names a person (act) and it is not in "+envUIFronts))
	g.mu.Lock()
	now := g.now()
	last, seen := g.warned[caller]
	say := !seen || now.Sub(last) >= gateWarnEvery
	if say {
		g.warned[caller] = now
	}
	g.mu.Unlock()
	if say {
		gateWarn(fmt.Sprintf("zhen-agentd: refused (403): %s's token names a person (act) and %s is not named in %s; "+
			"if it is the web UI's front and may speak for the people it logs in, set %s=%s (it is already in AUTH_ALLOW_CALLERS). "+
			"A service that names a person is never served as itself",
			caller, caller, envUIFronts, envUIFronts, caller))
	}
	writeJSONError(w, http.StatusForbidden, "a service token that names a person is taken only from a front named in %s", envUIFronts)
}

// wrap puts the gate in front of next. A call by a front named in ui goes
// on as the person in its token, judged by that person's roles and
// recorded under that person's name. A service that names no person, and
// every caller that is no service, passes as it came. A service that names
// a person and is not named is refused, but for a revert front on the
// revert's routes.
func (g *personGate) wrap(next http.Handler) http.Handler {
	persons := make(map[string]http.Handler, len(g.ui))
	for _, front := range g.ui {
		rules := auth.ServicePolicies(g.service, nil)
		rules.AuditFunc = func(e auth.AuditEvent) {
			e.Reason = via(front, e.Reason)
			g.audit(e)
		}
		persons[front] = auth.Middleware(frontPerson{audit: g.audit, proxies: g.proxies})(auth.RBACMiddleware(rules)(next))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ServiceSubject: only an identity proved by a service's own key.
		// A person or an API key that carries a front's name is no front.
		id := auth.IdentityFromContext(r.Context())
		caller := id.ServiceSubject()
		person, named := persons[caller]
		switch {
		case caller == "":
			next.ServeHTTP(w, r)
		case named:
			person.ServeHTTP(w, r)
		case id.Extra["act"] == "":
			next.ServeHTTP(w, r)
		case slices.Contains(g.revert, caller) && underRevert(r.URL.Path):
			next.ServeHTTP(w, r)
		default:
			g.refuse(w, r, caller)
		}
	})
}

// listenerChain is listenerAuth with the person gate behind it: what the
// listener's handlers sit behind. It also returns the fronts named. With
// auth on the gate is always there, a front named or not: it is what
// refuses a service that names a person and is not named.
func listenerChain(cfg auth.ServiceAuthConfig, noAuth bool, host string, getenv func(string) string) (func(http.Handler) http.Handler, []string, error) {
	// One trail for the chain and the gate, through one writer.
	var audit func(auth.AuditEvent)
	if cfg.Enabled && !noAuth {
		a, err := auth.NewServiceAudit(cfg)
		if err != nil {
			return nil, nil, err
		}
		audit = a
	}
	mw, err := listenerAuthWith(cfg, noAuth, host, audit)
	if err != nil {
		return nil, nil, err
	}
	fronts, err := uiFrontsFromEnv(getenv, mw != nil, cfg.AllowCallers)
	if err != nil {
		return nil, nil, err
	}
	if mw == nil {
		return nil, nil, nil
	}
	gate := newPersonGate(cfg.ServiceName, fronts, splitFronts(getenv(envRevertFronts)), audit)
	gate.proxies = cfg.Proxies
	return func(h http.Handler) http.Handler { return mw(gate.wrap(h)) }, fronts, nil
}

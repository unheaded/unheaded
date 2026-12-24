// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"unheaded/pkg/auth"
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
// By default act is a note and grants nothing (ADR-103). For a front named
// in ZHEN_UI_FRONTS, and for no other caller, the daemon takes the call as
// the person's:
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
const envUIFronts = "ZHEN_UI_FRONTS"

// uiFrontsFromEnv reads ZHEN_UI_FRONTS (commas or spaces). A list that
// cannot work is an error, and the daemon does not start: a name that is no
// service identity, auth off, a front the caller allowlist keeps out, or
// one that is also a revert front.
func uiFrontsFromEnv(getenv func(string) string, authOn bool, allowCallers []string) ([]string, error) {
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
	}
	fronts := split(getenv(envUIFronts))
	if len(fronts) == 0 {
		return nil, nil
	}
	if !authOn {
		return nil, fmt.Errorf("%s names fronts and the listener runs with -no-auth: a front is known by its service token, which nothing would check", envUIFronts)
	}
	revert := split(getenv(envRevertFronts))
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

// frontPerson turns a named front's identity into the person it speaks
// for. It runs behind the auth chain, which has verified the front's token.
type frontPerson struct{}

func (frontPerson) Authenticate(_ context.Context, r *http.Request) (*auth.Identity, error) {
	front := auth.IdentityFromContext(r.Context())
	if front == nil {
		return nil, auth.ErrUnauthenticated
	}
	person := front.Extra["act"]
	if person == "" {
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
	return &auth.Identity{Subject: person, Roles: roles, Extra: extra}, nil
}

// personGate stands between the auth chain and the handlers. A call by a
// front named in fronts goes on as the person in its token, judged by that
// person's roles; every other call passes as it came.
func personGate(serviceName string, fronts []string) func(http.Handler) http.Handler {
	asPerson := auth.Middleware(frontPerson{})
	rules := auth.RBACMiddleware(auth.ServicePolicies(serviceName, nil))
	return func(next http.Handler) http.Handler {
		person := asPerson(rules(next))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// ServiceSubject: only an identity proved by a service's own
			// key. A person or an API key that carries a front's name is
			// not a front.
			id := auth.IdentityFromContext(r.Context())
			if id == nil || !slices.Contains(fronts, id.ServiceSubject()) {
				next.ServeHTTP(w, r)
				return
			}
			person.ServeHTTP(w, r)
		})
	}
}

// listenerChain is listenerAuth with the person gate behind it: what the
// listener's handlers sit behind. It also returns the fronts named.
func listenerChain(cfg auth.ServiceAuthConfig, noAuth bool, host string, getenv func(string) string) (func(http.Handler) http.Handler, []string, error) {
	mw, err := listenerAuth(cfg, noAuth, host)
	if err != nil {
		return nil, nil, err
	}
	fronts, err := uiFrontsFromEnv(getenv, mw != nil, cfg.AllowCallers)
	if err != nil {
		return nil, nil, err
	}
	if len(fronts) == 0 {
		return mw, nil, nil
	}
	gate := personGate(cfg.ServiceName, fronts)
	return func(h http.Handler) http.Handler { return mw(gate(h)) }, fronts, nil
}

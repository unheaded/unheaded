// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/bff"
)

const (
	uiFront    = "zhen-ui-front"
	otherFront = "dashboard-backend"
)

// frontWorld is zhen-agentd's real auth chain with two fronts let in, the
// person gate behind it, and a handler that records who the daemon took
// the caller for.
type frontWorld struct {
	t    *testing.T
	keys *authtest.Fixture
	h    http.Handler
	seen *auth.Identity
	who  string // requestPrincipal of the last request served
	hits int
}

func newFrontWorld(t *testing.T, fronts ...string) *frontWorld {
	t.Helper()
	w := &frontWorld{t: t, keys: authtest.New(t, "zhen-agentd", uiFront, otherFront)}
	cfg := w.keys.Config("zhen-agentd", uiFront, otherFront)
	// As main builds it: the chain, and the gate behind it from the
	// environment.
	mw, named, err := listenerChain(cfg, false, "127.0.0.1", func(k string) string {
		if k == envUIFronts {
			return strings.Join(fronts, ",")
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(named) != len(fronts) {
		t.Fatalf("fronts named %v, want %v", named, fronts)
	}
	inner := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.hits++
		w.seen = auth.IdentityFromContext(r.Context())
		w.who = requestPrincipal(r)
		rw.WriteHeader(http.StatusNoContent)
	})
	w.h = mw(inner)
	return w
}

// The daemon does not start on a list that cannot work.
func TestListenerChain_RefusesAListThatCannotWork(t *testing.T) {
	keys := authtest.New(t, "zhen-agentd", uiFront)
	named := func(string) string { return uiFront }
	if _, _, err := listenerChain(keys.Config("zhen-agentd", "unheaded-cli"), false, "127.0.0.1", named); err == nil || !strings.Contains(err.Error(), "AUTH_ALLOW_CALLERS") {
		t.Fatalf("a front the allowlist keeps out: %v", err)
	}
	if _, _, err := listenerChain(auth.ServiceAuthConfig{}, true, "127.0.0.1", named); err == nil || !strings.Contains(err.Error(), envUIFronts) {
		t.Fatalf("fronts named with -no-auth: %v", err)
	}
	// A configuration listenerAuth refuses is still refused first.
	if _, _, err := listenerChain(auth.ServiceAuthConfig{}, false, "127.0.0.1", func(string) string { return "" }); err == nil {
		t.Fatal("no credential and no -no-auth was accepted")
	}
}

// token is a service token of front for zhen-agentd; user "" leaves act out.
func (w *frontWorld) token(front, user string, roles, amr []string) string {
	w.t.Helper()
	var opts []auth.MintOption
	if user != "" {
		opts = append(opts, auth.WithActor(user), auth.WithActorFactors(roles, amr))
	}
	h, err := w.keys.Minter(front).AuthorizationHeader("zhen-agentd", opts...)
	if err != nil {
		w.t.Fatal(err)
	}
	return h
}

func (w *frontWorld) do(method, path, authz string) int {
	w.t.Helper()
	w.seen, w.who = nil, ""
	req := httptest.NewRequest(method, path, nil)
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, req)
	return rec.Code
}

// A front named in ZHEN_UI_FRONTS speaks for the person in its token: the
// daemon takes the call as that person's, with that person's roles, so a
// held call binds to them and not to the front (RT-03).
func TestPersonGate_ANamedFrontSpeaksForThePerson(t *testing.T) {
	w := newFrontWorld(t, uiFront)
	tok := w.token(uiFront, "dev", []string{"operator"}, []string{"pwd", "hwk"})

	if code := w.do(http.MethodPost, "/api/v1/agent/ask", tok); code != http.StatusNoContent {
		t.Fatalf("an operator's POST through the front: %d", code)
	}
	if w.who != "ui:dev" {
		t.Fatalf("principal %q, want ui:dev", w.who)
	}
	if w.seen.Subject != "dev" || len(w.seen.Roles) != 1 || w.seen.Roles[0] != auth.RoleOperator {
		t.Fatalf("identity %+v", w.seen)
	}
	if w.seen.Extra["auth_method"] != "front" || w.seen.Extra["front"] != uiFront || w.seen.Extra["amr"] != "pwd,hwk" {
		t.Fatalf("identity extra %v", w.seen.Extra)
	}
	// It is no longer a service's own identity: nothing downstream may
	// take the person for the front, or for any service.
	if w.seen.ServiceSubject() != "" || w.seen.HasRole(auth.RoleService) {
		t.Fatalf("the person still counts as a service: %+v", w.seen)
	}
}

// The seam itself: what cmd/zhen-ui-front puts on a proxied request
// (bff.ForwardIdentity), presented by the app as its bearer, is taken here
// as that person.
func TestPersonGate_TakesWhatTheFrontForwards(t *testing.T) {
	w := newFrontWorld(t, uiFront)
	proxied := httptest.NewRequest(http.MethodPost, "http://app.invalid/api/v1/query", nil)
	session := &auth.Identity{Subject: "dev", Roles: []string{"viewer"}, Extra: map[string]string{"auth_method": "session", "amr": "pwd"}}
	if err := bff.ForwardIdentity(proxied, session, w.keys.Minter(uiFront), "zhen-agentd"); err != nil {
		t.Fatal(err)
	}
	bearer := "Bearer " + proxied.Header.Get(bff.HeaderForwardedToken)
	if code := w.do(http.MethodGet, "/api/v1/whoami", bearer); code != http.StatusNoContent {
		t.Fatalf("a viewer's read with the forwarded token: %d", code)
	}
	if w.who != "ui:dev" || len(w.seen.Roles) != 1 || w.seen.Roles[0] != "viewer" || w.seen.Extra["amr"] != "pwd" {
		t.Fatalf("taken as %q %+v", w.who, w.seen)
	}
	if code := w.do(http.MethodPost, "/api/v1/agent/ask", bearer); code != http.StatusForbidden {
		t.Fatalf("a viewer's write with the forwarded token: %d, want 403", code)
	}
}

// The person's roles decide, by the rules every other caller is held to: a
// reader reads and does not write; a guest and a person with no role get
// nothing. The front's own service role lends the person nothing.
func TestPersonGate_ThePersonsRolesDecide(t *testing.T) {
	w := newFrontWorld(t, uiFront)
	for _, c := range []struct {
		name         string
		roles        []string
		method, path string
		want         int
	}{
		{"a viewer reads", []string{"viewer"}, http.MethodGet, "/api/v1/whoami", http.StatusNoContent},
		{"a viewer does not write", []string{"viewer"}, http.MethodPost, "/api/v1/agent/ask", http.StatusForbidden},
		{"an observer does not write", []string{"observer"}, http.MethodPost, "/api/v1/tool/exec", http.StatusForbidden},
		{"an observer does not write outside /api/v1", []string{"observer"}, http.MethodDelete, "/elsewhere", http.StatusForbidden},
		{"an admin writes", []string{"admin"}, http.MethodPost, "/api/v1/agent/ask", http.StatusNoContent},
		{"an operator is no admin", []string{"operator"}, http.MethodGet, "/api/v1/admin/x", http.StatusForbidden},
		{"a guest gets nothing", []string{"guest"}, http.MethodGet, "/api/v1/whoami", http.StatusForbidden},
		{"no role gets nothing", nil, http.MethodGet, "/api/v1/whoami", http.StatusForbidden},
		{"a claimed service role is not a person's", []string{"service"}, http.MethodPost, "/api/v1/agent/ask", http.StatusForbidden},
		{"nor does it read", []string{"service"}, http.MethodGet, "/api/v1/whoami", http.StatusForbidden},
	} {
		before := w.hits
		got := w.do(c.method, c.path, w.token(uiFront, "dev", c.roles, []string{"pwd"}))
		if got != c.want {
			t.Errorf("%s: %s %s: %d, want %d", c.name, c.method, c.path, got, c.want)
		}
		if c.want == http.StatusForbidden && w.hits != before {
			t.Errorf("%s: refused and served all the same", c.name)
		}
	}
	// service beside a real role: the real one stays, service goes.
	if code := w.do(http.MethodPost, "/api/v1/agent/ask", w.token(uiFront, "dev", []string{"service", "operator"}, nil)); code != http.StatusNoContent {
		t.Fatalf("operator beside service: %d", code)
	}
	if len(w.seen.Roles) != 1 || w.seen.Roles[0] != auth.RoleOperator {
		t.Fatalf("roles %v, want operator alone", w.seen.Roles)
	}
}

// A named front never acts in its own name: its token without a person is
// refused, where any other service's would be served as that service.
func TestPersonGate_ANamedFrontIsNobodyByItself(t *testing.T) {
	w := newFrontWorld(t, uiFront)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		before := w.hits
		if code := w.do(method, "/api/v1/whoami", w.token(uiFront, "", nil, nil)); code != http.StatusForbidden || w.hits != before {
			t.Errorf("%s by the front with no person: %d (served: %t), want 403", method, code, w.hits != before)
		}
	}
	// The probes stay open to it as to everyone.
	if code := w.do(http.MethodGet, "/health", ""); code != http.StatusNoContent {
		t.Errorf("/health: %d", code)
	}
}

// Everyone else is who they were. A service that is not named keeps its own
// name whatever its token says of a person (act is a note, ADR-103), and
// with no front named the gate changes nothing at all.
func TestPersonGate_OthersAreUntouched(t *testing.T) {
	w := newFrontWorld(t, uiFront)
	if code := w.do(http.MethodPost, "/api/v1/agent/ask", w.token(otherFront, "dev", []string{"viewer"}, nil)); code != http.StatusNoContent {
		t.Fatalf("a service not named in the list: %d", code)
	}
	if w.who != "ui:"+otherFront || w.seen.Extra["act"] != "dev" || !w.seen.HasRole(auth.RoleService) {
		t.Fatalf("a service not named became %q (%+v)", w.who, w.seen)
	}
	if code := w.do(http.MethodGet, "/api/v1/whoami", ""); code != http.StatusUnauthorized {
		t.Fatalf("no credential: %d", code)
	}

	off := newFrontWorld(t)
	if code := off.do(http.MethodPost, "/api/v1/agent/ask", off.token(uiFront, "dev", []string{"viewer"}, nil)); code != http.StatusNoContent {
		t.Fatalf("with no front named: %d", code)
	}
	if off.who != "ui:"+uiFront {
		t.Fatalf("with no front named the front's call became %q", off.who)
	}
}

// Only a service's own key makes a front. A person or an API key that
// happens to carry the front's name is not one.
func TestPersonGate_OnlyAServiceKeyMakesAFront(t *testing.T) {
	inner := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if got := requestPrincipal(r); got != "ui:"+uiFront {
			t.Errorf("principal %q", got)
		}
		rw.WriteHeader(http.StatusNoContent)
	})
	h := auth.Middleware(fixedID{&auth.Identity{Subject: uiFront, Roles: []string{"operator"},
		Extra: map[string]string{"auth_method": "oidc", "act": "root", "act_roles": "admin"}}})(personGate("zhen-agentd", []string{uiFront})(inner))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agent/ask", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("a user called %s: %d", uiFront, rec.Code)
	}
}

// The refusal of a front with no person is its own rule, not a side effect
// of a nameless identity holding no role.
func TestFrontPerson_NoPersonIsForbidden(t *testing.T) {
	var got error
	inner := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, got = frontPerson{}.Authenticate(r.Context(), r)
	})
	front := &auth.Identity{Subject: uiFront, Roles: []string{auth.RoleService}, Extra: map[string]string{"auth_method": "eddsa"}}
	auth.Middleware(fixedID{front})(inner).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil))
	if !errors.Is(got, auth.ErrForbidden) {
		t.Fatalf("a front's token with no person: %v, want ErrForbidden", got)
	}
	// And with nothing verified in front of it, it vouches for nobody.
	if _, err := (frontPerson{}).Authenticate(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil)); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("no identity in the context: %v, want ErrUnauthenticated", err)
	}
}

type fixedID struct{ id *auth.Identity }

func (f fixedID) Authenticate(context.Context, *http.Request) (*auth.Identity, error) {
	return f.id, nil
}

func TestUIFrontsFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	allow := []string{"unheaded-cli", uiFront}

	got, err := uiFrontsFromEnv(env(nil), true, allow)
	if err != nil || len(got) != 0 {
		t.Fatalf("unset: %v %v", got, err)
	}
	got, err = uiFrontsFromEnv(env(map[string]string{envUIFronts: " zhen-ui-front , "}), true, allow)
	if err != nil || len(got) != 1 || got[0] != uiFront {
		t.Fatalf("one front: %v %v", got, err)
	}
	for name, c := range map[string]struct {
		env    map[string]string
		authOn bool
		allow  []string
		want   string
	}{
		"not an identity name": {map[string]string{envUIFronts: "Zhen/UI"}, true, allow, "not a service identity"},
		"auth off":             {map[string]string{envUIFronts: uiFront}, false, allow, "-no-auth"},
		"not let in":           {map[string]string{envUIFronts: uiFront}, true, []string{"unheaded-cli"}, "AUTH_ALLOW_CALLERS"},
		"also a revert front":  {map[string]string{envUIFronts: uiFront, envRevertFronts: "dashboard-backend," + uiFront}, true, allow, envRevertFronts},
	} {
		if _, err := uiFrontsFromEnv(env(c.env), c.authOn, c.allow); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal naming %q", name, err, c.want)
		}
	}
}

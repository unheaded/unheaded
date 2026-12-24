// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	t     *testing.T
	keys  *authtest.Fixture
	h     http.Handler
	seen  *auth.Identity
	who   string // requestPrincipal of the last request served
	hits  int
	real  http.Handler // the daemon's own whoami behind the same chain
	audit string       // AUTH_AUDIT_LOG
	warns []string     // what the gate said on stderr
}

func newFrontWorld(t *testing.T, fronts ...string) *frontWorld {
	return newFrontWorldWith(t, fronts, nil)
}

// auditLines are the auth audit log's records about subject.
func (w *frontWorld) auditLines(subject string) []auth.AuditEvent {
	w.t.Helper()
	raw, err := os.ReadFile(w.audit)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []auth.AuditEvent
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var e auth.AuditEvent
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			w.t.Fatalf("audit line %q: %v", line, err)
		}
		if e.Subject == subject {
			out = append(out, e)
		}
	}
	return out
}

func newFrontWorldWith(t *testing.T, fronts, revert []string) *frontWorld {
	t.Helper()
	w := &frontWorld{t: t, keys: authtest.New(t, "zhen-agentd", uiFront, otherFront), audit: filepath.Join(t.TempDir(), "auth-audit.log")}
	cfg := w.keys.Config("zhen-agentd", uiFront, otherFront)
	cfg.AuditLog = w.audit
	old := gateWarn
	gateWarn = func(line string) { w.warns = append(w.warns, line) }
	t.Cleanup(func() { gateWarn = old })
	// As main builds it: the chain, and the gate behind it from the
	// environment.
	mw, named, err := listenerChain(cfg, false, "127.0.0.1", func(k string) string {
		switch k {
		case envUIFronts:
			return strings.Join(fronts, ",")
		case envRevertFronts:
			return strings.Join(revert, ",")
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
	w.real = mw(http.HandlerFunc((&server{}).handleWhoami))
	return w
}

// main itself builds the chain with the gate behind it (listenerChain, not
// listenerAuth alone): the real binary exits 2 on a list that cannot work,
// which only the gate's builder knows how to refuse. Runs main in a child
// process (this test binary re-executed), as the unauthenticated-start test
// does; the child opens nothing before it exits.
func TestMain_BuildsTheChainWithTheGate(t *testing.T) {
	if os.Getenv("ZHEN_AGENTD_GATE_CHILD") == "1" {
		flag.CommandLine = flag.NewFlagSet("zhen-agentd", flag.ExitOnError)
		os.Args = append([]string{"zhen-agentd"}, strings.Fields(os.Getenv("ZHEN_AGENTD_MAIN_ARGS"))...)
		main()
		return
	}
	var env []string
	for _, kv := range os.Environ() {
		// No setting of this host's daemon, and no Well, reaches the child.
		if !strings.HasPrefix(kv, "AUTH_") && !strings.HasPrefix(kv, "ZHEN_") && !strings.HasPrefix(kv, "WELL_") {
			env = append(env, kv)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMain_BuildsTheChainWithTheGate$") // #nosec G204 -- re-executes this test binary
	cmd.Env = append(env, "ZHEN_AGENTD_GATE_CHILD=1", "ZHEN_AGENTD_MAIN_ARGS=-port 1 -project-root "+t.TempDir(),
		"AUTH_ENABLED=true", "AUTH_API_KEYS=k", "AUTH_ALLOW_CALLERS=unheaded-cli", envUIFronts+"="+uiFront)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		t.Fatalf("a front named and not let in: exit %v, want 2\n%s", err, out)
	}
	if !strings.Contains(string(out), envUIFronts+" names "+uiFront) || !strings.Contains(string(out), "AUTH_ALLOW_CALLERS") {
		t.Fatalf("the refusal does not say what is wrong:\n%s", out)
	}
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

// A service that names a person is never taken as a plain service. Allowed
// in by AUTH_ALLOW_CALLERS but not named in ZHEN_UI_FRONTS (the key unset or
// misspelt on a host), its call would otherwise run as the service itself:
// role service, one principal for every person, the person's own roles
// never asked. It is refused, and the daemon says which key to set.
func TestPersonGate_AServiceThatNamesAPersonIsNamedOrRefused(t *testing.T) {
	// One world at a time: each takes the gate's stderr line for itself.
	for name, make := range map[string]func() *frontWorld{
		"no front named at all":   func() *frontWorld { return newFrontWorld(t) },
		"another front is named":  func() *frontWorld { return newFrontWorld(t, otherFront) },
		"named for reverts alone": func() *frontWorld { return newFrontWorldWith(t, nil, []string{uiFront}) },
	} {
		w := make()
		for _, c := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/agent/ask"}, {http.MethodGet, "/api/v1/whoami"}, {http.MethodPost, "/api/v1/tool/exec"},
		} {
			before := w.hits
			code := w.do(c.method, c.path, w.token(uiFront, "dev", []string{"admin"}, []string{"pwd"}))
			if code != http.StatusForbidden || w.hits != before {
				t.Errorf("%s: %s %s by a front that names a person and is not in %s: %d (served: %t), want 403",
					name, c.method, c.path, envUIFronts, code, w.hits != before)
			}
		}
		// One line for the operator, however many calls: it names the
		// caller and the key.
		if len(w.warns) != 1 || !strings.Contains(w.warns[0], uiFront) || !strings.Contains(w.warns[0], envUIFronts+"="+uiFront) {
			t.Errorf("%s: what the daemon said: %q, want one line naming %s=%s", name, w.warns, envUIFronts, uiFront)
		}
		// And the audit trail has each refusal, under the front's name.
		denied := 0
		for _, e := range w.auditLines(uiFront) {
			if e.Result == "denied" && strings.Contains(e.Reason, envUIFronts) {
				denied++
			}
		}
		if denied != 3 {
			t.Errorf("%s: %d audit records of the refusal, want 3: %+v", name, denied, w.auditLines(uiFront))
		}
	}
}

// Everyone who names no person is who they were: a plain service token is
// that service, named front or not, and no credential is still 401.
func TestPersonGate_APlainServiceIsUntouched(t *testing.T) {
	for name, fronts := range map[string][]string{"a front named": {uiFront}, "none named": nil} {
		w := newFrontWorld(t, fronts...)
		if code := w.do(http.MethodPost, "/api/v1/agent/ask", w.token(otherFront, "", nil, nil)); code != http.StatusNoContent {
			t.Fatalf("%s: a plain service token: %d", name, code)
		}
		if w.who != "ui:"+otherFront || !w.seen.HasRole(auth.RoleService) || w.seen.ServiceSubject() != otherFront {
			t.Fatalf("%s: a plain service became %q (%+v)", name, w.who, w.seen)
		}
		if code := w.do(http.MethodGet, "/api/v1/whoami", ""); code != http.StatusUnauthorized {
			t.Fatalf("%s: no credential: %d", name, code)
		}
		if len(w.warns) != 0 {
			t.Errorf("%s: the gate complained about a plain service: %q", name, w.warns)
		}
	}
}

// The API revert is the one other place a service names a person: a front
// in ZHEN_REVERT_FRONTS reaches the revert's two routes with its act claim
// (the revert judges the pair itself), and nothing else.
func TestPersonGate_ARevertFrontNamesAPersonAtTheRevertOnly(t *testing.T) {
	w := newFrontWorldWith(t, []string{uiFront}, []string{otherFront})
	tok := w.token(otherFront, "root", []string{"admin"}, []string{"pwd", "hwk"})
	if code := w.do(http.MethodGet, revertCallPrefix+"7/revert-challenge", tok); code != http.StatusNoContent {
		t.Fatalf("a revert front at the revert: %d", code)
	}
	if w.seen.ServiceSubject() != otherFront || w.seen.Extra["act"] != "root" || w.seen.Extra["act_amr"] != "pwd,hwk" {
		t.Fatalf("the revert no longer gets the front and its act claim: %+v", w.seen)
	}
	// The routes are the revert fronts', not every caller's: another service
	// that names a person is refused there as anywhere.
	other := newFrontWorldWith(t, []string{uiFront}, nil)
	if code := other.do(http.MethodGet, revertCallPrefix+"7/revert-challenge", other.token(otherFront, "root", []string{"admin"}, []string{"pwd", "hwk"})); code != http.StatusForbidden || other.hits != 0 {
		t.Errorf("a service that is no revert front, naming a person at the revert: %d (served: %t), want 403", code, other.hits != 0)
	}
	for _, target := range []string{"/api/v1/agent/ask", "/api/v1/tool/exec", revertCallPrefix + "../../agent/ask", "/api/v1/executor/actionsX"} {
		before := w.hits
		if code := w.do(http.MethodPost, target, tok); code != http.StatusForbidden || w.hits != before {
			t.Errorf("a revert front naming a person at %s: %d (served: %t), want 403", target, code, w.hits != before)
		}
	}
}

// What the person was allowed and refused is on record under the person's
// name, with the front that spoke for them: the daemon's audit trail of a
// person is not the front's.
func TestPersonGate_ThePersonIsInTheAuditTrail(t *testing.T) {
	w := newFrontWorld(t, uiFront)
	viewer := w.token(uiFront, "mallory", []string{"viewer"}, []string{"pwd"})
	if code := w.do(http.MethodPost, "/api/v1/tool/exec", viewer); code != http.StatusForbidden {
		t.Fatalf("a viewer's write: %d", code)
	}
	if code := w.do(http.MethodGet, "/api/v1/whoami", viewer); code != http.StatusNoContent {
		t.Fatalf("a viewer's read: %d", code)
	}
	var denied, allowed, authenticated int
	for _, e := range w.auditLines("mallory") {
		if !strings.Contains(e.Reason, uiFront) {
			t.Errorf("a record of the person does not name the front that spoke for them: %+v", e)
		}
		switch {
		case e.EventType == auth.AuditRBACDenied && e.Result == "denied" && e.Method == http.MethodPost && e.Endpoint == "/api/v1/tool/exec":
			denied++
		case e.EventType == auth.AuditRBACAllowed && e.Result == "allowed" && e.Endpoint == "/api/v1/whoami":
			allowed++
		case e.EventType == auth.AuditAuthenticated && e.Result == "allowed":
			authenticated++
		}
	}
	if denied != 1 || allowed != 1 || authenticated != 2 {
		t.Fatalf("mallory in the audit trail: %d denied, %d allowed, %d authenticated; want 1, 1, 2: %+v", denied, allowed, authenticated, w.auditLines("mallory"))
	}
	// A named front with no person: refused, and on record as the front's.
	if code := w.do(http.MethodGet, "/api/v1/whoami", w.token(uiFront, "", nil, nil)); code != http.StatusForbidden {
		t.Fatalf("the front alone: %d", code)
	}
	found := false
	for _, e := range w.auditLines(uiFront) {
		if e.Result == "denied" && strings.Contains(e.Reason, "names no person") {
			found = true
		}
	}
	if !found {
		t.Errorf("the refusal of a named front with no person is not in the audit trail: %+v", w.auditLines(uiFront))
	}
}

// What cmd/zhen-ui-front asks before it lets anyone log in: GET whoami with
// a token that names a person. Named, the daemon answers with that person;
// not named, it refuses. (A daemon older than this gate answers 200 with
// the front's own name, which is what the front's check exists to catch.)
func TestWhoami_AnswersThePersonAFrontNames(t *testing.T) {
	ask := func(w *frontWorld) (int, whoamiResponse) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.Header.Set("Authorization", w.token(uiFront, "front-probe", []string{"viewer"}, nil))
		rec := httptest.NewRecorder()
		w.real.ServeHTTP(rec, req)
		var out whoamiResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code, who := ask(newFrontWorld(t, uiFront))
	if code != http.StatusOK || who.Subject != "front-probe" || who.Principal != "ui:front-probe" || len(who.Roles) != 1 || who.Roles[0] != "viewer" {
		t.Fatalf("named: %d %+v, want the person", code, who)
	}
	if code, who := ask(newFrontWorld(t)); code != http.StatusForbidden || who.Subject != "" {
		t.Fatalf("not named: %d %+v, want 403 and nobody", code, who)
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
		Extra: map[string]string{"auth_method": "oidc", "act": "root", "act_roles": "admin"}}})(newPersonGate("zhen-agentd", []string{uiFront}, nil, nil).wrap(inner))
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

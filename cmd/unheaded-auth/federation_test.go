// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Steps 87, 92 and 93: sign in with the adopter's provider at
// the issuer's page, inside an authorization request from a front.

type fedRig struct {
	*codeRig
	idps  map[string]*fakeidp.IDP
	mem   *identity.MemStore
	down  *switchable
	store *identity.Cached
}

// switchable answers ErrWellDown while down. raced, when set, is the issuer
// another process binds a row to between this one's read and its write.
type switchable struct {
	identity.Store
	down  bool
	raced string
	// unrecorded: the login's own write does not reach the Well.
	unrecorded bool
}

func (s *switchable) Lookup(ctx context.Context, p, sub string) (identity.User, error) {
	if s.down {
		return identity.User{}, identity.ErrWellDown
	}
	return s.Store.Lookup(ctx, p, sub)
}

func (s *switchable) ByName(ctx context.Context, n string) (identity.User, error) {
	if s.down {
		return identity.User{}, identity.ErrWellDown
	}
	return s.Store.ByName(ctx, n)
}

func (s *switchable) RecordLogin(ctx context.Context, id int64, issuer string, at time.Time) error {
	if s.down {
		return identity.ErrWellDown
	}
	if s.unrecorded {
		return identity.ErrWellDown
	}
	if s.raced != "" {
		_ = s.Store.RecordLogin(ctx, id, s.raced, at)
	}
	return s.Store.RecordLogin(ctx, id, issuer, at)
}

func (s *switchable) AppendEvent(ctx context.Context, e identity.Event) error {
	if s.down {
		return identity.ErrWellDown
	}
	return s.Store.AppendEvent(ctx, e)
}

// newFedRig starts the issuer with providers "fake" (and "fake2") pointing
// at fake providers. The issuer's URL is only known once its test server
// runs, so the fakes are told their redirect URI then.
func newFedRig(t *testing.T, ids ...string) *fedRig {
	t.Helper()
	return newFedRigWith(t, nil, ids...)
}

// newFedRigWith is newFedRig with more YAML per provider (its policy).
func newFedRigWith(t *testing.T, policy map[string]string, ids ...string) *fedRig {
	t.Helper()
	return newFedRigWithConfig(t, policy, nil, ids...)
}

// newFedRigWithConfig is newFedRigWith with a change to the issuer's config.
func newFedRigWithConfig(t *testing.T, policy map[string]string, mod func(*issuerConfig), ids ...string) *fedRig {
	t.Helper()
	if len(ids) == 0 {
		ids = []string{"fake"}
	}
	mem := identity.NewMemStore(time.Now)
	sw := &switchable{Store: mem}
	cached := identity.NewCached(sw, time.Now)
	dir := t.TempDir()
	idps := map[string]*fakeidp.IDP{}
	var body strings.Builder
	body.WriteString(policy["_top"]) // top-level keys (public_signin, public)
	body.WriteString("providers:\n")
	for _, id := range ids {
		f := fakeidp.New(t, "kingdom-"+id, "") // redirect URI set below
		f.ClientSecret = "secret-" + id
		idps[id] = f
		sec := filepath.Join(dir, id+".secret")
		ca := filepath.Join(dir, id+".pem")
		if err := os.WriteFile(sec, []byte(f.ClientSecret), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ca, f.CAPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		body.WriteString("  - id: " + id + "\n    label: The " + id + " provider\n    issuer: " + f.URL + "\n    client_id: kingdom-" + id +
			"\n    client_secret_file: " + sec + "\n    pinned_ca: " + ca + "\n    allow_private: true\n" + strings.ReplaceAll(policy[id], "{URL}", f.URL))
	}
	pf := filepath.Join(dir, "providers.yaml")
	if err := os.WriteFile(pf, []byte(body.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	cr := newCodeRig(t, func(c *issuerConfig) {
		c.ProvidersFile = pf
		c.Identity = cached
		if mod != nil {
			mod(c)
		}
	})
	for id, f := range idps {
		f.RedirectURI = cr.ts.URL + "/federation/" + id + "/callback"
	}
	cr.iss.warmProviders(context.Background())
	return &fedRig{codeRig: cr, idps: idps, mem: mem, down: sw, store: cached}
}

// begin opens /authorize in a fresh browser and presses "Sign in with id";
// it returns the browser, the PKCE pair and the provider's callback query.
func (r *fedRig) begin(t *testing.T, id string) (*http.Client, pkce, url.Values) {
	t.Helper()
	c := codeBrowser(t)
	p := newPKCE(t)
	pg := get(t, c, r.ts.URL+"/authorize?"+authzQuery("dashboard-backend", dashCB, "st-f", p).Encode())
	if !strings.Contains(pg.body, `action="`+r.ts.URL+`/federation/`+id+`/start"`) || !strings.Contains(pg.body, "Sign in with The "+id+" provider") {
		t.Fatalf("no button for %s on the page:\n%s", id, pg.body)
	}
	if csp := pg.header.Get("Content-Security-Policy"); !strings.Contains(csp, r.idps[id].URL) {
		t.Fatalf("the page's form-action does not allow %s: %s", r.idps[id].URL, csp)
	}
	req, csrf := hidden(t, pg.body)
	st := postFormWith(t, c, r.ts.URL+"/federation/"+id+"/start", "", url.Values{"req": {req}, "csrf": {csrf}})
	if st.status != http.StatusSeeOther || !strings.HasPrefix(st.location, r.idps[id].URL+"/authorize?") {
		t.Fatalf("start = %d to %q: %s", st.status, st.location, st.body)
	}
	return c, p, r.idps[id].Callback(t, st.location)
}

func (r *fedRig) callback(t *testing.T, c *http.Client, id string, q url.Values) page {
	t.Helper()
	return get(t, c, r.ts.URL+"/federation/"+id+"/callback?"+q.Encode())
}

func (r *fedRig) add(t *testing.T, provider, sub string, roles ...string) identity.User {
	t.Helper()
	u, err := r.mem.Create(context.Background(), identity.NewUser{Provider: provider, Subject: sub, Roles: roles}, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (r *fedRig) redeem(t *testing.T, pg page, p pkce) map[string]string {
	t.Helper()
	code := codeFrom(t, pg, dashCB, "st-f")
	st, out := r.token(t, r.fx.Bearer("dashboard-backend", serviceName), code, dashCB, p.verifier)
	if st != 200 {
		t.Fatalf("/token = %d %v", st, out)
	}
	id := r.frontClaims(t, out["access_token"].(string), "dashboard-backend")
	m := map[string]string{"sub": id.Subject, "roles": strings.Join(id.Roles, ",")}
	for k, v := range id.Extra {
		m[k] = v
	}
	return m
}

func TestFederatedLogin(t *testing.T) {
	r := newFedRig(t)
	r.idps["fake"].As(fakeidp.Person{Sub: "00u7", Name: "Jo", Email: "jo@example.org", EmailVerified: true})
	r.add(t, "fake", "00u7", "operator")
	c, p, q := r.begin(t, "fake")
	pg := r.callback(t, c, "fake", q)
	got := r.redeem(t, pg, p)
	if got["sub"] != "fake:00u7" || got["roles"] != "operator" || got["amr"] != "fed" || got["assurance"] != "oidc" {
		t.Fatalf("token %v", got)
	}
	u, _ := r.mem.Lookup(context.Background(), "fake", "00u7")
	if u.LastLoginAt.IsZero() {
		t.Fatal("last login not recorded")
	}
}

func lastEvent(m *identity.MemStore) identity.Event {
	ev := m.Events()
	if len(ev) == 0 {
		return identity.Event{}
	}
	return ev[len(ev)-1]
}

func TestFederatedUnknownAndDisabled(t *testing.T) {
	r := newFedRig(t)
	r.idps["fake"].As(fakeidp.Person{Sub: "stranger"})
	c, _, q := r.begin(t, "fake")
	pg := r.callback(t, c, "fake", q)
	if pg.status != http.StatusForbidden || pg.location != "" || !strings.Contains(pg.body, "not known here") {
		t.Fatalf("an unknown person = %d %q", pg.status, pg.location)
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventRefused || e.Reason != "unknown" || e.Subject != "stranger" {
		t.Fatalf("event %+v", e)
	}
	if _, err := r.mem.Lookup(context.Background(), "fake", "stranger"); err == nil {
		t.Fatal("logging in created an account")
	}
	u := r.add(t, "fake", "gone", "operator")
	if err := r.mem.Disable(context.Background(), u.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.idps["fake"].As(fakeidp.Person{Sub: "gone"})
	c, _, q = r.begin(t, "fake")
	if pg := r.callback(t, c, "fake", q); pg.status != http.StatusForbidden || pg.location != "" {
		t.Fatalf("a disabled user = %d %q", pg.status, pg.location)
	}
}

func TestFederatedAdminNeedsTheKey(t *testing.T) {
	r := newFedRig(t)
	ctx := context.Background()
	// No key: a token without admin, good only for enrolling one.
	r.add(t, "fake", "boss", "admin", "operator")
	r.idps["fake"].As(fakeidp.Person{Sub: "boss"})
	c, p, q := r.begin(t, "fake")
	got := r.redeem(t, r.callback(t, c, "fake", q), p)
	if got["roles"] != "" || got["mfa"] != "enrol" {
		t.Fatalf("an admin without a key: %v", got)
	}
	// With a key: the issuer's key step, then admin with amr fed,hwk.
	u, _ := r.mem.Lookup(ctx, "fake", "boss")
	if err := r.mem.AddKey(ctx, u.ID, identity.Key{CredID: r.k1.CredID, COSEKey: r.k1.COSEKey(), Alg: r.k1.Alg, Name: "k1"}); err != nil {
		t.Fatal(err)
	}
	c, p, q = r.begin(t, "fake")
	pg := r.callback(t, c, "fake", q)
	if pg.status != 200 || !strings.Contains(pg.body, `id="keystep"`) {
		t.Fatalf("an admin with a key = %d, want the key step", pg.status)
	}
	ticket, chal := keyStepData(t, pg.body)
	req, csrf := keyStepReq(t, pg.body)
	body, _ := json.Marshal(map[string]any{"req": req, "csrf": csrf, "ticket": ticket, "assertions": []assertionJSON{assertionOf(r.k1, chal)}})
	hr, _ := http.NewRequest(http.MethodPost, r.ts.URL+"/authorize/mfa", bytes.NewReader(body))
	hr.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("/authorize/mfa = %d %v", resp.StatusCode, out)
	}
	got = r.redeem(t, page{status: 303, location: out["redirect"]}, p)
	if got["sub"] != "fake:boss" || got["roles"] != "admin,operator" || got["amr"] != "fed,hwk" || got["assurance"] != "oidc" {
		t.Fatalf("an admin after the key: %v", got)
	}
}

var keyReqRe = func(body, attr string) string {
	i := strings.Index(body, attr+`="`)
	if i < 0 {
		return ""
	}
	rest := body[i+len(attr)+2:]
	return rest[:strings.Index(rest, `"`)]
}

func keyStepReq(t *testing.T, body string) (string, string) {
	t.Helper()
	req, csrf := keyReqRe(body, "data-req"), keyReqRe(body, "data-csrf")
	if req == "" || csrf == "" {
		t.Fatal("no req/csrf on the key step")
	}
	return req, csrf
}

func TestFederatedWellDown(t *testing.T) {
	r := newFedRig(t)
	r.add(t, "fake", "known", "viewer")
	r.idps["fake"].As(fakeidp.Person{Sub: "known"})
	c, p, q := r.begin(t, "fake")
	r.redeem(t, r.callback(t, c, "fake", q), p) // remembered by the cache
	r.down.down = true
	c, p, q = r.begin(t, "fake")
	if got := r.redeem(t, r.callback(t, c, "fake", q), p); got["sub"] != "fake:known" || got["roles"] != "viewer" {
		t.Fatalf("a known user with the Well down: %v", got)
	}
	r.idps["fake"].As(fakeidp.Person{Sub: "never-seen"})
	c, _, q = r.begin(t, "fake")
	if pg := r.callback(t, c, "fake", q); pg.status != http.StatusServiceUnavailable || pg.location != "" {
		t.Fatalf("an unknown user with the Well down = %d %q", pg.status, pg.location)
	}
}

// Step 93: provider A's code and state at provider B's callback.
func TestCallbackAtWrongProvider(t *testing.T) {
	r := newFedRig(t, "fake", "fake2")
	r.add(t, "fake", "00u1", "operator")
	r.idps["fake"].As(fakeidp.Person{Sub: "00u1"})
	c, _, q := r.begin(t, "fake")
	if pg := r.callback(t, c, "fake2", q); pg.status != http.StatusBadRequest || pg.location != "" {
		t.Fatalf("fake's answer at fake2's callback = %d %q", pg.status, pg.location)
	}
	if r.idps["fake"].TokenCalls.Load() != 0 || r.idps["fake2"].TokenCalls.Load() != 0 {
		t.Fatal("a token endpoint was called")
	}
	// The state is spent: the right callback now fails too.
	if pg := r.callback(t, c, "fake", q); pg.status != http.StatusBadRequest {
		t.Fatalf("after the mix-up = %d", pg.status)
	}
}

func TestFederatedCallbackNeedsItsBrowser(t *testing.T) {
	r := newFedRig(t)
	r.add(t, "fake", "00u1", "operator")
	r.idps["fake"].As(fakeidp.Person{Sub: "00u1"})
	_, _, q := r.begin(t, "fake")
	// Another browser (no fed cookie, no authorize cookie) brings the answer.
	if pg := r.callback(t, codeBrowser(t), "fake", q); pg.status != http.StatusBadRequest || pg.location != "" {
		t.Fatalf("another browser = %d %q", pg.status, pg.location)
	}
}

func TestStartNeedsThePagesCSRF(t *testing.T) {
	r := newFedRig(t)
	c := codeBrowser(t)
	pg := get(t, c, r.ts.URL+"/authorize?"+authzQuery("dashboard-backend", dashCB, "s", newPKCE(t)).Encode())
	req, _ := hidden(t, pg.body)
	if st := postFormWith(t, c, r.ts.URL+"/federation/fake/start", "", url.Values{"req": {req}, "csrf": {"forged"}}); st.status != http.StatusBadRequest || st.location != "" {
		t.Fatalf("a forged start = %d %q", st.status, st.location)
	}
	if st := postFormWith(t, c, r.ts.URL+"/federation/nope/start", "", url.Values{}); st.status != http.StatusNotFound {
		t.Fatalf("an unknown provider = %d", st.status)
	}
}

// Step 92: no federated name can equal a local user's.
func TestFederatedNeverLocal(t *testing.T) {
	for _, n := range []string{"acme:00u1", "a:b", ":x", "x:"} {
		if validUsername(n) {
			t.Fatalf("validUsername(%q): a local name with ':'", n)
		}
	}
	f := newFixture(t)
	raw := `{"users":[{"username":"acme:00u1","hash":"x","roles":["admin"]}]}`
	if err := os.WriteFile(f.usersFile, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadUsers(f.usersFile); err == nil {
		t.Fatal("a users file with ':' in a name loaded")
	}
	if !isFederatedName(identity.Name("acme", "x")) || isFederatedName("admin") {
		t.Fatal("isFederatedName")
	}
}

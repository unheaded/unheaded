// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE review F6: an account belongs to the issuer that vouched for
// it. A provider id pointed at another issuer gives nobody its accounts:
// not at login, not over SCIM, not by a back-channel logout.

// oldIssuer is the issuer provider "fake" named before it was re-pointed
// at the fake provider these tests run.
const oldIssuer = "https://old-idp.example"

// bound makes an account of provider "fake" bound to issuer ("" for none).
func (r *fedRig) bound(t *testing.T, sub, issuer string, roles ...string) identity.User {
	t.Helper()
	u, err := r.mem.Create(context.Background(), identity.NewUser{Provider: "fake", Subject: sub, Issuer: issuer, Roles: roles}, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (r *fedRig) user(t *testing.T, sub string) identity.User {
	t.Helper()
	u, err := r.mem.Lookup(context.Background(), "fake", sub)
	if err != nil {
		t.Fatalf("%s: %v", sub, err)
	}
	return u
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	return &buf
}

func TestFederatedAccountKeepsItsIssuer(t *testing.T) {
	buf := captureLog(t)
	r := newFedRigWith(t, map[string]string{"fake": tenantPolicy})
	now := r.idps["fake"].URL

	// An account made at a first login is bound to the token's issuer.
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "new-1", Tid: "tenant-1"}); tok == nil {
		t.Fatal("a first login was refused")
	}
	if u := r.user(t, "new-1"); u.Issuer != now {
		t.Fatalf("a first login stored issuer %q, want %q", u.Issuer, now)
	}
	// The same issuer again.
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "new-1", Tid: "tenant-1"}); tok == nil || r.user(t, "new-1").Issuer != now {
		t.Fatalf("a second login from the same issuer: %v, issuer %q", tok, r.user(t, "new-1").Issuer)
	}

	// An account with no issuer (made before the column, or by the host
	// command) is bound by its first login.
	r.bound(t, "legacy", "", "operator")
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "legacy"}); tok == nil || tok["roles"] != "operator" {
		t.Fatalf("a login to an unbound account: %v", tok)
	}
	if u := r.user(t, "legacy"); u.Issuer != now || u.LastLoginAt.IsZero() {
		t.Fatalf("an unbound account after its first login: %+v", u)
	}

	// The provider id used to name another issuer: the account bound there
	// is not this person's, whatever their subject says.
	r.bound(t, "moved", oldIssuer, "operator")
	buf.Reset()
	pg, tok := r.signIn(t, fakeidp.Person{Sub: "moved", Tid: "tenant-1"})
	if pg.status != http.StatusForbidden || pg.location != "" || tok != nil {
		t.Fatalf("a login from another issuer = %d %q %v", pg.status, pg.location, tok)
	}
	if strings.Contains(pg.body, oldIssuer) || strings.Contains(pg.body, "operator") {
		t.Fatalf("the page says what the account is:\n%s", pg.body)
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventRefused || e.Reason != "issuer" || e.Subject != "moved" {
		t.Fatalf("event %+v", e)
	}
	if u := r.user(t, "moved"); u.Issuer != oldIssuer || !u.LastLoginAt.IsZero() || strings.Join(u.Roles, ",") != "operator" || u.Status != identity.StatusActive {
		t.Fatalf("the account changed: %+v", u)
	}
	line := buf.String()
	for _, want := range []string{`"event":"auth.fed_issuer_mismatch"`, `"bound_issuer":"` + oldIssuer + `"`, `"issuer":"` + now + `"`, `"provider":"fake"`, "Changing a provider's issuer"} {
		if !strings.Contains(line, want) {
			t.Errorf("the operator's line lacks %s:\n%s", want, line)
		}
	}
	if strings.Contains(line, `"moved"`) || strings.Contains(line, "fake:moved") {
		t.Errorf("the line names the subject:\n%s", line)
	}
	// A disabled account of another issuer is refused as another issuer's:
	// the stranger is not told it exists here.
	gone := r.bound(t, "moved-off", oldIssuer)
	if err := r.mem.Disable(context.Background(), gone.ID, r.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if pg, _ := r.signIn(t, fakeidp.Person{Sub: "moved-off", Tid: "tenant-1"}); pg.status != http.StatusForbidden || strings.Contains(pg.body, "disabled") {
		t.Fatalf("a disabled account of another issuer = %d:\n%s", pg.status, pg.body)
	}
	if e := lastEvent(r.mem); e.Reason != "issuer" {
		t.Fatalf("event %+v", e)
	}
}

// A provider's group mapping is not applied to an account of another
// issuer: the refusal comes before any write.
func TestFederatedIssuerRefusedBeforeRoles(t *testing.T) {
	r := newFedRigWith(t, map[string]string{"fake": "    roles:\n      g-admins: admin\n"})
	r.bound(t, "moved", oldIssuer, "viewer")
	if pg, _ := r.signIn(t, fakeidp.Person{Sub: "moved", Groups: []string{"g-admins"}}); pg.status != http.StatusForbidden {
		t.Fatalf("= %d", pg.status)
	}
	if u := r.user(t, "moved"); strings.Join(u.Roles, ",") != "viewer" || u.Issuer != oldIssuer {
		t.Fatalf("the account changed: %+v", u)
	}
}

// Another issuer binds an unbound account between this login's read and
// its write: the write refuses, and so does the login.
func TestFederatedIssuerRaceIsRefused(t *testing.T) {
	r := newFedRig(t)
	r.bound(t, "legacy", "", "operator")
	r.down.raced = oldIssuer
	pg, tok := r.signIn(t, fakeidp.Person{Sub: "legacy"})
	if pg.status != http.StatusForbidden || tok != nil {
		t.Fatalf("a login that lost the bind = %d %v", pg.status, tok)
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventRefused || e.Reason != "issuer" {
		t.Fatalf("event %+v", e)
	}
	if u := r.user(t, "legacy"); u.Issuer != oldIssuer {
		t.Fatalf("re-bound to %q", u.Issuer)
	}
}

// While the Well is down a known person is served from the cache, and is
// still held to their issuer there.
func TestFederatedIssuerHeldFromTheCache(t *testing.T) {
	r := newFedRig(t)
	r.bound(t, "moved", oldIssuer, "operator")
	if _, err := r.store.Lookup(context.Background(), "fake", "moved"); err != nil {
		t.Fatal(err)
	}
	r.down.down = true
	if pg, tok := r.signIn(t, fakeidp.Person{Sub: "moved"}); pg.status != http.StatusForbidden || tok != nil {
		t.Fatalf("from the cache = %d %v", pg.status, tok)
	}
}

// The account is bound when it is made, not only when its first login is
// recorded: a first login whose record does not reach the Well leaves no
// unbound account behind.
func TestNewAccountsAreBoundWhenMade(t *testing.T) {
	r := newFedRigWith(t, map[string]string{"fake": tenantPolicy})
	r.down.unrecorded = true
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "new-1", Tid: "tenant-1"}); tok == nil {
		t.Fatal("a first login was refused")
	}
	if u := r.user(t, "new-1"); u.Issuer != r.idps["fake"].URL || !u.LastLoginAt.IsZero() {
		t.Fatalf("made on first login: %+v", u)
	}
	pr, _ := newPublicRig(t, publicTop, publicPolicy)
	pr.down.unrecorded = true
	if _, tok := pr.signIn(t, fakeidp.Person{Sub: "stranger-1"}); tok == nil {
		t.Fatal("a stranger was refused")
	}
	if u := pr.user(t, "stranger-1"); u.Issuer != pr.idps["fake"].URL || !u.LastLoginAt.IsZero() {
		t.Fatalf("a public account: %+v", u)
	}
}

func TestPublicAccountKeepsItsIssuer(t *testing.T) {
	r, _ := newPublicRig(t, publicTop, publicPolicy)
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "stranger-1"}); tok == nil {
		t.Fatal("a stranger was refused")
	}
	if u := r.user(t, "stranger-1"); u.Issuer != r.idps["fake"].URL || !u.Public {
		t.Fatalf("stored %+v", u)
	}
	if _, err := r.mem.Create(context.Background(), identity.NewUser{Provider: "fake", Subject: "moved", Issuer: oldIssuer, Public: true, Roles: []string{"observer"}}, "public", ""); err != nil {
		t.Fatal(err)
	}
	if pg, tok := r.signIn(t, fakeidp.Person{Sub: "moved"}); pg.status != http.StatusForbidden || tok != nil {
		t.Fatalf("a public account of another issuer = %d %v", pg.status, tok)
	}
}

func TestSCIMIssuer(t *testing.T) {
	buf := captureLog(t)
	r := newSCIMRig(t, scimTestPolicy)
	ctx := context.Background()
	now := r.idps["fake"].URL

	// A person made over SCIM is bound to the issuer the provider names.
	post := r.do(t, "POST", "/Users", r.token, userBody("ext-1", "jo@acme.example"))
	if post.status != http.StatusCreated {
		t.Fatalf("POST = %d %s", post.status, post.raw)
	}
	if u := r.user(t, "ext-1"); u.Issuer != now {
		t.Fatalf("made over SCIM with issuer %q, want %q", u.Issuer, now)
	}

	// An account of the issuer this provider id named before: not there for
	// SCIM, not changed by it, not adopted by it.
	moved := r.bound(t, "sub-moved", oldIssuer, "viewer")
	id := strconv.FormatInt(moved.ID, 10)
	buf.Reset()
	if get := r.do(t, "GET", "/Users/"+id, r.token, ""); get.status != http.StatusNotFound {
		t.Fatalf("GET = %d %s", get.status, get.raw)
	}
	if !strings.Contains(buf.String(), `"event":"auth.fed_issuer_mismatch"`) || !strings.Contains(buf.String(), `"path":"scim"`) {
		t.Fatalf("no operator's line:\n%s", buf.String())
	}
	if put := r.do(t, "PUT", "/Users/"+id, r.token, authentikUser("sub-moved", "mo", false)); put.status != http.StatusNotFound {
		t.Fatalf("PUT = %d %s", put.status, put.raw)
	}
	if patch := r.do(t, "PATCH", "/Users/"+id, r.token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"active":false}}]}`); patch.status != http.StatusNotFound {
		t.Fatalf("PATCH = %d %s", patch.status, patch.raw)
	}
	if del := r.do(t, "DELETE", "/Users/"+id, r.token, ""); del.status != http.StatusNotFound {
		t.Fatalf("DELETE = %d %s", del.status, del.raw)
	}
	if grp := r.do(t, "PATCH", "/Groups/g-admins", r.token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"`+id+`"}]}]}`); grp.status != http.StatusNotFound {
		t.Fatalf("PATCH Groups = %d %s", grp.status, grp.raw)
	}
	if post := r.do(t, "POST", "/Users", r.token, userBody("sub-moved", "mo@acme.example")); post.status != http.StatusConflict {
		t.Fatalf("POST naming the account = %d %s", post.status, post.raw)
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventSCIM || !strings.HasSuffix(e.Reason, " issuer") || e.Subject != "sub-moved" {
		t.Fatalf("event %+v", e)
	}
	if u, _ := r.mem.ByID(ctx, moved.ID); u.Issuer != oldIssuer || u.ExternalID != "" || u.UserName != "" || u.Status != identity.StatusActive || strings.Join(u.Roles, ",") != "viewer" {
		t.Fatalf("the account changed: %+v", u)
	}
	if len(r.rev.calls) != 0 {
		t.Fatalf("sessions ended: %v", r.rev.calls)
	}
	list := r.do(t, "GET", "/Users", r.token, "")
	if list.status != 200 || list.body["totalResults"] != float64(1) || strings.Contains(list.raw, "sub-moved") {
		t.Fatalf("list = %d %s", list.status, list.raw)
	}

	// An account bound to no issuer yet is the provider's, as before.
	legacy := r.bound(t, "sub-legacy", "", "operator")
	if get := r.do(t, "GET", "/Users/"+strconv.FormatInt(legacy.ID, 10), r.token, ""); get.status != 200 {
		t.Fatalf("GET of an unbound account = %d %s", get.status, get.raw)
	}
}

func TestBackChannelLogoutIssuer(t *testing.T) {
	buf := captureLog(t)
	r, rev := newBCLRig(t)
	f := r.idps["fake"]
	// The account of this subject is another issuer's: nobody's sessions end.
	r.bound(t, "00u-moved", oldIssuer, "operator")
	pg := r.postLogout(t, f.Mint(t, "RS256", fakeidp.Switches{}, r.logoutClaims("00u-moved", "jti-m")))
	if pg.status != http.StatusBadRequest || len(rev.calls) != 0 {
		t.Fatalf("a logout from another issuer = %d, revoked %v", pg.status, rev.calls)
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventRefused || e.Reason != "backchannel issuer" || e.Subject != "00u-moved" {
		t.Fatalf("event %+v", e)
	}
	if !strings.Contains(buf.String(), `"event":"auth.fed_issuer_mismatch"`) || !strings.Contains(buf.String(), `"path":"backchannel"`) {
		t.Fatalf("no operator's line:\n%s", buf.String())
	}
	// An account bound to this issuer, and one bound to none yet: ended.
	r.bound(t, "00u-here", f.URL)
	r.bound(t, "00u-legacy", "")
	for i, sub := range []string{"00u-here", "00u-legacy"} {
		pg := r.postLogout(t, f.Mint(t, "RS256", fakeidp.Switches{}, r.logoutClaims(sub, "jti-ok-"+sub)))
		if pg.status != http.StatusOK || len(rev.calls) != i+1 || rev.calls[i] != (revokeCall{"fake:" + sub, "fed:fake"}) {
			t.Fatalf("%s: logout = %d, revoked %v", sub, pg.status, rev.calls)
		}
	}
	// A logout does not bind an account.
	if u := r.user(t, "00u-legacy"); u.Issuer != "" {
		t.Fatalf("a logout bound the account to %q", u.Issuer)
	}
}

func TestFedUserListShowsTheIssuer(t *testing.T) {
	m := withFedStore(t)
	ctx := context.Background()
	if _, err := m.Create(ctx, identity.NewUser{Provider: "acme", Subject: "00u1", Issuer: "https://idp.acme.example"}, "jit", ""); err != nil {
		t.Fatal(err)
	}
	// The host command knows no issuer: its account is bound at first login.
	if code, _, errs := runFedCmd(t, "user", "add", "acme", "00u2"); code != 0 {
		t.Fatalf("add: %d %s", code, errs)
	}
	if u, _ := m.Lookup(ctx, "acme", "00u2"); u.Issuer != "" {
		t.Fatalf("the host command bound the account to %q", u.Issuer)
	}
	code, out, _ := runFedCmd(t, "user", "list")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 || !strings.Contains(lines[0], "ISSUER") ||
		!strings.Contains(lines[1], "acme:00u1") || !strings.Contains(lines[1], "https://idp.acme.example") ||
		!strings.Contains(lines[2], "acme:00u2") || !strings.HasSuffix(strings.TrimSpace(lines[2]), " -") {
		t.Fatalf("list: %d\n%s", code, out)
	}
}

func TestProviderIssuerLength(t *testing.T) {
	pf := newProvFiles(t)
	body := "providers:\n  - id: acme\n    issuer: https://acme.example.com/" + strings.Repeat("x", identity.MaxIssuer) + "\n    client_id: k\n    client_secret_file: SECRET\n"
	if _, err := loadProviders(pf.write(t, body, 0o600), testIssuerURL); err == nil || !strings.Contains(err.Error(), "issuer") {
		t.Fatalf("an issuer no account could keep: %v", err)
	}
}

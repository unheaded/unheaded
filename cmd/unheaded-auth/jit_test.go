// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Steps 101 and 109: an account on first login, only when the
// provider's admission policy holds, within the caps, with roles from
// group IDs re-read at every login.

// signIn runs one federated login of person p and returns the page the
// callback answered with and, when it was a code, the token's claims.
func (r *fedRig) signIn(t *testing.T, p fakeidp.Person) (page, map[string]string) {
	t.Helper()
	r.idps["fake"].As(p)
	c, pk, q := r.begin(t, "fake")
	pg := r.callback(t, c, "fake", q)
	if pg.status != http.StatusSeeOther {
		return pg, nil
	}
	return pg, r.redeem(t, pg, pk)
}

func (r *fedRig) exists(sub string) bool {
	_, err := r.mem.Lookup(context.Background(), "fake", sub)
	return err == nil
}

const tenantPolicy = `    jit: true
    admit:
      tenants: [tenant-1]
`

func TestJITOffCreatesNobody(t *testing.T) {
	r := newFedRig(t)
	if pg, _ := r.signIn(t, fakeidp.Person{Sub: "new-1", Tid: "tenant-1"}); pg.status != http.StatusForbidden || r.exists("new-1") {
		t.Fatalf("jit off: %d, created %v", pg.status, r.exists("new-1"))
	}
}

func TestJITTenants(t *testing.T) {
	r := newFedRigWith(t, map[string]string{"fake": tenantPolicy})
	_, tok := r.signIn(t, fakeidp.Person{Sub: "in-1", Tid: "tenant-1"})
	if tok == nil || tok["sub"] != "fake:in-1" || !r.exists("in-1") {
		t.Fatalf("a listed tenant: %v", tok)
	}
	pg, _ := r.signIn(t, fakeidp.Person{Sub: "out-1", Tid: "tenant-2"})
	if pg.status != http.StatusForbidden || r.exists("out-1") {
		t.Fatalf("another tenant: %d, created %v", pg.status, r.exists("out-1"))
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventRefused || e.Reason != "tenant" {
		t.Fatalf("event %+v", e)
	}
	if pg, _ := r.signIn(t, fakeidp.Person{Sub: "none-1"}); pg.status != http.StatusForbidden || r.exists("none-1") {
		t.Fatalf("no tenant claim: %d", pg.status)
	}
	// Google's hd counts as the tenant too.
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "hd-1", Hd: "tenant-1"}); tok == nil {
		t.Fatal("hd tenant-1 refused")
	}
}

func TestJITGroupsAndMapping(t *testing.T) {
	r := newFedRigWith(t, map[string]string{"fake": `    jit: true
    admit:
      groups: [g-staff]
    roles:
      g-ops: operator
      g-read: viewer
`})
	if pg, _ := r.signIn(t, fakeidp.Person{Sub: "s-0", Groups: []string{"g-ops"}}); pg.status != http.StatusForbidden || r.exists("s-0") {
		t.Fatalf("not in the admitted group: %d", pg.status)
	}
	_, tok := r.signIn(t, fakeidp.Person{Sub: "s-1", Groups: []string{"g-staff", "g-ops", "g-unknown"}})
	if tok == nil || tok["roles"] != "operator" {
		t.Fatalf("first login: %v", tok)
	}
	// Re-read at every login: the group gone upstream, the role gone here.
	_, tok = r.signIn(t, fakeidp.Person{Sub: "s-1", Groups: []string{"g-staff", "g-read"}})
	if tok == nil || tok["roles"] != "viewer" {
		t.Fatalf("second login: %v", tok)
	}
	if u, _ := r.mem.Lookup(context.Background(), "fake", "s-1"); strings.Join(u.Roles, ",") != "viewer" {
		t.Fatalf("stored roles %v", u.Roles)
	}
	// IDs only: a name that differs from the ID in case grants nothing.
	_, tok = r.signIn(t, fakeidp.Person{Sub: "s-2", Groups: []string{"g-staff", "G-OPS"}})
	if tok == nil || tok["roles"] != "" {
		t.Fatalf("a group named like an ID: %v", tok)
	}
}

func TestJITDefaultRoleAndAdmin(t *testing.T) {
	r := newFedRigWith(t, map[string]string{"fake": tenantPolicy + `    roles:
      g-admins: admin
    default_role: observer
`})
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "d-1", Tid: "tenant-1"}); tok == nil || tok["roles"] != "observer" {
		t.Fatalf("no mapped group: %v", tok)
	}
	// admin from a mapping still needs the key: no key yet, no admin.
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "a-1", Tid: "tenant-1", Groups: []string{"g-admins"}}); tok == nil || tok["roles"] != "" || tok["mfa"] != "enrol" {
		t.Fatalf("a mapped admin without a key: %v", tok)
	}
	if u, _ := r.mem.Lookup(context.Background(), "fake", "a-1"); strings.Join(u.Roles, ",") != "admin" {
		t.Fatalf("stored roles %v", u.Roles)
	}
}

func TestJITEmailNeedsVerified(t *testing.T) {
	r := newFedRigWith(t, map[string]string{"fake": `    jit: true
    admit:
      tenants: [tenant-1]
      email_domains: [example.org]
`})
	if pg, _ := r.signIn(t, fakeidp.Person{Sub: "e-1", Tid: "tenant-1", Email: "jo@example.org", EmailVerified: false}); pg.status != http.StatusForbidden {
		t.Fatalf("an unverified e-mail: %d", pg.status)
	}
	if pg, _ := r.signIn(t, fakeidp.Person{Sub: "e-2", Tid: "tenant-1", Email: "jo@evil.example", EmailVerified: true}); pg.status != http.StatusForbidden {
		t.Fatalf("another domain: %d", pg.status)
	}
	if pg, _ := r.signIn(t, fakeidp.Person{Sub: "e-3", Tid: "tenant-1", Email: "jo@sub.example.org", EmailVerified: true}); pg.status != http.StatusForbidden {
		t.Fatalf("a subdomain is another domain: %d", pg.status)
	}
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "e-4", Tid: "tenant-1", Email: "Jo@Example.ORG", EmailVerified: true}); tok == nil {
		t.Fatal("a verified address at the domain refused")
	}
}

func TestJITCaps(t *testing.T) {
	r := newFedRigWith(t, map[string]string{"fake": tenantPolicy + "    max_new_per_hour: 2\n    max_users: 3\n"})
	for _, s := range []string{"c-1", "c-2"} {
		if _, tok := r.signIn(t, fakeidp.Person{Sub: s, Tid: "tenant-1"}); tok == nil {
			t.Fatalf("%s refused under the cap", s)
		}
	}
	pg, _ := r.signIn(t, fakeidp.Person{Sub: "c-3", Tid: "tenant-1"})
	if pg.status != http.StatusServiceUnavailable || !strings.Contains(pg.body, "not accepting new accounts") || r.exists("c-3") {
		t.Fatalf("the third in an hour: %d", pg.status)
	}
	if e := lastEvent(r.mem); e.Reason != "cap_hour" {
		t.Fatalf("event %+v", e)
	}
	// An account an admin made counts toward the total, not the hour.
	r.add(t, "fake", "by-admin")
	r.iss.fed.ps.byID["fake"].MaxNewPerHour = 100
	pg, _ = r.signIn(t, fakeidp.Person{Sub: "c-4", Tid: "tenant-1"})
	if pg.status != http.StatusServiceUnavailable || r.exists("c-4") {
		t.Fatalf("past the total: %d", pg.status)
	}
	if e := lastEvent(r.mem); e.Reason != "cap_total" {
		t.Fatalf("event %+v", e)
	}
	// Known people still log in at the cap.
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "c-1", Tid: "tenant-1"}); tok == nil {
		t.Fatal("a known person refused at the cap")
	}
}

// Step 109: nOAuth. The same e-mail at two providers is two people, and an
// e-mail equal to a local user's name gains nothing.
func TestEmailNeverLinks(t *testing.T) {
	pol := tenantPolicy + "    roles:\n      g-ops: operator\n"
	r := newFedRigWith(t, map[string]string{"fake": pol, "fake2": pol}, "fake", "fake2")
	r.idps["fake"].As(fakeidp.Person{Sub: "x-1", Tid: "tenant-1", Email: "dev", EmailVerified: true, Groups: []string{"g-ops"}})
	c, pk, q := r.begin(t, "fake")
	a := r.redeem(t, r.callback(t, c, "fake", q), pk)
	r.idps["fake2"].As(fakeidp.Person{Sub: "x-1", Tid: "tenant-1", Email: "dev", EmailVerified: true})
	c, pk, q = r.begin(t, "fake2")
	b := r.redeem(t, r.callback(t, c, "fake2", q), pk)
	if a["sub"] != "fake:x-1" || b["sub"] != "fake2:x-1" || b["roles"] != "" {
		t.Fatalf("two providers, one e-mail: %v / %v", a, b)
	}
	// "dev" is also a local operator's name: neither token is dev's.
	if a["sub"] == "dev" || b["sub"] == "dev" {
		t.Fatal("an e-mail became a local name")
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Step 139: public sign-in for a sandboxed demo, off unless
// asked for twice, never more than observer, no e-mail kept, capped, and
// idle accounts deleted.

const publicTop = "public_signin: true\npublic:\n  max_users_total: 2\n"

const publicPolicy = `    admit:
      public: true
    public:
      role: observer
      expire_after: 2h
`

func newPublicRig(t *testing.T, top, policy string) (*fedRig, *fakeRevoker) {
	t.Helper()
	rev := &fakeRevoker{}
	r := newFedRigWithConfig(t, map[string]string{"_top": top, "fake": policy}, func(c *issuerConfig) { c.Revoker = rev }, "fake")
	return r, rev
}

func TestPublicSignIn(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	r, _ := newPublicRig(t, publicTop, publicPolicy)
	r.iss.watchPublic(context.Background(), false)
	if publicSigninGauge.Value() != 1 || !strings.Contains(buf.String(), "public sign-in is on") {
		t.Fatal("no warning and no gauge while public sign-in is on")
	}
	_, tok := r.signIn(t, fakeidp.Person{Sub: "stranger-1", Name: "S", Email: "s@example.org", EmailVerified: true})
	if tok == nil || tok["sub"] != "fake:stranger-1" || tok["roles"] != "observer" {
		t.Fatalf("a stranger: %v", tok)
	}
	u, err := r.mem.Lookup(context.Background(), "fake", "stranger-1")
	if err != nil || !u.Public || u.Email != "" {
		t.Fatalf("stored %+v %v: public, no e-mail", u, err)
	}
	q, _ := r.idps["fake"].LastAuthorize.Load().(url.Values)
	if q.Get("scope") != "openid profile" {
		t.Fatalf("scopes asked: %q", q.Get("scope"))
	}
	// A second login of the same person keeps the account and the role.
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "stranger-1"}); tok == nil || tok["roles"] != "observer" {
		t.Fatalf("again: %v", tok)
	}
}

func TestPublicNoRoleByDefault(t *testing.T) {
	r, _ := newPublicRig(t, publicTop, "    admit:\n      public: true\n")
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "s"}); tok == nil || tok["roles"] != "" {
		t.Fatalf("public.role unset: %v", tok)
	}
}

func TestPublicDemoFull(t *testing.T) {
	r, _ := newPublicRig(t, publicTop, publicPolicy)
	for _, s := range []string{"a", "b"} {
		if _, tok := r.signIn(t, fakeidp.Person{Sub: s}); tok == nil {
			t.Fatalf("%s refused under the cap", s)
		}
	}
	pg, tok := r.signIn(t, fakeidp.Person{Sub: "c"})
	if tok != nil || pg.status != http.StatusOK || !strings.Contains(pg.body, "The demo is full") || pg.location != "" {
		t.Fatalf("the third = %d %q", pg.status, pg.location)
	}
	if r.exists("c") {
		t.Fatal("an account past the cap")
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventRefused || e.Reason != "cap_public" {
		t.Fatalf("event %+v", e)
	}
}

func TestPublicIdleAccountsDeleted(t *testing.T) {
	r, rev := newPublicRig(t, publicTop, publicPolicy)
	r.signIn(t, fakeidp.Person{Sub: "idle"})
	r.add(t, "fake", "staff", "observer") // not public: never swept
	r.clock.Add(time.Hour)
	r.iss.sweepPublic(context.Background())
	if !r.exists("idle") {
		t.Fatal("deleted before its expiry")
	}
	r.clock.Add(2 * time.Hour)
	r.iss.sweepPublic(context.Background())
	if r.exists("idle") || !r.exists("staff") {
		t.Fatalf("after the expiry: idle %v, staff %v", r.exists("idle"), r.exists("staff"))
	}
	if len(rev.calls) != 1 || rev.calls[0] != (revokeCall{"fake:idle", "fed:fake"}) {
		t.Fatalf("sessions: %v", rev.calls)
	}
	if e := lastEvent(r.mem); e.Kind != identity.EventDeleted || e.Subject != "idle" || e.Reason != "idle" {
		t.Fatalf("event %+v", e)
	}
}

func TestPublicNeedsBothSwitches(t *testing.T) {
	pf := newProvFiles(t)
	base := "providers:\n  - id: acme\n    issuer: https://acme.example.com\n    client_id: k\n    client_secret_file: SECRET\n"
	for name, body := range map[string]string{
		"top only":      "public_signin: true\n" + base,
		"provider only": base + "    admit:\n      public: true\n",
	} {
		ps, err := loadProviders(pf.write(t, body, 0o600), testIssuerURL)
		if err == nil && ps.byID["acme"].Public {
			t.Fatalf("%s: a public provider", name)
		}
	}
	for name, extra := range map[string]string{
		"public.role operator": "    admit:\n      public: true\n    public:\n      role: operator\n",
		"default_role viewer":  "    admit:\n      public: true\n    default_role: viewer\n",
		"a mapping":            "    admit:\n      public: true\n    roles:\n      g: observer\n",
		"an e-mail scope":      "    scopes: [email]\n    admit:\n      public: true\n",
	} {
		if _, err := loadProviders(pf.write(t, "public_signin: true\n"+base+extra, 0o600), testIssuerURL); err == nil {
			t.Errorf("%s: the issuer would start", name)
		}
	}
}

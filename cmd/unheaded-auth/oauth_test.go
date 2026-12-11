// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"strings"
	"testing"

	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Step 146: an OAuth-only provider at the issuer: public
// sign-in only, observer at most, assurance oauth.

const oauthPolicy = `    kind: github
    authorize_url: {URL}/authorize
    token_url: {URL}/token
    user_url: {URL}/user
    admit:
      public: true
    public:
      role: observer
`

func TestOAuthOnlyAtTheIssuer(t *testing.T) {
	r, _ := newPublicRig(t, publicTop, oauthPolicy)
	r.idps["fake"].Set(fakeidp.Switches{OAuthOnly: true, UserShape: "github"})
	_, tok := r.signIn(t, fakeidp.Person{Sub: "583231", Name: "Octo"})
	if tok == nil || tok["sub"] != "fake:583231" || tok["roles"] != "observer" || tok["assurance"] != "oauth" || tok["amr"] != "fed" {
		t.Fatalf("token %v", tok)
	}
	u, err := r.mem.Lookup(context.Background(), "fake", "583231")
	if err != nil || u.Assurance != identity.AssuranceOAuth || !u.Public {
		t.Fatalf("stored %+v %v", u, err)
	}
	// Whatever the code tried, the store refuses more than observer.
	if err := r.mem.SetRoles(context.Background(), u.ID, []string{"operator"}); err == nil {
		t.Fatal("an OAuth-only user made operator")
	}
}

func TestOAuthOnlyLoader(t *testing.T) {
	pf := newProvFiles(t)
	base := func(kind, extra string) string {
		return "providers:\n  - id: gh\n    kind: " + kind + "\n    client_id: k\n    client_secret_file: SECRET\n" + extra
	}
	pub := "    admit:\n      public: true\n    public:\n      role: observer\n"
	if ps, err := loadProviders(pf.write(t, "public_signin: true\n"+base("github", pub), 0o600), testIssuerURL); err != nil || ps.byID["gh"].rp.OAuth == nil {
		t.Fatalf("github, public: %v", err)
	}
	for name, body := range map[string]string{
		"github, not public":      base("github", ""),
		"discord, jit":            "public_signin: true\n" + base("discord", "    jit: true\n"+pub),
		"github with tenants":     "public_signin: true\n" + base("github", "    admit:\n      public: true\n      tenants: [t]\n"),
		"x before it is verified": "public_signin: true\n" + base("x", pub),
		"an unknown kind":         "public_signin: true\n" + base("gitlab", pub),
		"oidc with a user_url":    "providers:\n  - id: o\n    issuer: https://o.example\n    client_id: k\n    client_secret_file: SECRET\n    user_url: https://o.example/u\n",
		"github, an http user":    "public_signin: true\n" + base("github", "    user_url: http://api.example/user\n"+pub),
	} {
		if _, err := loadProviders(pf.write(t, body, 0o600), testIssuerURL); err == nil {
			t.Errorf("%s: loaded", name)
		} else if strings.Contains(name, "x before") && !strings.Contains(err.Error(), "/2/users/me") {
			t.Errorf("x: %v", err)
		}
	}
}

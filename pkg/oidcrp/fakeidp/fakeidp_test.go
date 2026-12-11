// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package fakeidp_test

import (
	"context"
	"testing"
	"time"

	"unheaded/pkg/oidcrp"
	"unheaded/pkg/oidcrp/fakeidp"
)

// The fake is honest by default: its discovery checks, its JWKS holds the
// three keys, and a login through it succeeds; each switch is a change
// from that, tested by pkg/oidcrp.
func TestHonestByDefault(t *testing.T) {
	f := fakeidp.New(t, "c", "https://k.example/cb")
	fe, err := oidcrp.NewFetcher(oidcrp.FetchConfig{PinnedCAPEM: f.CAPEM, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	m, err := fe.Discover(context.Background(), f.URL)
	if err != nil {
		t.Fatal(err)
	}
	if m.TokenEndpoint != f.URL+"/token" || m.JWKSURI != f.URL+"/jwks" {
		t.Fatalf("metadata %+v", m)
	}
	f.ClientSecret = "s"
	rp, err := oidcrp.New([]oidcrp.ProviderConfig{{ID: "f", Issuer: f.URL, ClientID: "c", RedirectURI: "https://k.example/cb",
		ClientSecret: "s", PinnedCAPEM: f.CAPEM, AllowPrivate: true, Timeout: 2 * time.Second}}, oidcrp.Options{})
	if err != nil {
		t.Fatal(err)
	}
	u, h, err := rp.Begin(context.Background(), "f")
	if err != nil {
		t.Fatal(err)
	}
	id, err := rp.Finish(context.Background(), "f", f.Callback(t, u), h)
	if err != nil || id.Subject == "" || f.JWKSCalls.Load() != 1 || f.TokenCalls.Load() != 1 || f.AuthorizeCalls.Load() != 1 {
		t.Fatalf("honest login: %+v %v", id, err)
	}
}

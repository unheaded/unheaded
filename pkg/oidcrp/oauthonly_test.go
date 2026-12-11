// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/oidcrp"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Step 143: an OAuth-only provider (GitHub, Discord, X) for
// public sign-in: the code flow with PKCE and state, then one GET to the
// fixed user endpoint; the person is the numeric account id, never a
// handle; the access token is used once and kept nowhere.

func oauthProvider(f *fakeidp.IDP, shape string) oidcrp.ProviderConfig {
	f.ClientSecret = "oauth-secret"
	idPath := "id"
	if shape == "x" {
		idPath = "data.id"
	}
	return oidcrp.ProviderConfig{ID: "gh", Issuer: f.URL, ClientID: clientID, RedirectURI: cbA, ClientSecret: f.ClientSecret,
		PinnedCAPEM: f.CAPEM, AllowPrivate: true, Timeout: 2 * time.Second,
		OAuth: &oidcrp.OAuthEndpoints{AuthorizeURL: f.URL + "/authorize", ExchangeURL: f.URL + "/token", UserURL: f.URL + "/user", IDPath: idPath}}
}

func oauthLogin(t *testing.T, f *fakeidp.IDP, shape string) (*oidcrp.Identity, error) {
	t.Helper()
	rp := newRP(t, nil, oauthProvider(f, shape))
	u, h, err := rp.Begin(context.Background(), "gh")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(u, "nonce=") {
		t.Fatal("a nonce sent to an OAuth-only provider")
	}
	return rp.Finish(context.Background(), "gh", f.Callback(t, u), h)
}

func TestOAuthOnlyShapes(t *testing.T) {
	for _, shape := range []string{"github", "discord", "x"} {
		f := fakeidp.New(t, clientID, cbA)
		f.Set(fakeidp.Switches{OAuthOnly: true, UserShape: shape})
		f.As(fakeidp.Person{Sub: "583231", Name: "Octo Cat"})
		id, err := oauthLogin(t, f, shape)
		if err != nil {
			t.Fatalf("%s: %v", shape, err)
		}
		if id.Subject != "583231" || id.Provider != "gh" || id.Email != "" {
			t.Fatalf("%s: %+v", shape, id)
		}
		// Only the account's name goes into the identity: never the access
		// token, never the handle.
		wantName := map[string]string{"github": "Octo Cat", "x": "Octo Cat", "discord": ""}[shape]
		if id.Name != wantName {
			t.Fatalf("%s: name %q, want %q", shape, id.Name, wantName)
		}
		if f.UserCalls.Load() != 1 {
			t.Fatalf("%s: the user endpoint was called %d times", shape, f.UserCalls.Load())
		}
	}
}

func TestOAuthOnlyRefusals(t *testing.T) {
	for name, sw := range map[string]fakeidp.Switches{
		"an id of letters":      {UserReply: `{"id":"octo","login":"octo"}`},
		"a handle, no id":       {UserReply: `{"login":"octo","name":"x"}`},
		"a negative id":         {UserReply: `{"id":-5}`},
		"a fractional id":       {UserReply: `{"id":1.5}`},
		"an id of 21 digits":    {UserReply: `{"id":"123456789012345678901"}`},
		"an empty id":           {UserReply: `{"id":""}`},
		"the id twice":          {UserReply: `{"id":1,"id":2}`},
		"text after the reply":  {UserReply: `{"id":1} {}`},
		"a reply over 64 KiB":   {UserReply: `{"id":1,"pad":"` + strings.Repeat("p", 65<<10) + `"}`},
		"not JSON":              {UserReply: `id=1`},
		"a redirect to http":    {UserRedirectHTTP: true},
		"the provider says no":  {AuthorizeError: "access_denied"},
		"an x reply without id": {UserReply: `{"data":{"username":"x"}}`},
	} {
		f := fakeidp.New(t, clientID, cbA)
		sw.OAuthOnly = true
		f.Set(sw)
		f.As(fakeidp.Person{Sub: "1"})
		if id, err := oauthLogin(t, f, "github"); err == nil {
			t.Errorf("%s: accepted %+v", name, id)
		}
	}
	// X's shape: data.id, a top-level id is not read.
	f := fakeidp.New(t, clientID, cbA)
	f.Set(fakeidp.Switches{OAuthOnly: true, UserReply: `{"id":"5","data":{"username":"x"}}`})
	if id, err := oauthLogin(t, f, "x"); err == nil {
		t.Fatalf("x: a top-level id read as data.id: %+v", id)
	}
}

func TestOAuthOnlyReplayAndEndpoint(t *testing.T) {
	f := fakeidp.New(t, clientID, cbA)
	f.Set(fakeidp.Switches{OAuthOnly: true, ReplayCodes: true})
	f.As(fakeidp.Person{Sub: "77"})
	rp := newRP(t, nil, oauthProvider(f, "github"))
	u, h, _ := rp.Begin(context.Background(), "gh")
	q := f.Callback(t, u)
	if _, err := rp.Finish(context.Background(), "gh", q, h); err != nil {
		t.Fatal(err)
	}
	if _, err := rp.Finish(context.Background(), "gh", q, h); !errors.Is(err, oidcrp.ErrState) {
		t.Fatalf("a replayed callback: %v", err)
	}
	// The token reply's "user_url" (the fake names an evil one) is never
	// followed: the user endpoint comes from the preset or the providers
	// file only. The fake's own /user was called; nothing else was reached.
	if f.UserCalls.Load() != 1 {
		t.Fatalf("user endpoint calls %d", f.UserCalls.Load())
	}
}

func TestOAuthPresets(t *testing.T) {
	for _, name := range []string{"github", "discord", "x"} {
		p, ok := oidcrp.OAuthPreset(name)
		if !ok {
			t.Fatalf("no preset %s", name)
		}
		for _, u := range []string{p.AuthorizeURL, p.ExchangeURL, p.UserURL} {
			if _, err := oidcrp.CheckURL(u); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if p.IDPath != "id" && p.IDPath != "data.id" {
			t.Fatalf("%s: id path %q", name, p.IDPath)
		}
	}
	if _, ok := oidcrp.OAuthPreset("facebook"); ok {
		t.Fatal("a preset for an unknown provider")
	}
}

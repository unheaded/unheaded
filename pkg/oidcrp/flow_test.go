// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/oidcrp"
	"unheaded/pkg/oidcrp/fakeidp"
)

// S-FEDERATE Steps 59 and 67: Begin and Finish against the fake provider.

const cbA, cbB = "https://kingdom.example/federation/a/callback", "https://kingdom.example/federation/b/callback"

type skewClock struct {
	mu  sync.Mutex
	off time.Duration
}

func (c *skewClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return time.Now().Add(c.off) }
func (c *skewClock) Add(d time.Duration) {
	c.mu.Lock()
	c.off += d
	c.mu.Unlock()
}

func providerFor(id string, f *fakeidp.IDP, cb string) oidcrp.ProviderConfig {
	f.ClientSecret = "secret-of-" + id
	return oidcrp.ProviderConfig{ID: id, Issuer: f.URL, ClientID: clientID, RedirectURI: cb, ClientSecret: f.ClientSecret,
		PinnedCAPEM: f.CAPEM, AllowPrivate: true, Timeout: 2 * time.Second}
}

func newRP(t *testing.T, clk *skewClock, cfgs ...oidcrp.ProviderConfig) *oidcrp.RP {
	t.Helper()
	o := oidcrp.Options{}
	if clk != nil {
		o.Now = clk.Now
	}
	rp, err := oidcrp.New(cfgs, o)
	if err != nil {
		t.Fatal(err)
	}
	return rp
}

func login(t *testing.T, rp *oidcrp.RP, f *fakeidp.IDP, id string) (*oidcrp.Identity, error) {
	t.Helper()
	u, h, err := rp.Begin(context.Background(), id)
	if err != nil {
		return nil, err
	}
	return rp.Finish(context.Background(), id, f.Callback(t, u), h)
}

func TestFlowHappyPath(t *testing.T) {
	f := fakeidp.New(t, clientID, cbA)
	f.As(fakeidp.Person{Sub: "00u1", Name: "Jo Doe", Email: "jo@example.org", EmailVerified: true, Groups: []string{"g-1", "g-2"}, Tid: "tenant-9"})
	rp := newRP(t, nil, providerFor("a", f, cbA))
	u, h, err := rp.Begin(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	pu, _ := url.Parse(u)
	q := pu.Query()
	for _, k := range []string{"state", "nonce", "code_challenge"} {
		if len(q.Get(k)) < 43 {
			t.Fatalf("%s = %q", k, q.Get(k))
		}
	}
	if q.Get("code_challenge_method") != "S256" || q.Get("scope") != "openid profile email" || q.Get("redirect_uri") != cbA || q.Has("code_verifier") {
		t.Fatalf("authorization URL %v", q)
	}
	id, err := rp.Finish(context.Background(), "a", f.Callback(t, u), h)
	if err != nil {
		t.Fatal(err)
	}
	if id.Provider != "a" || id.Issuer != f.URL || id.Subject != "00u1" || id.Name != "Jo Doe" || id.Email != "jo@example.org" ||
		!id.EmailVerified || len(id.Groups) != 2 || id.Tenant != "tenant-9" {
		t.Fatalf("identity %+v", id)
	}
}

func TestFlowEveryAlgorithmAndPrivateKeyJWT(t *testing.T) {
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	_, edk, _ := ed25519.GenerateKey(rand.Reader)
	for name, key := range map[string]crypto.Signer{"ES256 client": ek, "EdDSA client": edk} {
		for _, alg := range []string{"RS256", "PS256", "ES256", "EdDSA"} {
			f := fakeidp.New(t, clientID, cbA)
			f.Set(fakeidp.Switches{Alg: alg, AtHash: true})
			f.ClientPub = key.Public()
			cfg := providerFor("a", f, cbA)
			f.ClientSecret = ""
			cfg.ClientSecret, cfg.ClientKey = "", key
			if _, err := login(t, newRP(t, nil, cfg), f, "a"); err != nil {
				t.Fatalf("%s, %s token: %v", name, alg, err)
			}
		}
	}
	// A client secret the provider does not take.
	f := fakeidp.New(t, clientID, cbA)
	cfg := providerFor("a", f, cbA)
	cfg.ClientSecret = "wrong"
	if _, err := login(t, newRP(t, nil, cfg), f, "a"); !errors.Is(err, oidcrp.ErrToken) {
		t.Fatalf("a wrong client secret: %v", err)
	}
}

func TestFlowTokenSwitchesRefused(t *testing.T) {
	cases := map[string]fakeidp.Switches{
		"wrong iss":           {Iss: "https://other.example"},
		"wrong aud":           {Aud: []string{"another-client"}},
		"several aud no azp":  {Aud: []string{clientID, "other"}},
		"wrong azp":           {Aud: []string{clientID, "other"}, Azp: "other"},
		"expired":             {ExpIn: -5 * time.Minute},
		"not yet valid":       {NbfIn: 5 * time.Minute},
		"iat in the future":   {IatIn: 5 * time.Minute},
		"no nonce":            {OmitNonce: true},
		"wrong nonce":         {WrongNonce: true},
		"alg none":            {Alg: "none"},
		"HS256 with the pub":  {Alg: "HS256"},
		"key type mismatch":   {KeyTypeMismatch: true},
		"unknown kid":         {UnknownKid: true},
		"9 KiB token":         {PadTo: 9 << 10},
		"wrong at_hash":       {WrongAtHash: true},
		"100 keys in JWKS":    {JWKSExtraKeys: 100},
		"100 KiB JWKS":        {JWKSPadBytes: 100 << 10},
		"JWKS redirects":      {JWKSRedirectHTTP: true},
		"discovery's issuer":  {DiscoveryIssuer: "https://accounts.example.evil"},
		"http endpoints":      {EndpointsHTTP: true},
		"provider says no":    {AuthorizeError: "access_denied"},
		"iss response wrong":  {IssParam: "wrong"},
		"iss promised absent": {AdvertiseIssParam: true},
	}
	for name, sw := range cases {
		f := fakeidp.New(t, clientID, cbA)
		f.Set(sw)
		rp := newRP(t, nil, providerFor("a", f, cbA))
		u, h, err := rp.Begin(context.Background(), "a")
		if err != nil {
			continue // refused at discovery: good
		}
		if id, err := rp.Finish(context.Background(), "a", f.Callback(t, u), h); err == nil {
			t.Errorf("%s: accepted %+v", name, id)
		}
	}
	// RFC 9207 iss right, promised or not: accepted.
	for _, sw := range []fakeidp.Switches{{IssParam: "right"}, {IssParam: "right", AdvertiseIssParam: true}} {
		f := fakeidp.New(t, clientID, cbA)
		f.Set(sw)
		if _, err := login(t, newRP(t, nil, providerFor("a", f, cbA)), f, "a"); err != nil {
			t.Fatalf("iss %+v: %v", sw, err)
		}
	}
}

func TestFlowMixUp(t *testing.T) {
	fa := fakeidp.New(t, clientID, cbA)
	fb := fakeidp.New(t, clientID, cbB)
	rp := newRP(t, nil, providerFor("a", fa, cbA), providerFor("b", fb, cbB))
	// A state begun at b, brought to a's callback.
	u, h, err := rp.Begin(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.Finish(context.Background(), "a", fb.Callback(t, u), h); !errors.Is(err, oidcrp.ErrMixUp) {
		t.Fatalf("b's state at a: %v", err)
	}
	if fa.TokenCalls.Load() != 0 || fb.TokenCalls.Load() != 0 {
		t.Fatalf("a mix-up reached a token endpoint: a %d, b %d", fa.TokenCalls.Load(), fb.TokenCalls.Load())
	}
	// The state is spent: b's own callback now fails too.
	if _, err := rp.Finish(context.Background(), "b", fb.Callback(t, u), h); !errors.Is(err, oidcrp.ErrState) {
		t.Fatalf("after the mix-up: %v", err)
	}
	// An honest login at a redeems at a's token endpoint only.
	if _, err := login(t, rp, fa, "a"); err != nil {
		t.Fatal(err)
	}
	if fa.TokenCalls.Load() != 1 || fb.TokenCalls.Load() != 0 {
		t.Fatalf("token calls a %d, b %d", fa.TokenCalls.Load(), fb.TokenCalls.Load())
	}
	// a's code under b's callback with b's state: b's token endpoint is
	// asked, and refuses a code it never issued.
	ua, _, _ := rp.Begin(context.Background(), "a")
	qa := fa.Callback(t, ua)
	ub, hb, _ := rp.Begin(context.Background(), "b")
	qb := fb.Callback(t, ub)
	qb.Set("code", qa.Get("code"))
	if _, err := rp.Finish(context.Background(), "b", qb, hb); !errors.Is(err, oidcrp.ErrToken) {
		t.Fatalf("a's code at b: %v", err)
	}
}

func TestFlowState(t *testing.T) {
	clk := &skewClock{}
	f := fakeidp.New(t, clientID, cbA)
	f.Set(fakeidp.Switches{ReplayCodes: true})
	rp := newRP(t, clk, providerFor("a", f, cbA))
	ctx := context.Background()

	// A replayed callback: the provider would take the code again; the
	// state is spent.
	u, h, _ := rp.Begin(ctx, "a")
	q := f.Callback(t, u)
	if _, err := rp.Finish(ctx, "a", q, h); err != nil {
		t.Fatal(err)
	}
	if _, err := rp.Finish(ctx, "a", q, h); !errors.Is(err, oidcrp.ErrState) {
		t.Fatalf("replay: %v", err)
	}
	// Another browser's handle; no handle; a state not this browser's.
	u1, h1, _ := rp.Begin(ctx, "a")
	_, h2, _ := rp.Begin(ctx, "a")
	q1 := f.Callback(t, u1)
	if _, err := rp.Finish(ctx, "a", q1, h2); !errors.Is(err, oidcrp.ErrState) {
		t.Fatalf("another browser's handle: %v", err)
	}
	if _, err := rp.Finish(ctx, "a", q1, ""); !errors.Is(err, oidcrp.ErrState) {
		t.Fatalf("no handle: %v", err)
	}
	q1.Set("state", q1.Get("state")+"x")
	if _, err := rp.Finish(ctx, "a", q1, h1); !errors.Is(err, oidcrp.ErrState) {
		t.Fatalf("wrong state: %v", err)
	}
	// Expired.
	u3, h3, _ := rp.Begin(ctx, "a")
	q3 := f.Callback(t, u3)
	clk.Add(11 * time.Minute)
	if _, err := rp.Finish(ctx, "a", q3, h3); !errors.Is(err, oidcrp.ErrState) {
		t.Fatalf("expired: %v", err)
	}
}

func TestFlowStallIsATimeout(t *testing.T) {
	f := fakeidp.New(t, clientID, cbA)
	f.Set(fakeidp.Switches{Stall: 30 * time.Second})
	cfg := providerFor("a", f, cbA)
	cfg.Timeout = 500 * time.Millisecond
	rp := newRP(t, nil, cfg)
	start := time.Now()
	if _, err := login(t, rp, f, "a"); err == nil {
		t.Fatal("a stalled token endpoint gave an identity")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the stall held the login for %s", d)
	}
}

func TestJWKSRefetchedAtMostOnceAMinute(t *testing.T) {
	clk := &skewClock{}
	f := fakeidp.New(t, clientID, cbA)
	rp := newRP(t, clk, providerFor("a", f, cbA))
	if _, err := login(t, rp, f, "a"); err != nil {
		t.Fatal(err)
	}
	f.Set(fakeidp.Switches{RandomKid: true})
	for i := 0; i < 5; i++ {
		if _, err := login(t, rp, f, "a"); err == nil {
			t.Fatal("a token with an unknown kid accepted")
		}
	}
	// The first login fetched the set; five unknown kids within the minute
	// fetch nothing more.
	if n := f.JWKSCalls.Load(); n != 1 {
		t.Fatalf("JWKS fetched %d times for five unknown kids within a minute of the last fetch, want 1", n)
	}
	clk.Add(61 * time.Second)
	for i := 0; i < 3; i++ {
		_, _ = login(t, rp, f, "a")
	}
	if n := f.JWKSCalls.Load(); n != 2 {
		t.Fatalf("a minute on, three unknown kids: %d fetches, want 2", n)
	}
}

// Step 67: a provider at a private address is refused unless its entry
// says allow_private; so is a discovery document naming http.
func TestPrivateAddressNeedsAllowPrivate(t *testing.T) {
	f := fakeidp.New(t, clientID, cbA)
	cfg := providerFor("a", f, cbA)
	cfg.AllowPrivate = false
	if _, _, err := newRP(t, nil, cfg).Begin(context.Background(), "a"); !errors.Is(err, oidcrp.ErrNotAllowed) {
		t.Fatalf("a loopback provider without allow_private: %v", err)
	}
	if _, _, err := newRP(t, nil, providerFor("a", f, cbA)).Begin(context.Background(), "a"); err != nil {
		t.Fatalf("with allow_private: %v", err)
	}
}

func TestProviderConfigRefused(t *testing.T) {
	f := fakeidp.New(t, clientID, cbA)
	ek, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	good := providerFor("a", f, cbA)
	for name, mod := range map[string]func(*oidcrp.ProviderConfig){
		"id with a colon":      func(c *oidcrp.ProviderConfig) { c.ID = "a:b" },
		"empty id":             func(c *oidcrp.ProviderConfig) { c.ID = "" },
		"http issuer":          func(c *oidcrp.ProviderConfig) { c.Issuer = "http://idp.example" },
		"http redirect":        func(c *oidcrp.ProviderConfig) { c.RedirectURI = "http://k.example/cb" },
		"no client id":         func(c *oidcrp.ProviderConfig) { c.ClientID = "" },
		"no client auth":       func(c *oidcrp.ProviderConfig) { c.ClientSecret = "" },
		"both client auths":    func(c *oidcrp.ProviderConfig) { c.ClientKey = ek },
		"P-384 client key":     func(c *oidcrp.ProviderConfig) { c.ClientSecret = ""; c.ClientKey = ek },
		"a pinned CA, not PEM": func(c *oidcrp.ProviderConfig) { c.PinnedCAPEM = []byte("junk") },
	} {
		c := good
		mod(&c)
		if _, err := oidcrp.New([]oidcrp.ProviderConfig{c}, oidcrp.Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := oidcrp.New([]oidcrp.ProviderConfig{good, good}, oidcrp.Options{}); err == nil {
		t.Error("a provider twice: accepted")
	}
	if _, _, err := newRP(t, nil, good).Begin(context.Background(), "nope"); err == nil {
		t.Error("Begin at an unknown provider")
	}
}

// Step 68: the package logs nothing; its errors name no code, verifier,
// nonce, client secret or token.
func TestNoSecretsInErrors(t *testing.T) {
	f := fakeidp.New(t, clientID, cbA)
	cfg := providerFor("a", f, cbA)
	cfg.ClientSecret = "the-wrong-client-secret"
	rp := newRP(t, nil, cfg)
	u, h, err := rp.Begin(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	q := f.Callback(t, u)
	pu, _ := url.Parse(u)
	_, err = rp.Finish(context.Background(), "a", q, h)
	if err == nil {
		t.Fatal("a wrong client secret logged in")
	}
	for name, s := range map[string]string{"code": q.Get("code"), "state": q.Get("state"), "nonce": pu.Query().Get("nonce"),
		"challenge": pu.Query().Get("code_challenge"), "secret": cfg.ClientSecret, "handle": h} {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("the error names the %s: %v", name, err)
		}
	}
	for _, s := range []fakeidp.Switches{{WrongNonce: true}, {Iss: "https://x.example"}, {Alg: "HS256"}} {
		f2 := fakeidp.New(t, clientID, cbA)
		f2.Set(s)
		rp2 := newRP(t, nil, providerFor("a", f2, cbA))
		u2, h2, _ := rp2.Begin(context.Background(), "a")
		q2 := f2.Callback(t, u2)
		_, err := rp2.Finish(context.Background(), "a", q2, h2)
		if err == nil || strings.Contains(err.Error(), q2.Get("code")) || strings.Contains(err.Error(), "eyJ") {
			t.Fatalf("%+v: %v", s, err)
		}
	}
}

// Review F11: a provider whose discovery fails is asked again only after
// the backoff, not by every login.
func TestDiscoveryFailureBacksOff(t *testing.T) {
	clk := &skewClock{}
	f := fakeidp.New(t, clientID, cbA)
	f.Set(fakeidp.Switches{DiscoveryIssuer: "https://wrong.example"})
	rp := newRP(t, clk, providerFor("a", f, cbA))
	for i := 0; i < 5; i++ {
		if _, _, err := rp.Begin(context.Background(), "a"); err == nil {
			t.Fatal("a wrong discovery issuer began a login")
		}
	}
	if n := f.DiscoveryCalls.Load(); n != 1 {
		t.Fatalf("five logins fetched discovery %d times, want 1", n)
	}
	f.Set(fakeidp.Switches{})
	clk.Add(31 * time.Second)
	if _, _, err := rp.Begin(context.Background(), "a"); err != nil {
		t.Fatalf("after the backoff, a fixed provider: %v", err)
	}
}

// A parameter sent twice, or a code beside an error, is refused before the
// provider is asked: the two halves of a front could each read another one.
func TestFlowAmbiguousCallbackRefused(t *testing.T) {
	f := fakeidp.New(t, clientID, cbA)
	f.Set(fakeidp.Switches{IssParam: "right"})
	rp := newRP(t, nil, providerFor("a", f, cbA))
	for name, c := range map[string]struct {
		edit func(url.Values)
		want error
	}{
		"state twice":         {func(q url.Values) { q.Add("state", "x") }, oidcrp.ErrState},
		"iss twice":           {func(q url.Values) { q.Add("iss", "https://other.example") }, oidcrp.ErrIssResp},
		"code twice":          {func(q url.Values) { q.Add("code", "x") }, oidcrp.ErrToken},
		"a code of 2049":      {func(q url.Values) { q.Set("code", strings.Repeat("c", 2049)) }, oidcrp.ErrToken},
		"an error and a code": {func(q url.Values) { q.Set("error", "access_denied") }, oidcrp.ErrDenied},
	} {
		u, h, err := rp.Begin(context.Background(), "a")
		if err != nil {
			t.Fatal(err)
		}
		q := f.Callback(t, u)
		c.edit(q)
		if _, err := rp.Finish(context.Background(), "a", q, h); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if n := f.TokenCalls.Load(); n != 0 {
		t.Errorf("the token endpoint was asked %d times", n)
	}
}

func TestFlowUnverifiedEmailStaysUnverified(t *testing.T) {
	f := fakeidp.New(t, clientID, cbA)
	f.As(fakeidp.Person{Sub: "1", Email: "jo@example.org"})
	id, err := login(t, newRP(t, nil, providerFor("a", f, cbA)), f, "a")
	if err != nil || id.Email != "jo@example.org" || id.EmailVerified {
		t.Fatalf("%+v, %v: want the address, not verified", id, err)
	}
}

// Discovery is read again after an hour; one that went wrong since does not
// lock people out.
func TestDiscoveryIsReadAgainAndKept(t *testing.T) {
	clk := &skewClock{}
	f := fakeidp.New(t, clientID, cbA)
	rp := newRP(t, clk, providerFor("a", f, cbA))
	begin := func(want int64) {
		t.Helper()
		if _, _, err := rp.Begin(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
		if n := f.DiscoveryCalls.Load(); int64(n) != want {
			t.Fatalf("discovery read %d times, want %d", n, want)
		}
	}
	begin(1)
	begin(1)
	clk.Add(time.Hour)
	begin(2)
	f.Set(fakeidp.Switches{DiscoveryIssuer: "https://wrong.example"})
	clk.Add(time.Hour)
	begin(3)
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package campaigns

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
)

func allTokenChecks() []string {
	var out []string
	for _, tc := range tokenCases {
		out = append(out, tc.name)
	}
	return out
}

// tokenTarget runs D1 against h, signing as lich, and returns its result.
func tokenTarget(t *testing.T, f *authtest.Fixture, h http.Handler) CampaignResult {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewRunner(Config{
		GatewayAddr: srv.URL, TokenKeyFile: filepath.Join(f.Keys, "lich.key"), TokenCaller: "lich", TokenAudience: "timeguru",
	}).Run(context.Background(), []string{"d1"})[0]
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

// The handler every service is built with refuses each of the bad tokens.
func TestTokens_TheRealHandlerRefuses(t *testing.T) {
	authtest.Isolate(t)
	f := authtest.New(t, "timeguru", "lich")
	h, err := auth.NewServiceHandler(okHandler(), f.Config("timeguru", "lich"), auth.ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	r := tokenTarget(t, f, h)
	if len(r.Findings)+len(r.NotTested) != 0 || r.TestsPassed != 5+len(tokenCases) || r.Error != "" {
		t.Fatalf("a sound service: %+v", r)
	}
	if !slices.Equal(r.Notes, []string{replayNote}) {
		t.Errorf("notes %q, want the one about replay", r.Notes)
	}
	if rep := GenerateReport([]CampaignResult{r}); !strings.Contains(rep, replayNote) {
		t.Errorf("the report does not say that replay is not tested:\n%s", rep)
	}
}

// weak is a verifier with the rules in skip left out.
func weak(pub ed25519.PublicKey, skip ...string) http.Handler {
	without := func(rule string) bool { return slices.Contains(skip, rule) }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refuse := func() { w.WriteHeader(http.StatusUnauthorized) }
		token, err := auth.BearerToken(r)
		if err != nil {
			refuse()
			return
		}
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			refuse()
			return
		}
		var hdr auth.JWTHeader
		var c auth.JWTClaims
		for i, v := range []any{&hdr, &c} {
			raw, err := base64.RawURLEncoding.DecodeString(parts[i])
			if err != nil || json.Unmarshal(raw, v) != nil {
				refuse()
				return
			}
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		signed := hdr.Alg == "EdDSA" && (without("signature") || ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig))
		switch {
		case !signed && !(hdr.Alg == "none" && without("alg")),
			!without("exp") && time.Now().Unix() > c.Exp,
			!without("aud") && c.Aud != "timeguru",
			!without("iss") && c.Iss != auth.EdDSAServiceIssuer:
			refuse()
		}
	})
}

// A service that leaves one rule out is found, by the test of that rule.
func TestTokens_AWeakHandlerIsFound(t *testing.T) {
	f := authtest.New(t, "timeguru", "lich")
	key, _, err := auth.LoadPrivateKey(filepath.Join(f.Keys, "lich.key"))
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := key.Public().(ed25519.PublicKey)
	for _, c := range []struct {
		skip string
		want []string
	}{
		{"", nil},
		{"exp", []string{"D1-006 Expired token accepted"}},
		{"signature", []string{"D1-007 Altered token accepted", "D1-008 Token signed by an unknown key accepted"}},
		{"aud", []string{"D1-009 Token for another service accepted"}},
		{"iss", []string{"D1-010 Token from another issuer accepted"}},
		{"alg", []string{"D1-011 Unsigned token accepted"}},
	} {
		r := tokenTarget(t, f, weak(pub, c.skip))
		if got := titles(r); !slices.Equal(got, c.want) || len(r.NotTested) != 0 {
			t.Errorf("without %q: findings %q, want %q; not tested %q", c.skip, got, c.want, r.NotTested)
		}
	}
}

// A service that refuses everything, or a missing key, proves nothing.
func TestTokens_NoGoodTokenIsNoPass(t *testing.T) {
	f := authtest.New(t, "timeguru", "lich")
	refuseAll := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	r := tokenTarget(t, f, refuseAll)
	if !slices.Equal(r.NotTested, allTokenChecks()) || len(r.Notes) != 2 || !strings.Contains(r.Notes[1], "401 to a good token") {
		t.Errorf("not tested %q, notes %q", r.NotTested, r.Notes)
	}
	srv := httptest.NewServer(refuseAll)
	defer srv.Close()
	r = NewRunner(Config{GatewayAddr: srv.URL}).Run(context.Background(), []string{"d1"})[0]
	if !slices.Equal(r.NotTested, allTokenChecks()) || len(r.Notes) != 2 || !strings.Contains(r.Notes[1], "-token-key") {
		t.Errorf("without a key: not tested %q, notes %q", r.NotTested, r.Notes)
	}
}

// The tests can be pointed at a service other than the gateway.
func TestTokens_AtTheirOwnURL(t *testing.T) {
	f := authtest.New(t, "timeguru", "lich")
	var asked []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer gateway.Close()
	service := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { asked = append(asked, r.URL.Path) }))
	defer service.Close()
	r := NewRunner(Config{
		GatewayAddr: gateway.URL, TokenURL: service.URL + "/x",
		TokenKeyFile: filepath.Join(f.Keys, "lich.key"), TokenCaller: "lich", TokenAudience: "timeguru",
	}).Run(context.Background(), []string{"d1"})[0]
	if len(r.Findings) != len(tokenCases) || r.Findings[0].Endpoint != service.URL+"/x" {
		t.Errorf("findings %+v", r.Findings)
	}
	if want := slices.Repeat([]string{"/x"}, 1+len(tokenCases)); !slices.Equal(asked, want) {
		t.Errorf("the service was asked %q", asked)
	}
}

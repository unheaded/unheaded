// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package campaigns

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"unheaded/pkg/auth"
)

// replayNote is in D1's result instead of a test: there is no rule to break.
const replayNote = "a replayed token is not tested: by design a token is good until it expires, and its audience stops its use at another service"

// goodTokenLife is how long the one valid token lives that the tests send.
const goodTokenLife = time.Minute

// tokenCase is one token that a service must refuse. It differs from a token
// the same service accepted in the one thing it is named after.
type tokenCase struct {
	name     string
	severity string
	title    string
	remedy   string
	make     func(s *tokenSigner) (string, error)
}

// tokenSigner makes tokens in the name of a caller the tested service trusts.
type tokenSigner struct {
	key      ed25519.PrivateKey
	kid      string
	caller   string
	audience string
	now      time.Time
}

func (s *tokenSigner) claims() *auth.JWTClaims {
	return &auth.JWTClaims{
		Sub: s.caller, Iss: auth.EdDSAServiceIssuer, Aud: s.audience,
		Iat: s.now.Unix(), Exp: s.now.Add(goodTokenLife).Unix(),
	}
}

// sign returns the good token, changed by change.
func (s *tokenSigner) sign(change func(*auth.JWTClaims)) (string, error) {
	c := s.claims()
	if change != nil {
		change(c)
	}
	return auth.SignEdDSA(s.key, s.kid, c)
}

// segment is v as one part of a token.
func segment(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

var tokenCases = []tokenCase{
	{"expired_token", "critical", "Expired token accepted", "Check exp on every request",
		func(s *tokenSigner) (string, error) {
			return s.sign(func(c *auth.JWTClaims) {
				c.Iat, c.Exp = s.now.Add(-2*time.Hour).Unix(), s.now.Add(-time.Hour).Unix()
			})
		}},
	{"altered_token", "critical", "Altered token accepted", "Verify the signature over the header and the claims as they were received",
		func(s *tokenSigner) (string, error) {
			good, err := s.sign(nil)
			if err != nil {
				return "", err
			}
			c := s.claims()
			c.Exp += 60
			payload, err := segment(c)
			if err != nil {
				return "", err
			}
			parts := strings.Split(good, ".")
			return parts[0] + "." + payload + "." + parts[2], nil
		}},
	{"wrong_key_token", "critical", "Token signed by an unknown key accepted", "Verify with the trusted key that kid names",
		func(s *tokenSigner) (string, error) {
			good, err := s.sign(nil)
			if err != nil {
				return "", err
			}
			_, other, err := ed25519.GenerateKey(nil)
			if err != nil {
				return "", err
			}
			signed := good[:strings.LastIndexByte(good, '.')]
			return signed + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(other, []byte(signed))), nil
		}},
	{"wrong_audience_token", "critical", "Token for another service accepted", "Require aud to be this service's name",
		func(s *tokenSigner) (string, error) {
			return s.sign(func(c *auth.JWTClaims) { c.Aud = "not-" + s.audience })
		}},
	{"wrong_issuer_token", "high", "Token from another issuer accepted", "Require iss to be the configured issuer",
		func(s *tokenSigner) (string, error) {
			return s.sign(func(c *auth.JWTClaims) { c.Iss = "not-" + auth.EdDSAServiceIssuer })
		}},
	{"unsigned_token", "critical", "Unsigned token accepted", "Accept EdDSA only, never alg none",
		func(s *tokenSigner) (string, error) {
			header, err := segment(auth.JWTHeader{Alg: "none", Typ: "JWT", Kid: s.kid})
			if err != nil {
				return "", err
			}
			payload, err := segment(s.claims())
			if err != nil {
				return "", err
			}
			return header + "." + payload + ".", nil
		}},
}

func refusedStatus(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden
}

// tokenStatus is what the service answers to a request that carries token.
func tokenStatus(ctx context.Context, url, token string) (int, error) {
	resp, err := doHTTPRequest(ctx, url, http.MethodGet, map[string]string{"Authorization": "Bearer " + token}, nil)
	if err != nil {
		return 0, err
	}
	return resp.StatusCode, nil
}

// tokenChecks are the checks of tokenCases. They are not tested without a key,
// or when the service does not take the good token: then a refusal of a bad one
// says nothing. The notes say why, and what is left out by design.
func tokenChecks(ctx context.Context, cfg Config) ([]check, []string) {
	notes := []string{replayNote}
	url := cfg.TokenURL
	if url == "" {
		url = cfg.GatewayAddr + "/api/v1/status"
	}
	signer, err := newTokenSigner(ctx, cfg, url)
	if err != nil {
		notes = append(notes, "no token tests: "+err.Error())
	}
	checks := make([]check, 0, len(tokenCases))
	for _, tc := range tokenCases {
		checks = append(checks, check{tc.name, func(ctx context.Context, _ Config) *Finding {
			if signer == nil {
				return notTested
			}
			token, err := tc.make(signer)
			if err != nil {
				return notTested
			}
			code, err := tokenStatus(ctx, url, token)
			switch {
			case err != nil, code == http.StatusTooManyRequests:
				return notTested
			case refusedStatus(code):
				return nil
			}
			return &Finding{
				Severity: tc.severity, Title: tc.title, Endpoint: url, Remediation: tc.remedy,
				Description: fmt.Sprintf("The service answered %d to it, as audience %q", code, cfg.TokenAudience),
			}
		}})
	}
	return checks, notes
}

// newTokenSigner loads the caller's key and proves that the service accepts a
// good token of its.
func newTokenSigner(ctx context.Context, cfg Config, url string) (*tokenSigner, error) {
	if cfg.TokenKeyFile == "" || cfg.TokenCaller == "" || cfg.TokenAudience == "" {
		return nil, errors.New("they need -token-key, -token-caller and -token-audience")
	}
	key, kid, err := auth.LoadPrivateKey(cfg.TokenKeyFile)
	if err != nil {
		return nil, err
	}
	s := &tokenSigner{key: key, kid: kid, caller: cfg.TokenCaller, audience: cfg.TokenAudience, now: time.Now()}
	good, err := s.sign(nil)
	if err != nil {
		return nil, err
	}
	code, err := tokenStatus(ctx, url, good)
	if err != nil {
		return nil, err
	}
	if refusedStatus(code) || code == http.StatusTooManyRequests || code >= http.StatusInternalServerError {
		return nil, fmt.Errorf("%s answered %d to a good token of %s", url, code, s.caller)
	}
	return s, nil
}

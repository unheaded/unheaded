// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Discovery (OpenID Connect Discovery 1.0, RFC 8414): the document's
// issuer must equal the configured issuer byte for byte, and every
// endpoint must be https; the endpoints are otherwise taken from the
// document. The document's URL is built from the configured issuer, never
// from a request.

const maxDiscoveryBytes = 64 << 10

// Metadata is the part of a provider's discovery document used.
type Metadata struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	UserinfoEndpoint      string   `json:"userinfo_endpoint"`
	EndSessionEndpoint    string   `json:"end_session_endpoint"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	// IssParameter is RFC 9207's authorization_response_iss_parameter_supported:
	// when true, an authorization response without iss is refused.
	IssParameter bool `json:"authorization_response_iss_parameter_supported"`
}

// ParseDiscovery checks a discovery document against the configured
// issuer.
func ParseDiscovery(raw []byte, issuer string) (*Metadata, error) {
	if len(raw) > maxDiscoveryBytes {
		return nil, fmt.Errorf("oidcrp: discovery larger than %d bytes", maxDiscoveryBytes)
	}
	if err := noDuplicateKeys(raw, Metadata{}); err != nil {
		return nil, fmt.Errorf("oidcrp: discovery: %w", err)
	}
	var m Metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("oidcrp: discovery: %w", err)
	}
	if m.Issuer != issuer {
		return nil, fmt.Errorf("oidcrp: discovery names issuer %q, configured %q", m.Issuer, issuer)
	}
	for name, e := range map[string]string{"authorization_endpoint": m.AuthorizationEndpoint, "token_endpoint": m.TokenEndpoint, "jwks_uri": m.JWKSURI} {
		if _, err := CheckURL(e); err != nil {
			return nil, fmt.Errorf("oidcrp: discovery %s: %w", name, err)
		}
	}
	for name, e := range map[string]string{"userinfo_endpoint": m.UserinfoEndpoint, "end_session_endpoint": m.EndSessionEndpoint} {
		if e == "" {
			continue
		}
		if _, err := CheckURL(e); err != nil {
			return nil, fmt.Errorf("oidcrp: discovery %s: %w", name, err)
		}
	}
	if len(m.CodeChallengeMethods) > 0 {
		ok := false
		for _, c := range m.CodeChallengeMethods {
			ok = ok || c == "S256"
		}
		if !ok {
			return nil, fmt.Errorf("oidcrp: the provider does not offer PKCE S256")
		}
	}
	return &m, nil
}

// Discover fetches and checks a provider's discovery document.
func (f *Fetcher) Discover(ctx context.Context, issuer string) (*Metadata, error) {
	if _, err := CheckURL(issuer); err != nil {
		return nil, err
	}
	raw, err := f.get(ctx, strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration", maxDiscoveryBytes)
	if err != nil {
		return nil, fmt.Errorf("oidcrp: discovery of %s: %w", issuer, err)
	}
	return ParseDiscovery(raw, issuer)
}

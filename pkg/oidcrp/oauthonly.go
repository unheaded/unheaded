// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

// An OAuth-only provider (ADR-158 section 2a: GitHub, Discord, X) signs
// nothing a relying party can check: there is no ID token. It is admitted
// for public sign-in only (the issuer refuses anything else), and the
// person is the provider's numeric account id read from its fixed account
// endpoint with the access token, never a handle, which can be renamed and
// reused. The access token is used for that one call and kept nowhere.

// maxUserReply caps the account endpoint's answer.
const maxUserReply = 64 << 10

// OAuthEndpoints are an OAuth-only provider's three URLs and where the
// account id is in the account endpoint's answer ("id", or "data.id").
type OAuthEndpoints struct {
	AuthorizeURL string
	ExchangeURL  string // the token endpoint: where the code is exchanged
	UserURL      string
	IDPath       string
	// Scopes are the preset's scopes; nothing else is asked for.
	Scopes []string
}

// The presets. Their URLs are checked against each provider's current
// documentation before they are first used (S-FEDERATE Phase 12); this
// package sends nothing to them by itself.
var oauthPresets = map[string]OAuthEndpoints{
	"github": {
		AuthorizeURL: "https://github.com/login/oauth/authorize",
		ExchangeURL:  "https://github.com/login/oauth/access_token",
		UserURL:      "https://api.github.com/user",
		IDPath:       "id",
	},
	"discord": {
		AuthorizeURL: "https://discord.com/oauth2/authorize",
		ExchangeURL:  "https://discord.com/api/oauth2/token",
		UserURL:      "https://discord.com/api/users/@me",
		IDPath:       "id",
		Scopes:       []string{"identify"},
	},
	"x": {
		AuthorizeURL: "https://x.com/i/oauth2/authorize",
		ExchangeURL:  "https://api.x.com/2/oauth2/token",
		UserURL:      "https://api.x.com/2/users/me",
		IDPath:       "data.id",
		Scopes:       []string{"users.read", "tweet.read"},
	},
}

// OAuthPreset is the preset for name (github, discord, x).
func OAuthPreset(name string) (OAuthEndpoints, bool) {
	p, ok := oauthPresets[name]
	if ok {
		p.Scopes = append([]string(nil), p.Scopes...)
	}
	return p, ok
}

func checkOAuth(o *OAuthEndpoints) error {
	for _, u := range []string{o.AuthorizeURL, o.ExchangeURL, o.UserURL} {
		if _, err := CheckURL(u); err != nil {
			return err
		}
	}
	if o.IDPath != "id" && o.IDPath != "data.id" {
		return fmt.Errorf("oidcrp: id path %q: id or data.id", o.IDPath)
	}
	return nil
}

// accountID reads the numeric account id at path from the account
// endpoint's answer: strict JSON (no member twice, nothing after it), the
// id as a JSON number or string of 1 to 20 decimal digits.
func accountID(raw []byte, path string) (id, name string, err error) {
	bad := func(why string) (string, string, error) {
		return "", "", fmt.Errorf("%w: the account endpoint's answer: %s", ErrToken, why)
	}
	if len(raw) > maxUserReply {
		return bad("over 64 KiB")
	}
	if err := noDuplicateKeys(raw, nil); err != nil {
		return bad("not one strict JSON object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return bad("not a JSON object")
	}
	if p, ok := strings.CutPrefix(path, "data."); ok {
		inner, found := obj["data"]
		if !found || noDuplicateKeys(inner, nil) != nil {
			return bad("no data object")
		}
		obj = nil
		if err := json.Unmarshal(inner, &obj); err != nil {
			return bad("no data object")
		}
		path = p
	}
	v, ok := obj[path]
	if !ok {
		return bad("no account id")
	}
	s := strings.Trim(string(v), `"`)
	if len(s) == 0 || len(s) > 20 || len(v) > 22 {
		return bad("the account id is not 1 to 20 digits")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return bad("the account id is not decimal digits")
		}
	}
	if v[0] == '"' && (len(v) < 2 || v[len(v)-1] != '"') {
		return bad("a malformed id")
	}
	if n, ok := obj["name"]; ok {
		_ = json.Unmarshal(n, &name)
	}
	return s, clipName(name), nil
}

// clipName is s in at most 255 bytes, never ending inside a character.
func clipName(s string) string {
	if len(s) <= 255 {
		return s
	}
	n := 255
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// finishOAuth is Finish's half for an OAuth-only provider, after the
// state, error and code checks: the code for an access token, the access
// token for the account id, then the access token is dropped.
func (rp *RP) finishOAuth(ctx context.Context, p *provider, m *Metadata, code, verifier string) (*Identity, error) {
	access, err := rp.redeemAccess(ctx, p, m, code, verifier)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.OAuth.UserURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "unheaded-auth")
	access = ""
	body, err := p.f.do(req, maxUserReply)
	if err != nil {
		return nil, fmt.Errorf("%w: the account endpoint: %v", ErrToken, err)
	}
	sub, name, err := accountID(body, p.cfg.OAuth.IDPath)
	if err != nil {
		return nil, err
	}
	return &Identity{Provider: p.cfg.ID, Issuer: p.cfg.Issuer, Subject: sub, Name: name}, nil
}

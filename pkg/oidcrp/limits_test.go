// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Past the bound a new login is refused and nobody's open one is dropped;
// logins that ran out make room.
func TestOpenLoginsAreBounded(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const at = "https://idp.example"
	rp, err := New([]ProviderConfig{{ID: "a", ClientID: "c", ClientSecret: "s", RedirectURI: "https://k.example/cb",
		OAuth: &OAuthEndpoints{AuthorizeURL: at + "/a", ExchangeURL: at + "/t", UserURL: at + "/u", IDPath: "id"}}},
		Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	_, first, err := rp.Begin(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	for i := len(rp.states); i < maxStates; i++ {
		rp.states[strconv.Itoa(i)] = flowState{expires: now.Add(DefaultStateTTL)}
	}
	if _, _, err := rp.Begin(t.Context(), "a"); !errors.Is(err, ErrBusy) {
		t.Fatalf("login %d: %v, want ErrBusy", maxStates+1, err)
	}
	if _, ok := rp.states[stateKey(first)]; !ok || len(rp.states) != maxStates {
		t.Fatalf("an open login was dropped: %d held", len(rp.states))
	}
	now = now.Add(DefaultStateTTL + time.Second)
	if _, _, err := rp.Begin(t.Context(), "a"); err != nil || len(rp.states) != 1 {
		t.Fatalf("after they ran out: %v, %d held, want the new one alone", err, len(rp.states))
	}
}

// The assertion that proves the client lives one minute and is new each time.
func TestClientAssertionIsShortAndFresh(t *testing.T) {
	_, priv, keys := edKeys(t)
	now := time.Now()
	jti := map[string]bool{}
	for range 2 {
		tok, err := clientAssertion(ProviderConfig{ClientID: "c", ClientKey: priv}, "https://idp.example/t", now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Verify(tok, keys); err != nil {
			t.Fatal(err)
		}
		raw, _ := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
		var c struct {
			Iss, Sub, Aud, Jti string
			Iat, Exp           int64
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		if c.Iss != "c" || c.Sub != "c" || c.Aud != "https://idp.example/t" || c.Iat != now.Unix() || c.Exp-c.Iat != 60 || len(c.Jti) < 43 {
			t.Fatalf("claims %+v", c)
		}
		jti[c.Jti] = true
	}
	if len(jti) != 2 {
		t.Error("two assertions with one jti")
	}
}

// A link in the secret's directory does not lead to a file elsewhere.
func TestSecretFileLinkLeadsNowhereElse(t *testing.T) {
	elsewhere := writeFile(t, []byte("s"), 0o600)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	if s, err := ReadSecretFile(link); err == nil {
		t.Errorf("read %q through a link out of its directory", s)
	}
}

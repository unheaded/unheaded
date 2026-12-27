// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// A key the provider took away stops being believed within the hour; one
// whose provider does not answer stays.
func TestAKeyTakenAwayStopsWorking(t *testing.T) {
	set := func(kids ...string) []byte {
		keys := []map[string]string{}
		for _, kid := range kids {
			pub, _, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			keys = append(keys, map[string]string{"kty": "OKP", "crv": "Ed25519", "kid": kid, "x": base64.RawURLEncoding.EncodeToString(pub)})
		}
		raw, err := json.Marshal(map[string]any{"keys": keys})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	now := time.Unix(1_700_000_000, 0)
	serve, down, fetches := set("stolen", "good"), false, 0
	c := &keyCache{now: func() time.Time { return now }, fetch: func(context.Context, string, int64) ([]byte, error) {
		fetches++
		if down {
			return nil, errors.New("no answer")
		}
		return serve, nil
	}}
	works := func(kid string) bool { _, err := c.key(t.Context(), kid); return err == nil }
	if !works("stolen") || !works("good") || fetches != 1 {
		t.Fatalf("at first: %d fetches", fetches)
	}
	serve, down = set("good"), true
	now = now.Add(jwksTTL)
	if !works("stolen") || !works("stolen") || fetches != 2 {
		t.Fatalf("a provider that does not answer: %d fetches, want the key kept and one try a minute", fetches)
	}
	down = false
	now = now.Add(refetchEvery)
	if works("stolen") || !works("good") || fetches != 3 {
		t.Fatalf("after the hour: %d fetches, and the key taken away must not work", fetches)
	}
}

func TestClipNameKeepsCharactersWhole(t *testing.T) {
	got := clipName("ab" + strings.Repeat("\u00e9", 200))
	if !utf8.ValidString(got) || len(got) != 254 {
		t.Fatalf("%d bytes, valid %v", len(got), utf8.ValidString(got))
	}
}

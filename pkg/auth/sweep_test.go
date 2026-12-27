// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"crypto/ed25519"
	"testing"
	"time"
)

// A clock set back leaves tokens that every receiver refuses as issued in the
// future: the minter signs anew at once.
func TestAClockSetBackMintsAnew(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	m, err := NewServiceTokenMinter("caller", priv, KeyID(pub), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	mint := func() string {
		t.Helper()
		tok, err := m.Mint("target")
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	first := mint()
	now = now.Add(-time.Hour)
	second := mint()
	if second == first {
		t.Fatal("a token issued an hour from now is handed out")
	}
	now = now.Add(time.Minute)
	if mint() != second {
		t.Fatal("a good token is not kept")
	}
}

// The times kept are the wall clock's: with the monotonic reading a token
// looks young after the clock was set forward or the machine slept.
func TestTokensAreKeptByTheWallClock(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewServiceTokenMinter("caller", priv, KeyID(pub), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Mint("target"); err != nil {
		t.Fatal(err)
	}
	c := m.cache["target"]
	if c.iat != c.iat.Round(0) || c.exp != c.exp.Round(0) { // == sees a monotonic reading, Equal does not
		t.Fatalf("kept with a monotonic reading: %v, %v", c.iat, c.exp)
	}
}

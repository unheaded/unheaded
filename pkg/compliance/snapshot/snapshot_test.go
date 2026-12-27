// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig"

	"unheaded/pkg/compliance/well"
	"unheaded/pkg/gungnir"
)

func signer(t *testing.T) (*gungnir.Signer, *mlsig.PublicKey) {
	t.Helper()
	key := gungnir.GenerateDevKey()
	s, err := gungnir.NewSignerWithID(key)
	if err != nil {
		t.Fatal(err)
	}
	return s, key.Public()
}

func sealed(t *testing.T, host string) ([]byte, *mlsig.PublicKey) {
	t.Helper()
	store, err := well.NewYAMLStore(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	snap, err := Build(context.Background(), store, host, "abc123", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s, pub := signer(t)
	raw, err := Seal(snap, s, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return raw, pub
}

// West is the example host: still bound to lab (east moved to lab-hardened
// on 2026-10-12).
func TestBuildSealOpen(t *testing.T) {
	raw, pub := sealed(t, "west")
	snap, err := Open(raw, pub, "west")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Profile != "lab" || len(snap.Fixes) != 10 || snap.ModelCommit != "abc123" {
		t.Errorf("snapshot %s with %d fixes", snap.Profile, len(snap.Fixes))
	}
	for _, f := range snap.Fixes {
		if f.ID == "sshd-safe" || f.ID == "shell-tmout" {
			t.Errorf("%s is not in the lab profile but is in the snapshot", f.ID)
		}
	}
}

func TestOpenRefuses(t *testing.T) {
	raw, pub := sealed(t, "west")
	_, otherPub := signer(t)
	tamper := func(f func(*Envelope)) []byte {
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		f(&env)
		b, _ := json.Marshal(env)
		return b
	}
	cases := map[string]struct {
		raw  []byte
		pub  *mlsig.PublicKey
		host string
	}{
		"other host":      {raw, pub, "east"},
		"other key":       {raw, otherPub, "west"},
		"payload edited":  {tamper(func(e *Envelope) { e.Payload = bytes.Replace(e.Payload, []byte(`"lab"`), []byte(`"all"`), 1) }), pub, "west"},
		"expired":         {tamper(func(e *Envelope) { e.Seal.ExpiresAtUnix = time.Now().Add(-time.Minute).Unix() }), pub, "west"},
		"downgraded algo": {tamper(func(e *Envelope) { e.Seal.Algorithm = "ed25519" }), pub, "west"},
		"unknown field":   {bytes.Replace(raw, []byte(`"payload"`), []byte(`"extra": 1, "payload"`), 1), pub, "west"},
		"not json":        {[]byte("nope"), pub, "west"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Open(c.raw, c.pub, c.host); !errors.Is(err, ErrRefused) {
				t.Fatalf("got %v, want refusal", err)
			}
		})
	}
}

// A good seal does not make up for what the snapshot says: a mode above
// audit, another format, a larger file.
func TestOpenRefusesSealed(t *testing.T) {
	store, err := well.NewYAMLStore(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	s, pub := signer(t)
	for name, c := range map[string]struct {
		edit func(*Snapshot)
		pad  int
		want string // "": opens
	}{
		"as built":  {func(*Snapshot) {}, 0, ""},
		"enforcing": {func(s *Snapshot) { s.Mode = "enforcing" }, 0, "only audit"},
		"no mode":   {func(s *Snapshot) { s.Mode = "" }, 0, "only audit"},
		"version 2": {func(s *Snapshot) { s.Version = 2 }, 0, "version 2"},
		"too large": {func(*Snapshot) {}, 1 << 20, "larger than"},
	} {
		snap, err := Build(context.Background(), store, "west", "x", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		c.edit(snap)
		raw, err := Seal(snap, s, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, bytes.Repeat([]byte(" "), c.pad)...)
		_, err = Open(raw, pub, "west")
		if c.want == "" && err != nil || c.want != "" && (!errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	if _, err := Build(context.Background(), store, "nowhere", "x", time.Now()); err == nil {
		t.Error("built a snapshot for a host with no binding")
	}
}

// A validly sealed snapshot whose fixes the model parser rejects (a key
// compromise or a signing-side bug) is still refused.
func TestOpenRevalidatesFixes(t *testing.T) {
	store, err := well.NewYAMLStore(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	snap, err := Build(context.Background(), store, "east", "x", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	snap.Fixes[0].Actions[0].Run = "rm -rf /"
	snap.Fixes[0].Actions[0].File = nil
	s, pub := signer(t)
	raw, err := Seal(snap, s, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(raw, pub, "east"); !errors.Is(err, ErrRefused) {
		t.Fatalf("got %v, want refusal of a non-allowlisted command", err)
	}
}

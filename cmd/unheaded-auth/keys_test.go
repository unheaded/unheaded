// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	wt "unheaded/pkg/webauthn/webauthntest"
)

// keyJSON is one webauthn entry of a users file, from a software key.
func keyJSON(t *testing.T, name string, alg int) keyRecord {
	t.Helper()
	a := wt.New(alg, "demo.unheaded.org", "https://demo.unheaded.org")
	return keyRecord{
		ID:      base64.RawURLEncoding.EncodeToString(a.CredID),
		COSEKey: base64.RawURLEncoding.EncodeToString(a.COSEKey()),
		Alg:     alg, Name: name, Added: "2026-12-10T23:00:00Z",
	}
}

func usersJSON(t *testing.T, recs ...userRecord) []byte {
	t.Helper()
	b, err := json.Marshal(usersFile{Users: recs})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUsersFileKeys(t *testing.T) {
	hash := testHash(t, "pw")
	k1, k2 := keyJSON(t, "yubikey-5", wt.ES256), keyJSON(t, "solo", wt.EdDSA)
	users, err := parseUsers(usersJSON(t, userRecord{Username: "stevie", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{k1, k2}}))
	if err != nil {
		t.Fatal(err)
	}
	u := users["stevie"]
	if len(u.keys) != 2 || u.keys[0].name != "yubikey-5" || u.keys[1].cred.Alg != wt.EdDSA {
		t.Fatalf("keys %+v", u.keys)
	}
	// A file without the field parses as before.
	if _, err := parseUsers(usersJSON(t, userRecord{Username: "old", Hash: hash, Roles: []string{"viewer"}})); err != nil {
		t.Fatalf("a file without keys: %v", err)
	}
	// Unknown fields are still refused, inside a key too.
	raw := strings.Replace(string(usersJSON(t, userRecord{Username: "stevie", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{k1}})), `"name":`, `"pin":"1234","name":`, 1)
	if _, err := parseUsers([]byte(raw)); err == nil {
		t.Fatal("an unknown field in a key was accepted")
	}

	nine := make([]keyRecord, 9)
	for i := range nine {
		nine[i] = keyJSON(t, "k"+string(rune('a'+i)), wt.EdDSA)
	}
	badKey := k1
	badKey.COSEKey = base64.RawURLEncoding.EncodeToString([]byte{0xa0})
	wrongAlg := k1
	wrongAlg.Alg = wt.EdDSA
	longName := k1
	longName.Name = strings.Repeat("n", 33)
	ctrlName := k1
	ctrlName.Name = "bad\x01name"
	badAdded := k1
	badAdded.Added = "yesterday"
	padded := k1
	padded.ID += "=="
	emptyID := k1
	emptyID.ID = ""
	sameName := k2
	sameName.Name = k1.Name
	for name, recs := range map[string][]userRecord{
		"nine keys":       {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: nine}},
		"a bad COSE key":  {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{badKey}}},
		"alg not the key": {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{wrongAlg}}},
		"a long name":     {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{longName}}},
		"a control char":  {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{ctrlName}}},
		"a bad time":      {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{badAdded}}},
		"a padded id":     {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{padded}}},
		"an empty id":     {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{emptyID}}},
		"a name twice":    {{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{k1, sameName}}},
		"an id twice, two users": {
			{Username: "a", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{k1}},
			{Username: "b", Hash: hash, Roles: []string{"admin"}, WebAuthn: []keyRecord{k1}},
		},
	} {
		_, err := parseUsers(usersJSON(t, recs...))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if name == "a bad COSE key" && !strings.Contains(err.Error(), `"a"`) {
			t.Errorf("the error does not name the user: %v", err)
		}
	}
}

func testHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := hashPassword(pw, testParams)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

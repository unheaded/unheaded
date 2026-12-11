// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"context"
	"strings"
	"testing"
	"time"
)

// amr and auth_time (S-KEY-GATE Step 79): a token without them verifies as
// before; with them they reach the identity; an amr over 8 entries, or one
// with an entry that is not a short lower-case word, is refused.
func TestJWKSVerifier_AmrAndAuthTime(t *testing.T) {
	fi := newFakeIssuer(t)
	kid := fi.addKey(t, true)
	v := newJWKS(t, fi)
	mint := func(amr []string, at int64) string {
		t.Helper()
		fi.mu.Lock()
		priv := fi.keys[kid]
		fi.mu.Unlock()
		now := time.Now()
		tok, err := SignEdDSA(priv, kid, &JWTClaims{Sub: "stevie", Iss: fi.srv.URL, Aud: "cuirass", Iat: now.Unix(),
			Exp: now.Add(15 * time.Minute).Unix(), Roles: []string{RoleAdmin}, Amr: amr, AuthTime: at})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	id, err := v.Authenticate(context.Background(), bearerReq(fi.token(t, kid, "cuirass", RoleOperator)))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := id.Extra["amr"]; ok {
		t.Fatal("amr from nowhere")
	}
	at := time.Now().Add(-time.Minute).Unix()
	id, err = v.Authenticate(context.Background(), bearerReq(mint([]string{"pwd", "hwk"}, at)))
	if err != nil {
		t.Fatal(err)
	}
	if id.Extra["amr"] != "pwd,hwk" || id.Extra["auth_time"] == "" {
		t.Fatalf("extra %+v", id.Extra)
	}
	if !HasAMR(id, "hwk") || HasAMR(id, "otp") {
		t.Fatal("HasAMR")
	}
	for name, amr := range map[string][]string{
		"nine entries":  strings.Split("a,b,c,d,e,f,g,h,i", ","),
		"a comma":       {"pwd,hwk"},
		"upper case":    {"HWK"},
		"too long":      {strings.Repeat("a", 17)},
		"an empty word": {""},
	} {
		if _, err := v.Authenticate(context.Background(), bearerReq(mint(amr, at))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

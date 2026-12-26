// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package authtest

import (
	"testing"
	"time"

	"unheaded/pkg/auth"
)

// Isolate gives a test a process that holds nothing yet: what an earlier
// test built for a destination is not met again, and what this test builds
// is gone when it ends.
func TestIsolate(t *testing.T) {
	fx := New(t, "svc", "caller")
	const issuer = "https://issuer.authtest.invalid"
	var inner *auth.TrustDir
	t.Run("an earlier test", func(t *testing.T) {
		Isolate(t)
		td, err := auth.NewTrustDir(fx.Trust)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := auth.NewTrustDir(fx.Trust); err != nil || again != td {
			t.Fatalf("one directory gave two sets of keys inside one test (%v)", err)
		}
		inner = td
		if _, err := auth.NewJWKSVerifier(issuer, "svc", nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := auth.NewJWKSVerifier(issuer, "svc", nil, time.Minute); err == nil {
			t.Fatal("two key lifetimes for one issuer inside one test were both taken")
		}
	})
	// The earlier test has ended: what it built is forgotten.
	td, err := auth.NewTrustDir(fx.Trust)
	if err != nil {
		t.Fatal(err)
	}
	if td == inner {
		t.Fatal("a test that isolated itself left its trust directory to the next")
	}
	Isolate(t)
	if again, err := auth.NewTrustDir(fx.Trust); err != nil || again == td {
		t.Fatalf("Isolate did not forget what the process held (%v)", err)
	}
	// An issuer on an address an earlier test used, with another key
	// lifetime, is this test's own.
	if _, err := auth.NewJWKSVerifier(issuer, "svc", nil, time.Minute); err != nil {
		t.Fatalf("an earlier test's issuer settings reached this one: %v", err)
	}
}

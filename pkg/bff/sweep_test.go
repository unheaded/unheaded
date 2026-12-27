// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"net/http"
	"strconv"
	"testing"

	"unheaded/pkg/bff"
)

// One address that tries a new name each time is held to its own budget. It
// does not fill the table every login is counted in, which refused everybody.
func TestSweep_ManyNamesFromOneAddress(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddUser(t, "u1", "operator")
	// Past the budget nothing goes to the issuer: these cost no time.
	for i := range 10100 {
		rec := a.do(http.MethodPost, "/auth/login", loginBody("n"+strconv.Itoa(i), "x"), withXRW(), fromAddr("192.0.2.1:1"))
		if i >= bff.ClientLoginAttemptsPerMinute && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	if rec := a.do(http.MethodPost, "/auth/login", loginBody("u1", pw), withXRW(), fromAddr("192.0.2.2:1")); rec.Code != http.StatusOK {
		t.Errorf("another address with the right password: %d %s", rec.Code, rec.Body)
	}
}

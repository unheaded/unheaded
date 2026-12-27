// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package campaigns

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// With nothing listening every request fails and every test was "passed".
func TestRunner_NoGatewayIsNoPass(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	res := NewRunner(Config{GatewayAddr: srv.URL}).Run(context.Background(), []string{"d1", "d2", "d5", "d6"})
	for _, r := range res {
		if r.Error == "" || r.TestsPassed != 0 {
			t.Errorf("%s: error %q, %d passed", r.Campaign, r.Error, r.TestsPassed)
		}
	}
	if rep := GenerateReport(res); strings.Contains(rep, "All campaigns passed") || !strings.Contains(rep, "d1 did not run") {
		t.Errorf("report:\n%s", rep)
	}
}

// A gateway that takes a malformed token is the finding; the short tokens
// made the test panic instead.
func TestMalformedJWTAccepted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	f := (&D1AuthBypass{}).testMalformedJWT(context.Background(), Config{GatewayAddr: srv.URL})
	if f == nil || !strings.Contains(f.Description, "not-a-jwt") {
		t.Fatalf("finding = %+v", f)
	}
}

func TestSecretPatternAnyCase(t *testing.T) {
	for in, want := range map[string]string{"x token=eyJhbGci": "token=eyj", "Password=x": "password=", "token=abc": ""} {
		if got := secretPattern(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

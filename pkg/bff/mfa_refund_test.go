// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
)

// A key step the issuer did not answer costs nothing; one it refused, in any
// words, costs what a wrong password costs. The browser writes the request,
// so a refusal of the request itself is no failure of the issuer.
func TestMFA_OnlyTheIssuersOwnFailureGivesTheChargeBack(t *testing.T) {
	for name, tc := range map[string]struct {
		an    answer
		gone  bool
		spent bool
	}{
		"500":            {an: answer{status: http.StatusInternalServerError}},
		"503":            {an: answer{status: http.StatusServiceUnavailable}},
		"no answer":      {gone: true},
		"400":            {an: answer{status: http.StatusBadRequest}, spent: true},
		"401":            {an: answer{status: http.StatusUnauthorized}, spent: true},
		"403":            {an: answer{status: http.StatusForbidden}, spent: true},
		"413":            {an: answer{status: http.StatusRequestEntityTooLarge}, spent: true},
		"429":            {an: answer{status: http.StatusTooManyRequests}, spent: true},
		"200, no token":  {an: answer{status: http.StatusOK, body: `{}`}, spent: true},
		"200, not JSON":  {an: answer{status: http.StatusOK, body: `<html>`}, spent: true},
		"a redirect":     {an: answer{status: http.StatusTemporaryRedirect, header: map[string]string{"Location": "/x"}}, spent: true},
		"not a key step": {spent: true},
	} {
		for _, step := range []string{"/auth/mfa", "/auth/keys/touch"} {
			set := answers{}
			var gone atomic.Bool
			a := newApp(t, func(c *bff.Config) {
				c.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					if gone.Load() && r.URL.Path == "/login/mfa" {
						return nil, errors.New("connection refused")
					}
					return set.RoundTrip(r)
				})}
			})
			pw := a.is.AddKeyUser(t, "boss", "admin")
			pc := pendingCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW()))
			sc := sessionCookie(t, a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc)))
			if tc.an.status != 0 {
				set["/login/mfa"] = tc.an
			}
			gone.Store(tc.gone)
			first, firstBody, body := "/auth/login", loginBody("boss", pw), assertionsBody(bfftest.GoodAssertion)
			if step == "/auth/keys/touch" {
				first, firstBody, body = "/auth/keys/begin", enrolBody(pw, ""), enrolBody(pw, bfftest.GoodAssertion)
			}
			if name == "not a key step" {
				body = `{}`
			}
			perUser, perClient := a.b.LoginFailureBudgets()
			tries := 0
			for ; tries < perClient+2; tries++ {
				rec := a.do(http.MethodPost, first, firstBody, withXRW(), withCookie(sc))
				if rec.Code == http.StatusTooManyRequests {
					break
				}
				pc = pendingCookie(t, rec)
				if rec := a.do(http.MethodPost, step, body, withXRW(), withCookie(sc), withCookie(pc)); rec.Code == http.StatusOK {
					t.Fatalf("%s, %s: passed", step, name)
				}
			}
			want := perClient + 2
			if tc.spent {
				want = perUser
			}
			if tries != want {
				t.Errorf("%s, issuer says %s: %d tries, want %d", step, name, tries, want)
			}
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// One 5xx gives back one charge, its own: wrong tries before it still count,
// and a used step brings nothing back.
func TestMFA_AnUnansweredStepGivesBackOneCharge(t *testing.T) {
	set := answers{}
	a := newApp(t, func(c *bff.Config) { c.HTTPClient = set.client() })
	pw := a.is.AddKeyUser(t, "boss", "admin")
	if code := a.do(http.MethodPost, "/auth/login", loginBody("boss", "wrong"), withXRW()).Code; code != http.StatusUnauthorized {
		t.Fatalf("a wrong password: %d", code)
	}
	set["/login/mfa"] = answer{status: http.StatusInternalServerError}
	pc := pendingCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW()))
	for range 3 {
		a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc))
	}
	if code := a.do(http.MethodPost, "/auth/login", loginBody("boss", "wrong"), withXRW()).Code; code != http.StatusUnauthorized {
		t.Fatalf("the second wrong password: %d, want 401", code)
	}
	if code := a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW()).Code; code != http.StatusTooManyRequests {
		t.Fatalf("after two wrong passwords: %d, want 429", code)
	}
}

// Adding keys is no guessing: what the issuer took costs nothing, however
// often it is begun.
func TestKeys_AStepTheIssuerTookCostsNothing(t *testing.T) {
	a := newApp(t, nil)
	pw := a.is.AddKeyUser(t, "boss", "admin")
	pc := pendingCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW()))
	sc := sessionCookie(t, a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc)))
	_, perClient := a.b.LoginFailureBudgets()
	for i := range perClient + 2 {
		rec := a.do(http.MethodPost, "/auth/keys/begin", enrolBody(pw, ""), withXRW(), withCookie(sc))
		if rec.Code != http.StatusOK {
			t.Fatalf("begin %d: %d %s", i+1, rec.Code, rec.Body)
		}
		rec = a.do(http.MethodPost, "/auth/keys/touch", enrolBody(pw, bfftest.GoodAssertion), withXRW(), withCookie(sc), withCookie(pendingCookie(t, rec)))
		if rec.Code != http.StatusOK {
			t.Fatalf("touch %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
}

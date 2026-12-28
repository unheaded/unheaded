// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
)

// brokenRevoker fails until mended is set.
type brokenRevoker struct {
	fakeRevoker
	mended bool
}

func (b *brokenRevoker) RevokeSubject(ctx context.Context, subject, by string) (int, error) {
	if !b.mended {
		return 0, errors.New("the Well does not answer")
	}
	return b.fakeRevoker.RevokeSubject(ctx, subject, by)
}

// A logout whose sessions could not be ended is not called done, and the
// provider's same token ends them once the Well answers again.
func TestALogoutThatEndedNothingIsNotDone(t *testing.T) {
	rev := &brokenRevoker{}
	r := newFedRigWithConfig(t, nil, func(c *issuerConfig) { c.Revoker = rev }, "fake")
	tok := r.idps["fake"].Mint(t, "RS256", fakeidp.Switches{}, r.logoutClaims("00u1", "jti-1"))
	if pg := r.postLogout(t, tok); pg.status != http.StatusBadRequest {
		t.Fatalf("a logout that ended no session = %d", pg.status)
	}
	rev.mended = true
	if pg := r.postLogout(t, tok); pg.status != http.StatusOK || len(rev.calls) != 1 {
		t.Fatalf("the same token again = %d, %d calls", pg.status, len(rev.calls))
	}
	if pg := r.postLogout(t, tok); pg.status != http.StatusBadRequest || len(rev.calls) != 1 {
		t.Fatalf("a done logout replayed = %d, %d calls", pg.status, len(rev.calls))
	}
}

// Strangers' posts spend their own budget, never the provider's.
func TestStrangersCannotSpendTheProvidersLogouts(t *testing.T) {
	r, rev := newBCLRig(t)
	now := r.clock.Now().Add(200 * time.Millisecond)
	for range 50 {
		r.iss.fed.bclLimits.allow("fake\x00198.51.100.7", now)
	}
	for range 5 { // under one source's budget, and garbage
		if pg := r.postLogout(t, "x"); pg.status != http.StatusBadRequest {
			t.Fatalf("garbage = %d", pg.status)
		}
		r.clock.Add(-200 * time.Millisecond)
	}
	if n := r.iss.fed.bclLimits.w["fake"]; n != nil {
		t.Fatalf("garbage spent %d of the provider's budget", n.n)
	}
	tok := r.idps["fake"].Mint(t, "RS256", fakeidp.Switches{}, r.logoutClaims("00u1", "jti-1"))
	if pg := r.postLogout(t, tok); pg.status != http.StatusOK || len(rev.calls) != 1 {
		t.Fatalf("the provider's own logout = %d", pg.status)
	}
	// The provider's budget itself still holds, whatever the source.
	for range scimPerSecond {
		r.iss.fed.bclLimits.allow("fake", r.clock.Now().Add(200*time.Millisecond))
	}
	tok = r.idps["fake"].Mint(t, "RS256", fakeidp.Switches{}, r.logoutClaims("00u1", "jti-2"))
	if pg := r.postLogout(t, tok); pg.status != http.StatusTooManyRequests {
		t.Fatalf("past the provider's budget = %d", pg.status)
	}
}

func (s *switchable) ProviderState(ctx context.Context, p string) (identity.ProviderState, error) {
	if s.down {
		return identity.ProviderState{}, identity.ErrWellDown
	}
	return s.Store.ProviderState(ctx, p)
}

// A pause outlives the issuer: the gauge says it before the provider writes
// again, and says a resume made by the host command.
func TestAPauseIsSaidAfterARestart(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	g := scimPaused.WithLabelValues("fake")
	if err := r.mem.SetPaused(context.Background(), "fake", time.Now()); err != nil {
		t.Fatal(err)
	}
	g.Set(0)
	r.iss.sayPaused(context.Background())
	if g.Value() != 1 {
		t.Fatal("paused in the Well, and the gauge says it is not")
	}
	r.down.down = true
	r.iss.sayPaused(context.Background())
	if g.Value() != 1 {
		t.Fatal("a Well that does not answer cleared the gauge")
	}
	r.down.down = false
	if err := r.mem.SetPaused(context.Background(), "fake", time.Time{}); err != nil {
		t.Fatal(err)
	}
	r.iss.sayPaused(context.Background())
	if g.Value() != 0 {
		t.Fatal("resumed, and the gauge still says paused")
	}
}

func TestThePauseIsSaidAtTheStart(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	g := scimPaused.WithLabelValues("fake")
	if err := r.mem.SetPaused(context.Background(), "fake", time.Now()); err != nil {
		t.Fatal(err)
	}
	g.Set(0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.iss.watchProviders(ctx)
	for end := time.Now().Add(time.Minute); g.Value() != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the issuer started, and the pause is not said")
		}
	}
}

func TestClipKeepsCharactersWhole(t *testing.T) {
	long := "a" + strings.Repeat("\u00e9", 200)
	for _, n := range []int{255, 200, 1} {
		got := clip(long, n)
		if !utf8.ValidString(got) || len(got) > n || len(got) < n-1 {
			t.Errorf("clip to %d: %d bytes, valid %v", n, len(got), utf8.ValidString(got))
		}
	}
	if clip("abc", 3) != "abc" || clip("abcd", 3) != "abc" {
		t.Error("plain text")
	}
}

// A disable whose sessions stay open is an error for the provider, and the
// same request ends them later, though the person is disabled already.
func TestSCIMDisableThatEndedNoSessionIsAskedAgain(t *testing.T) {
	const off = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`
	inactive := strings.Replace(userBody("00u1", "jo@acme.example"), `"active":true`, `"active":false`, 1)
	for name, c := range map[string]struct {
		method, body   string
		existing       bool
		done, sessions int // the answer once the Well answers again
	}{
		"DELETE":       {"DELETE", "", true, http.StatusNoContent, 1},
		"PATCH":        {"PATCH", off, true, http.StatusOK, 1},
		"PUT":          {"PUT", inactive, true, http.StatusOK, 1},
		"POST arrives": {"POST", inactive, false, http.StatusConflict, 1}, // it was made by the first one
	} {
		t.Run(name, func(t *testing.T) {
			rev := &brokenRevoker{}
			r := newSCIMRig(t, scimTestPolicy)
			r.iss.cfg.Revoker = rev
			path := "/Users"
			if c.existing {
				made := r.do(t, "POST", "/Users", r.token, userBody("00u1", "jo@acme.example"))
				id, _ := made.body["id"].(string)
				path += "/" + id
			}
			before := sessionsNotEnded.WithLabelValues("fake").Value()
			for range 2 {
				if a := r.do(t, c.method, path, r.token, c.body); a.status != http.StatusServiceUnavailable || a.header.Get("Retry-After") == "" {
					t.Fatalf("with the sessions still open = %d %s", a.status, a.raw)
				}
			}
			if n := sessionsNotEnded.WithLabelValues("fake").Value() - before; n != 2 {
				t.Errorf("counted %v", n)
			}
			if u, err := r.mem.Lookup(context.Background(), "fake", "00u1"); err != nil || u.Status == identity.StatusActive {
				t.Fatalf("the disable did not stand: %+v, %v", u, err)
			}
			rev.mended = true
			if a := r.do(t, c.method, path, r.token, c.body); a.status != c.done || len(rev.calls) != c.sessions {
				t.Fatalf("asked again = %d %s, %d calls", a.status, a.raw, len(rev.calls))
			}
		})
	}
}

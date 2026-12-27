// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
	"unheaded/pkg/bff/sessions"
)

var errStoreAway = errors.New("the store is away")

// awayStore and awaySessions are the two session stores with a switch that
// takes them away.
type awayStore struct {
	bff.Store
	away atomic.Bool
}

func (s *awayStore) Get(ctx context.Context, k string) (bff.Session, bool, error) {
	if s.away.Load() {
		return bff.Session{}, false, errStoreAway
	}
	return s.Store.Get(ctx, k)
}

type awaySessions struct {
	sessions.Store
	away atomic.Bool
}

func (s *awaySessions) Get(ctx context.Context, k string) (sessions.Session, bool, error) {
	if s.away.Load() {
		return sessions.Session{}, false, errStoreAway
	}
	return s.Store.Get(ctx, k)
}

// Enrolling a key takes the live session of the person who began it, at every
// step: after a logout or a revocation, in another person's session, or while
// the store cannot say, the issuer is not asked. With the session it works.
func TestKeys_EveryStepNeedsTheLiveSessionOfTheSameUser(t *testing.T) {
	type rig struct {
		a      *app
		revoke func(sc *http.Cookie)
		away   *atomic.Bool
	}
	modes := map[string]func(t *testing.T) rig{
		"token-bound": func(t *testing.T) rig {
			st := &awayStore{Store: bff.NewMemStore(0, nil)}
			a := newApp(t, func(c *bff.Config) { c.Store = st })
			return rig{a, func(sc *http.Cookie) { _ = st.Delete(t.Context(), sessions.KeyHash(sc.Value)) }, &st.away}
		},
		"server-side": func(t *testing.T) rig {
			mem := sessions.NewMem()
			var st *awaySessions
			a := serverApp(t, mem, func(c *bff.Config) { st = &awaySessions{Store: c.Sessions}; c.Sessions = st })
			return rig{a, func(sc *http.Cookie) {
				if _, err := mem.Revoke(t.Context(), sessions.KeyHash(sc.Value), a.clk.Now(), sessions.CLIActor("t")); err != nil {
					t.Fatal(err)
				}
			}, &st.away}
		},
	}
	for mode, build := range modes {
		for _, step := range []string{"/auth/keys/touch", "/auth/keys/finish"} {
			for _, end := range []string{"none", "logout", "revoked", "no cookie", "another user", "store away"} {
				t.Run(mode+step+" "+end, func(t *testing.T) {
					r := build(t)
					a := r.a
					other := a.login("dev", "admin")
					pw := a.is.AddKeyUser(t, "boss", "admin")
					pc := pendingCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW()))
					sc := sessionCookie(t, a.do(http.MethodPost, "/auth/mfa", assertionsBody(bfftest.GoodAssertion), withXRW(), withCookie(pc)))
					pc = pendingCookie(t, a.do(http.MethodPost, "/auth/keys/begin", enrolBody(pw, ""), withXRW(), withCookie(sc)))
					body := enrolBody(pw, bfftest.GoodAssertion)
					if step == "/auth/keys/finish" {
						pc = pendingCookie(t, a.do(http.MethodPost, "/auth/keys/touch", body, withXRW(), withCookie(sc), withCookie(pc)))
						body = finishKey
					}
					opts := []reqOpt{withXRW(), withCookie(pc)}
					switch end {
					case "logout":
						if code := a.do(http.MethodPost, "/auth/logout", "", withXRW(), withCookie(sc)).Code; code != http.StatusNoContent {
							t.Fatalf("logout: %d", code)
						}
					case "revoked":
						r.revoke(sc)
					case "store away":
						r.away.Store(true)
					}
					switch end {
					case "no cookie":
					case "another user":
						opts = append(opts, withCookie(other))
					default:
						opts = append(opts, withCookie(sc))
					}
					before := a.is.MFALogins.Load() + a.is.Enrols.Load()
					rec := a.do(http.MethodPost, step, body, opts...)
					asked := a.is.MFALogins.Load()+a.is.Enrols.Load() != before
					if end == "none" {
						if rec.Code != http.StatusOK {
							t.Fatalf("with the live session: %d %s", rec.Code, rec.Body)
						}
						return
					}
					if rec.Code != http.StatusUnauthorized || asked {
						t.Fatalf("%d %s, issuer asked %v; want 401 with the issuer not asked", rec.Code, rec.Body, asked)
					}
				})
			}
		}
	}
}

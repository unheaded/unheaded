// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/identity"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
)

// Back-channel logout (OIDC Back-Channel Logout 1.0; ADR-158 Q7,
// S-FEDERATE Phase 8): POST /federation/<id>/backchannel-logout from the
// provider with a logout_token. It is checked like an ID token by
// pkg/oidcrp (signature from the provider's JWKS, iss, aud, iat recent,
// the events claim, sub, jti, no nonce), its jti is refused a second time
// for ten minutes, and the person's sessions end. sid alone is refused:
// the Kingdom's sessions are not keyed by the provider's session.

const (
	maxLogoutBody   = 16 << 10
	logoutMaxAge    = 2 * time.Minute
	logoutJTIWindow = 10 * time.Minute
	maxLogoutJTIs   = 10000
)

var backchannelTotal = auto.NewCounterVec(prom.CounterOpts{
	Name: "unheaded_auth_fed_backchannel_logouts_total",
	Help: "Back-channel logouts from an adopter's provider by provider and result (ok, refused, replayed, rate_limited, failed)",
}, []string{"provider", "result"})

// seenJTIs remembers logout tokens' jti for ten minutes.
type seenJTIs struct {
	mu sync.Mutex
	m  map[string]time.Time
}

// first reports whether key has not been seen within the window, and
// remembers it.
func (s *seenJTIs) first(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, at := range s.m {
		if now.Sub(at) > logoutJTIWindow {
			delete(s.m, k)
		}
	}
	if at, ok := s.m[key]; ok && now.Sub(at) <= logoutJTIWindow {
		return false
	}
	if len(s.m) >= maxLogoutJTIs {
		var oldest string
		var at time.Time
		for k, v := range s.m {
			if oldest == "" || v.Before(at) {
				oldest, at = k, v
			}
		}
		delete(s.m, oldest)
	}
	s.m[key] = now
	return true
}

// forget lets key be used again: the logout it named did not happen.
func (s *seenJTIs) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
}

func (s *issuer) backchannelLogout(w http.ResponseWriter, r *http.Request) {
	if s.fed == nil {
		http.NotFound(w, r)
		return
	}
	p, ok := s.fed.ps.byID[r.PathValue("id")]
	if !ok || p.Kind != "oidc" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(status int, result, why string) {
		backchannelTotal.WithLabelValues(p.ID, result).Inc()
		log.Warn().Str("provider", p.ID).Str("source", sourceAddr(r)).Str("why", why).Msg("back-channel logout refused")
		writeJSON(w, status, map[string]string{"error": "invalid_request"})
	}
	now := s.now()
	// Before the token is checked a caller is a stranger with a budget of
	// their own, so they cannot use up the provider's (as SCIM's, review F2).
	limited := func(key string) bool {
		if s.fed.bclLimits.allow(key, now) {
			return false
		}
		w.Header().Set("Retry-After", "1")
		refuse(http.StatusTooManyRequests, "rate_limited", "more than 10 a second")
		return true
	}
	if limited(p.ID + "\x00" + sourceAddr(r)) {
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" {
		refuse(http.StatusBadRequest, "refused", "not a form")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLogoutBody)
	if err := r.ParseForm(); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			refuse(http.StatusRequestEntityTooLarge, "refused", "over 16 KiB")
			return
		}
		refuse(http.StatusBadRequest, "refused", "the form could not be read")
		return
	}
	if len(r.PostForm["logout_token"]) != 1 {
		refuse(http.StatusBadRequest, "refused", "one logout_token")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	c, err := s.fed.rp.VerifyLogout(ctx, p.ID, r.PostForm.Get("logout_token"), logoutMaxAge)
	if err != nil {
		refuse(http.StatusBadRequest, "refused", err.Error())
		return
	}
	if limited(p.ID) {
		return
	}
	if c.Sub == "" {
		refuse(http.StatusBadRequest, "refused", "sid without sub: sessions here are the person's, not the provider's session's")
		return
	}
	jti := p.ID + "\x00" + c.Jti
	if !s.fed.logoutJTIs.first(jti, now) {
		refuse(http.StatusBadRequest, "replayed", "a jti seen in the last ten minutes")
		return
	}
	// The subject names this provider's person only at the issuer their
	// account is bound to (review F6): another issuer's logout of the same
	// subject ends nobody's sessions. An account bound to no issuer yet,
	// and a Well that does not answer, leave the logout as it was: ending
	// sessions is the safe side.
	if known, lerr := s.fed.store.Lookup(ctx, p.ID, c.Sub); lerr == nil && known.IssuerHolds(c.Iss) != nil {
		logIssuerMismatch(known, c.Iss, "backchannel")
		if err := s.fed.store.AppendEvent(ctx, identity.Event{Provider: p.ID, Subject: c.Sub, Kind: identity.EventRefused, Reason: "backchannel issuer", Source: sourceAddr(r)}); err != nil {
			log.Warn().Err(err).Msg("identity event not recorded")
		}
		refuse(http.StatusBadRequest, "refused", "the account is bound to another issuer")
		return
	}
	u := identity.User{Provider: p.ID, Subject: c.Sub, Name: identity.Name(p.ID, c.Sub)}
	if s.revokeFederated(ctx, u, "fed:"+p.ID) != nil {
		// The provider is not told of a logout that did not happen (section
		// 2.8 asks for 400), and may send the same token again.
		s.fed.logoutJTIs.forget(jti)
		refuse(http.StatusBadRequest, "failed", "the sessions could not be ended")
		return
	}
	if err := s.fed.store.AppendEvent(ctx, identity.Event{Provider: p.ID, Subject: c.Sub, Kind: identity.EventLogout, Reason: "backchannel", Source: sourceAddr(r)}); err != nil {
		log.Warn().Err(err).Msg("identity event not recorded")
	}
	backchannelTotal.WithLabelValues(p.ID, "ok").Inc()
	w.WriteHeader(http.StatusOK)
}

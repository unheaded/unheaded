// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/identity"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/oidcrp"
)

// Public sign-in (ADR-158 section 2a, S-FEDERATE Phase 7): for a sandboxed
// demo Kingdom only. Off unless asked for twice (public_signin: true at the
// top of the providers file and admit.public: true in the provider's entry;
// the loader refuses either alone). Anyone the provider vouches for gets an
// account marked public, with public.role (observer at most, or none);
// only openid and profile are asked for and no e-mail is kept. Capped per
// provider and at public.max_users_total across every public provider.
// An account idle past public.expire_after is deleted with its sessions.
// The issuer says so at start and every hour.

var publicSigninGauge = auto.NewGauge(prom.GaugeOpts{
	Name: "unheaded_auth_public_signin",
	Help: "1 while public sign-in is on: strangers can get an observer account (ADR-158 2a)",
})

// admitPublic makes the account of a stranger a public provider vouches
// for. ok false means the page has been written.
func (s *issuer) admitPublic(w http.ResponseWriter, r *http.Request, p *fedProvider, who *oidcrp.Identity, now time.Time) (identity.User, bool) {
	refuse := func(reason string, status int, msg string) (identity.User, bool) {
		accountsRefused.WithLabelValues(p.ID, reason).Inc()
		s.refuseFed(w, r, p.ID, who.Subject, reason, status, msg)
		return identity.User{}, false
	}
	if reason := admitReason(p, who); reason != "" {
		return refuse(reason, http.StatusForbidden, "This account cannot be given access here.")
	}
	roles := []string{}
	if p.PublicRole != "" {
		roles = append(roles, p.PublicRole)
	}
	// No e-mail is kept for a public account, whatever the token says.
	nu := identity.NewUser{Provider: p.ID, Subject: who.Subject, DisplayName: clip(who.Name, 255), Assurance: identity.AssuranceOIDC, Public: true, Roles: roles}
	if p.Kind != "oidc" {
		nu.Assurance = identity.AssuranceOAuth
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	u, err := s.fed.store.CreatePublic(ctx, nu, "public", sourceAddr(r), p.MaxNewPerHour, p.MaxUsers, s.fed.ps.publicMaxTotal, now)
	switch {
	case errors.Is(err, identity.ErrCapPublic), errors.Is(err, identity.ErrCapHour), errors.Is(err, identity.ErrCapTotal):
		reason := map[bool]string{true: "cap_public", false: "cap_provider"}[errors.Is(err, identity.ErrCapPublic)]
		accountsRefused.WithLabelValues(p.ID, reason).Inc()
		s.recordRefusal(r, p.ID, who.Subject, reason)
		// Not an error: a full demo is a normal state, said plainly.
		s.loginPage(w, http.StatusOK, "", pageData{Message: "The demo is full. Try again later."})
		return identity.User{}, false
	case errors.Is(err, identity.ErrExists):
		if u, err = s.fed.store.Lookup(ctx, p.ID, who.Subject); err == nil {
			return u, true
		}
		return refuse("unavailable", http.StatusServiceUnavailable, "Sign-in is not available now. Try again later.")
	case err != nil:
		log.Warn().Err(err).Str("service", serviceName).Str("provider", p.ID).Msg("public account not created")
		return refuse("unavailable", http.StatusServiceUnavailable, "Sign-in is not available now. Try again later.")
	}
	accountsCreated.WithLabelValues(p.ID).Inc()
	log.Info().Str("service", serviceName).Str("user", u.Name).Strs("roles", u.Roles).Str("source", sourceAddr(r)).Msg("public account created")
	return u, true
}

// recordRefusal is refuseFed's counter, log line and event, without a page.
func (s *issuer) recordRefusal(r *http.Request, provider, subject, reason string) {
	fedLogins.WithLabelValues(provider, reason).Inc()
	src := sourceAddr(r)
	log.Warn().Str("service", serviceName).Str("provider", provider).Str("subject_sha256", subjectHashHex(provider, subject)).
		Str("source", src).Str("reason", reason).Msg("federated login refused")
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	if err := s.fed.store.AppendEvent(ctx, identity.Event{Provider: provider, Subject: subject, Kind: identity.EventRefused, Reason: reason, Source: src}); err != nil {
		log.Warn().Err(err).Str("service", serviceName).Msg("identity event not recorded")
	}
}

// sweepPublic deletes every public provider's accounts idle past its
// public.expire_after, ends their sessions, and keeps an event (a hash of
// the subject) for each.
func (s *issuer) sweepPublic(ctx context.Context) {
	if s.fed == nil {
		return
	}
	now := s.now()
	for _, p := range s.fed.ps.list {
		if !p.Public {
			continue
		}
		gone, err := s.fed.store.DeleteIdlePublic(ctx, p.ID, now.Add(-p.PublicExpire))
		if err != nil {
			log.Warn().Err(err).Str("service", serviceName).Str("provider", p.ID).Msg("idle public accounts not swept")
			continue
		}
		for _, u := range gone {
			s.revokeFederated(ctx, u, "fed:"+p.ID)
			if err := s.fed.store.AppendEvent(ctx, identity.Event{Provider: u.Provider, Subject: u.Subject, Kind: identity.EventDeleted, Reason: "idle"}); err != nil {
				log.Warn().Err(err).Str("service", serviceName).Msg("identity event not recorded")
			}
		}
		if len(gone) > 0 {
			log.Info().Str("service", serviceName).Str("provider", p.ID).Int("deleted", len(gone)).Msg("idle public accounts deleted")
		}
	}
}

// watchPublic says, at start and every hour, that public sign-in is on,
// and sweeps idle accounts each hour. loop false: once, now (tests).
func (s *issuer) watchPublic(ctx context.Context, loop bool) {
	if s.fed == nil || !s.fed.ps.publicSignin {
		publicSigninGauge.Set(0)
		return
	}
	say := func() {
		publicSigninGauge.Set(1)
		log.Warn().Str("service", serviceName).Msg("public sign-in is on: strangers can get an observer account; use it only on a demo Kingdom with no real data (ADR-158 2a)")
	}
	say()
	if !loop {
		return
	}
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				say()
				s.sweepPublic(ctx)
			}
		}
	}()
}

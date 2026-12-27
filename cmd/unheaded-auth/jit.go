// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/identity"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/oidcrp"
)

// An account on first login (ADR-158 section 2, S-FEDERATE Phase 5), off
// unless the provider's entry says jit: true. Every condition of its admit
// block must hold: the tenant (hd or tid) listed, a listed group ID, a
// verified e-mail at a listed domain (never the only test: the loader
// refuses that). Within the caps, counted in the Well under the provider's
// lock. Roles come from group IDs, never names, and are re-read at every
// login; a person with no mapped group gets the default role or none, and
// admin from a mapping still needs the security key.

var (
	accountsCreated = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_auth_fed_accounts_created_total",
		Help: "Accounts created on first login with an adopter's identity provider, by provider",
	}, []string{"provider"})
	accountsRefused = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_auth_fed_accounts_refused_total",
		Help: "First logins refused an account, by provider and reason (tenant, groups, email, cap_hour, cap_total, unavailable)",
	}, []string{"provider", "reason"})
)

// mappedRoles are the roles of the person's group IDs, or the default role
// when none maps; sorted.
func mappedRoles(p *fedProvider, groups []string) []string {
	out := []string{}
	for _, g := range groups {
		if r, ok := p.Roles[g]; ok && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	if len(out) == 0 && p.DefaultRole != "" {
		out = append(out, p.DefaultRole)
	}
	sort.Strings(out)
	return out
}

// admitReason is "" when the person passes the provider's admit block,
// else why not.
func admitReason(p *fedProvider, who *oidcrp.Identity) string {
	a := p.Admit
	if len(a.Tenants) > 0 && (who.Tenant == "" || !slices.Contains(a.Tenants, who.Tenant)) {
		return "tenant"
	}
	if len(a.Groups) > 0 && !slices.ContainsFunc(who.Groups, func(g string) bool { return slices.Contains(a.Groups, g) }) {
		return "groups"
	}
	if len(a.EmailDomains) > 0 {
		at := strings.LastIndexByte(who.Email, '@')
		if !who.EmailVerified || at < 0 {
			return "email"
		}
		domain := strings.ToLower(who.Email[at+1:])
		if !slices.ContainsFunc(a.EmailDomains, func(d string) bool { return strings.ToLower(d) == domain }) {
			return "email"
		}
	}
	return ""
}

// clip is s in at most n bytes, never ending inside a character: the Well
// refuses text that is not UTF-8.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// admit creates an account for a person the Well does not know, or says
// why not. ok false means the page has been written.
func (s *issuer) admit(w http.ResponseWriter, r *http.Request, p *fedProvider, who *oidcrp.Identity, now time.Time) (identity.User, bool) {
	refuse := func(reason string, status int, msg string) (identity.User, bool) {
		accountsRefused.WithLabelValues(p.ID, reason).Inc()
		s.refuseFed(w, r, p.ID, who.Subject, reason, status, msg)
		return identity.User{}, false
	}
	if p.Public {
		return s.admitPublic(w, r, p, who, now)
	}
	if !p.JIT {
		return refuse("unknown", http.StatusForbidden, "This account is not known here. Ask an administrator to add it.")
	}
	if reason := admitReason(p, who); reason != "" {
		return refuse(reason, http.StatusForbidden, "This account cannot be given access here. Ask an administrator.")
	}
	email := who.Email
	if len(email) > 320 {
		email = ""
	}
	nu := identity.NewUser{Provider: p.ID, Subject: who.Subject, Issuer: who.Issuer, DisplayName: clip(who.Name, 255), Email: email,
		Assurance: identity.AssuranceOIDC, Roles: mappedRoles(p, who.Groups)}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	u, err := s.fed.store.CreateCapped(ctx, nu, "jit", sourceAddr(r), p.MaxNewPerHour, p.MaxUsers, now)
	switch {
	case errors.Is(err, identity.ErrCapHour):
		return refuse("cap_hour", http.StatusServiceUnavailable, "This sign-in is not accepting new accounts now. Try again later or ask an administrator.")
	case errors.Is(err, identity.ErrCapTotal):
		return refuse("cap_total", http.StatusServiceUnavailable, "This sign-in is not accepting new accounts now. Ask an administrator.")
	case errors.Is(err, identity.ErrExists):
		// Another login of the same person won the race: theirs stands
		// (the caller holds it to this login's issuer, as any found account).
		if u, err = s.fed.store.Lookup(ctx, p.ID, who.Subject); err == nil {
			return u, true
		}
		return refuse("unavailable", http.StatusServiceUnavailable, "Sign-in is not available now. Try again later.")
	case err != nil:
		log.Warn().Err(err).Str("provider", p.ID).Msg("account on first login not created")
		return refuse("unavailable", http.StatusServiceUnavailable, "Sign-in is not available now. Try again later.")
	}
	accountsCreated.WithLabelValues(p.ID).Inc()
	log.Info().Str("user", u.Name).Strs("roles", u.Roles).Str("source", sourceAddr(r)).Msg("account created on first login")
	return u, true
}

// rereadRoles applies the provider's mapping to a known person at login:
// a group gone upstream takes its role away here. A provider without a
// mapping leaves the roles an administrator set.
func (s *issuer) rereadRoles(ctx context.Context, p *fedProvider, who *oidcrp.Identity, u identity.User, src string) identity.User {
	if len(p.Roles) == 0 {
		return u
	}
	want := mappedRoles(p, who.Groups)
	if slices.Equal(want, u.Roles) {
		return u
	}
	if !u.FromCache {
		if err := s.fed.store.SetRoles(ctx, u.ID, want); err != nil {
			log.Warn().Err(err).Str("user", u.Name).Msg("roles from the provider's groups not stored; this login uses them")
		} else if err := s.fed.store.AppendEvent(ctx, identity.Event{Provider: u.Provider, Subject: u.Subject, Kind: identity.EventRole, Reason: "groups: " + strings.Join(want, ","), Source: src}); err != nil {
			log.Warn().Err(err).Msg("identity event not recorded")
		}
	}
	u.Roles = want
	return u
}

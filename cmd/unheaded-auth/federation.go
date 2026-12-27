// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/identity"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/oidcrp"
	"unheaded/pkg/webauthn"
)

// Sign in with the adopter's own provider (ADR-158 build order 2,
// S-FEDERATE Phase 4), always inside an authorization request from a
// front: the issuer's page shows a button per available provider; POST
// /federation/<id>/start sends the browser to the provider; GET
// /federation/<id>/callback checks everything (pkg/oidcrp), finds the
// person in the Well by (provider, subject), and hands over to Phase 1's
// code issue. Nobody is created by logging in here (Phase 5 adds that).
// A federated admin passes the same key step as a local one.

const (
	fedCookieBase = "unheaded_fed"
	// maxFedStarts: at most three starts per open authorization request;
	// past it new starts are refused, never old ones dropped.
	maxFedStarts = 3 * maxAuthReqs
)

var fedLogins = auto.NewCounterVec(prom.CounterOpts{
	Name: "unheaded_auth_fed_logins_total",
	Help: "Logins with an adopter's identity provider by provider and result (ok, mfa_required, enrol_only, unknown, disabled, issuer, refused, unavailable, expired, mixup)",
}, []string{"provider", "result"})

// federation is the issuer's half of ADR-158.
type federation struct {
	issuer *issuer
	ps     *providers
	rp     *oidcrp.RP
	store  identity.Store
	starts *fedStarts
	ttl    time.Duration
	// scimLimits holds each provider's SCIM requests to 10 a second;
	// bclLimits its back-channel logouts, and each source's before the token
	// is checked; logoutJTIs the jti seen.
	scimLimits    *scimLimiter
	scimStrangers *scimLimiter // per provider and source, before the token is known
	bclLimits     *scimLimiter
	logoutJTIs    *seenJTIs
}

// fedStart ties a provider's state (by the browser's handle) to the
// authorization request the login is for.
type fedStart struct {
	req, provider string
	expires       time.Time
}

type fedStarts struct {
	mu sync.Mutex
	m  map[string]fedStart
}

func (f *fedStarts) put(handle string, st fedStart, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range f.m {
		if now.After(v.expires) {
			delete(f.m, k)
		}
	}
	if len(f.m) >= maxFedStarts {
		return false
	}
	f.m[hashKey(handle)] = st
	return true
}

func (f *fedStarts) take(handle string, now time.Time) (fedStart, bool) {
	if handle == "" || len(handle) > 64 {
		return fedStart{}, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := hashKey(handle)
	st, ok := f.m[k]
	delete(f.m, k)
	return st, ok && !now.After(st.expires)
}

// loadFederation reads the providers file and readies the relying party.
// With providers, the issuer needs clients (a federated login is always
// for a front) and an identity store.
func (s *issuer) loadFederation() error {
	ps, err := loadProviders(s.cfg.ProvidersFile, s.cfg.IssuerURL)
	if err != nil {
		return err
	}
	if len(ps.list) == 0 {
		return nil
	}
	if len(s.clients) == 0 {
		return errors.New("AUTH_PROVIDERS_FILE names providers but AUTH_CLIENTS_FILE no front: a federated login is always for a front")
	}
	if s.cfg.Identity == nil {
		return errors.New("AUTH_PROVIDERS_FILE names providers but no identity store is open (IDENTITY_WELL_PASSWORD)")
	}
	cfgs := make([]oidcrp.ProviderConfig, 0, len(ps.list))
	for _, p := range ps.list {
		cfgs = append(cfgs, p.rp)
	}
	ttl := s.cfg.FedStateTTL
	if ttl == 0 {
		ttl = oidcrp.DefaultStateTTL
	}
	if ttl < time.Minute || ttl > time.Hour {
		return errors.New("AUTH_FED_STATE_TTL: want 1m to 1h")
	}
	rp, err := oidcrp.New(cfgs, oidcrp.Options{StateTTL: ttl, Now: s.now})
	if err != nil {
		return err
	}
	s.fed = &federation{issuer: s, ps: ps, rp: rp, store: s.cfg.Identity, starts: &fedStarts{m: map[string]fedStart{}}, ttl: ttl,
		scimLimits: &scimLimiter{w: map[string]*window{}}, bclLimits: &scimLimiter{w: map[string]*window{}},
		scimStrangers: &scimLimiter{w: map[string]*window{}},
		logoutJTIs:    &seenJTIs{m: map[string]time.Time{}}}
	return nil
}

// authReqsCharge counts one provider start against the authorization
// request (review F1).
func (f *federation) authReqsCharge(req string) bool { return f.issuer.authReqs.chargeStart(req) }

// warmProviders fetches every provider's discovery once, now (tests, and
// the first round of watchProviders).
func (s *issuer) warmProviders(ctx context.Context) {
	if s.fed == nil {
		return
	}
	for _, p := range s.fed.ps.list {
		s.fed.ps.setUp(p.ID, s.fed.rp.Warm(ctx, p.ID) == nil)
	}
}

func (s *issuer) fedCookie() string {
	if s.cfg.DevPlaintext {
		return fedCookieBase
	}
	return "__Host-" + fedCookieBase
}

// pageProviders are the buttons the login page shows.
func (s *issuer) pageProviders() []pageProvider {
	if s.fed == nil {
		return nil
	}
	out := []pageProvider{}
	for _, p := range s.fed.ps.available() {
		out = append(out, pageProvider{ID: p.ID, Label: p.Label})
	}
	return out
}

// providerOrigins are the authorization endpoints' origins of the
// available providers: the page's form-action must allow the redirect
// that follows its post to /federation/<id>/start.
func (s *issuer) providerOrigins() []string {
	if s.fed == nil {
		return nil
	}
	var out []string
	for _, p := range s.fed.ps.available() {
		if o := s.fed.rp.AuthorizationOrigin(p.ID); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// fedStartHandler is POST /federation/{id}/start, from the login page.
func (s *issuer) fedStartHandler(w http.ResponseWriter, r *http.Request) {
	if s.fed == nil {
		http.NotFound(w, r)
		return
	}
	id := r.PathValue("id")
	p, ok := s.fed.ps.byID[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" {
		s.errorPage(w, http.StatusUnsupportedMediaType, "The sign-in form was not sent as a form.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPageForm)
	if err := r.ParseForm(); err != nil {
		s.errorPage(w, http.StatusBadRequest, "The sign-in form could not be read.")
		return
	}
	req, csrf := r.PostForm.Get("req"), r.PostForm.Get("csrf")
	if _, ok := s.pageRequest(r, req, csrf); !ok {
		authorizeTotal.WithLabelValues("csrf").Inc()
		s.errorPage(w, http.StatusBadRequest, "This sign-in form has expired or was not opened in this browser. Go back to the application and sign in again.")
		return
	}
	if !s.fed.authReqsCharge(req) {
		fedLogins.WithLabelValues(p.ID, "too_many").Inc()
		s.errorPage(w, http.StatusTooManyRequests, "This sign-in has been started too many times. Go back to the application and sign in again.")
		return
	}
	if !s.fed.ps.isUp(p.ID) {
		fedLogins.WithLabelValues(p.ID, "unavailable").Inc()
		s.errorPage(w, http.StatusServiceUnavailable, "That sign-in provider cannot be reached now. Go back and sign in another way.")
		return
	}
	target, handle, err := s.fed.rp.Begin(r.Context(), p.ID)
	if err != nil {
		fedLogins.WithLabelValues(p.ID, "unavailable").Inc()
		log.Warn().Str("provider", p.ID).Err(err).Msg("federated login could not start")
		s.errorPage(w, http.StatusBadGateway, "That sign-in provider cannot be reached now. Go back and sign in another way.")
		return
	}
	now := s.now()
	if !s.fed.starts.put(handle, fedStart{req: req, provider: p.ID, expires: now.Add(s.fed.ttl)}, now) {
		s.errorPage(w, http.StatusServiceUnavailable, "Too many sign-ins are in progress. Try again in a few minutes.")
		return
	}
	// SameSite=Lax: the callback is a top-level navigation from the
	// provider's origin, and a Strict cookie would not come with it.
	s.writeCookie(w, s.fedCookie(), handle, int(s.fed.ttl.Seconds()))
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// refuseFed answers a refused federated login: a page, a counter, an
// event in the Well (a SHA-256 of the subject, never the subject).
func (s *issuer) refuseFed(w http.ResponseWriter, r *http.Request, provider, subject, result string, status int, msg string) {
	fedLogins.WithLabelValues(provider, result).Inc()
	src := sourceAddr(r)
	log.Warn().Str("provider", provider).Str("subject_sha256", subjectHashHex(provider, subject)).
		Str("source", src).Str("reason", result).Msg("federated login refused")
	if subject != "" {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
		defer cancel()
		if err := s.fed.store.AppendEvent(ctx, identity.Event{Provider: provider, Subject: subject, Kind: identity.EventRefused, Reason: result, Source: src}); err != nil {
			log.Warn().Err(err).Msg("identity event not recorded")
		}
	}
	s.errorPage(w, status, msg)
}

// refuseIssuer refuses a login the provider vouches for with an issuer the
// account is not bound to (review F6): the provider id was pointed at
// another issuer while its accounts exist, and the same subject there is
// another person. The account is never given over and never re-bound; the
// refusal is an event in the Well and a line an operator can find.
func (s *issuer) refuseIssuer(w http.ResponseWriter, r *http.Request, u identity.User, presented string) {
	logIssuerMismatch(u, presented, "login")
	s.refuseFed(w, r, u.Provider, u.Subject, "issuer", http.StatusForbidden, "This account cannot be used with this sign-in provider as it is set up now. Ask an administrator.")
}

// logIssuerMismatch is the operator's line for an account met through
// another issuer than its own, whatever met it (login, scim, backchannel).
func logIssuerMismatch(u identity.User, presented, path string) {
	log.Error().Str("event", "auth.fed_issuer_mismatch").Str("provider", u.Provider).
		Str("subject_sha256", subjectHashHex(u.Provider, u.Subject)).Str("bound_issuer", u.Issuer).Str("issuer", presented).Str("path", path).
		Msg("refused: this account is bound to another issuer than the one provider " + u.Provider +
			" names now. A provider id was pointed at another issuer while its accounts exist; nobody is given them. " +
			"Give the new issuer its own provider id (wiki/Identity-Providers.md, \"Changing a provider's issuer\")")
}

func subjectHashHex(provider, subject string) string {
	if subject == "" {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(identity.SubjectHash(provider, subject))
}

// fedCallback is GET /federation/{id}/callback.
func (s *issuer) fedCallback(w http.ResponseWriter, r *http.Request) {
	if s.fed == nil {
		http.NotFound(w, r)
		return
	}
	id := r.PathValue("id")
	if _, ok := s.fed.ps.byID[id]; !ok {
		http.NotFound(w, r)
		return
	}
	ck, err := r.Cookie(s.fedCookie())
	s.writeCookie(w, s.fedCookie(), "", -1)
	if err != nil {
		s.refuseFed(w, r, id, "", "expired", http.StatusBadRequest, "This sign-in was not started in this browser. Go back to the application and sign in again.")
		return
	}
	now := s.now()
	st, ok := s.fed.starts.take(ck.Value, now)
	if !ok {
		s.refuseFed(w, r, id, "", "expired", http.StatusBadRequest, "This sign-in has expired. Go back to the application and sign in again.")
		return
	}
	// A state begun at another provider is refused by Finish (ErrMixUp),
	// which finishes for the provider in this URL, never the state's.
	// The browser that opened the authorization request: its CSRF cookie
	// comes with this top-level GET (SameSite=Lax) and must match.
	ac, err := r.Cookie(s.authzCookie())
	if err != nil {
		s.refuseFed(w, r, id, "", "expired", http.StatusBadRequest, "This sign-in has expired. Go back to the application and sign in again.")
		return
	}
	ar, ok := s.authReqs.check(st.req, ac.Value, now)
	if !ok {
		s.refuseFed(w, r, id, "", "expired", http.StatusBadRequest, "This sign-in has expired. Go back to the application and sign in again.")
		return
	}
	who, err := s.fed.rp.Finish(r.Context(), id, r.URL.Query(), ck.Value)
	if err != nil {
		result := "refused"
		if errors.Is(err, oidcrp.ErrMixUp) {
			result = "mixup"
		}
		log.Warn().Str("provider", id).Str("why", err.Error()).Msg("the provider's answer was refused")
		s.refuseFed(w, r, id, "", result, http.StatusBadRequest, "The sign-in provider's answer was refused. Go back to the application and sign in again.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	p := s.fed.ps.byID[id]
	u, err := s.fed.store.Lookup(ctx, id, who.Subject)
	switch {
	case errors.Is(err, identity.ErrNotFound):
		var ok bool
		if u, ok = s.admit(w, r, p, who, now); !ok {
			return
		}
	case errors.Is(err, identity.ErrWellDown):
		s.refuseFed(w, r, id, "", "unavailable", http.StatusServiceUnavailable, "Sign-in is not available now. Try again later.")
		return
	case err != nil:
		log.Error().Err(err).Msg("identity lookup")
		s.errorPage(w, http.StatusInternalServerError, "Sign-in failed. Try again later.")
		return
	}
	// The account, found or just made, is this person's only at the issuer
	// it is bound to (review F6); checked before anything is written or
	// said about it. An account bound to none yet is bound in fedLoggedIn.
	if err := u.IssuerHolds(who.Issuer); err != nil {
		s.refuseIssuer(w, r, u, who.Issuer)
		return
	}
	if u.Status != identity.StatusActive {
		s.refuseFed(w, r, id, who.Subject, "disabled", http.StatusForbidden, "This account is disabled here.")
		return
	}
	u = s.rereadRoles(ctx, p, who, u, sourceAddr(r))
	u = boundByMode(p, u)
	s.fedLoggedIn(w, r, st.req, ac.Value, ar, u, who.Issuer, now)
}

// fedLoggedIn hands a known, active federated user over to the code issue,
// through the key step when their roles ask for one. issuer is the one that
// vouched for this login: recording the login binds an account that has
// none to it, and refuses when another issuer bound it meanwhile.
func (s *issuer) fedLoggedIn(w http.ResponseWriter, r *http.Request, req, csrf string, ar authReq, u identity.User, issuer string, now time.Time) {
	src := sourceAddr(r)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	switch err := s.fed.store.RecordLogin(wctx, u.ID, issuer, now); {
	case errors.Is(err, identity.ErrIssuer), errors.Is(err, identity.ErrInvalid):
		if bound, lerr := s.fed.store.ByID(wctx, u.ID); lerr == nil {
			u.Issuer = bound.Issuer
		}
		s.refuseIssuer(w, r, u, issuer)
		return
	case err != nil:
		// The Well does not answer: a known person still logs in (the
		// cache), and an account with no issuer is bound at a later login.
		log.Warn().Err(err).Msg("last login not recorded")
	}
	if err := s.fed.store.AppendEvent(wctx, identity.Event{Provider: u.Provider, Subject: u.Subject, Kind: identity.EventLogin, Source: src}); err != nil {
		log.Warn().Err(err).Msg("identity event not recorded")
	}
	fu := fedAsUser(u)
	roles, extra := fu.roles, map[string]string{"assurance": u.Assurance}
	if s.needsKey(fu) {
		if len(fu.keys) >= s.cfg.MFAMinKeys {
			t, chal, err := s.tickets.issueBoundFirst(u.Name, fu.factorMark(), ar.client, hashKey(req), "fed", u.Assurance, now)
			if err != nil {
				s.errorPage(w, http.StatusInternalServerError, "Sign-in failed. Try again later.")
				return
			}
			opts, err := jsonString(s.mfaOptions(fu, chal))
			if err != nil {
				s.errorPage(w, http.StatusInternalServerError, "Sign-in failed. Try again later.")
				return
			}
			fedLogins.WithLabelValues(u.Provider, "mfa_required").Inc()
			s.loginPage(w, http.StatusOK, ar.redirect, pageData{Req: req, CSRF: csrf, Client: ar.client, KeyStep: true, Ticket: t, Options: opts, KeysNeeded: s.cfg.MFAMinKeys})
			return
		}
		// Too few keys: no role, a token good only for enrolling one, as
		// for a local admin (S-KEY-GATE Step 78).
		roles, extra = nil, map[string]string{"assurance": u.Assurance, "mfa": auth.MFAEnrol}
		mfaEnrolOnly.Inc()
		fedLogins.WithLabelValues(u.Provider, "enrol_only").Inc()
	}
	target, err := s.finishAuthorize(req, ar, fu, roles, []string{"fed"}, extra, now, src)
	if err != nil {
		s.errorPage(w, http.StatusBadRequest, "This sign-in has already been used. Go back to the application and sign in again.")
		return
	}
	fedLogins.WithLabelValues(u.Provider, "ok").Inc()
	log.Info().Str("user", u.Name).Str("client", ar.client).Bool("from_cache", u.FromCache).Str("source", src).Msg("federated login")
	s.writeCookie(w, s.authzCookie(), "", -1)
	// #nosec G710 -- target is a clients-file redirect URI (registeredRedirect) with code and state appended; TestAuthorizeRefusesWithoutRedirect and the federation tests hold it
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// boundByMode applies the provider's mode at every login, not only at the
// account's creation (review F5): through a public or OAuth-only provider
// a person holds observer or guest at most, and the token's assurance is
// the provider's kind, whatever the row says.
func boundByMode(p *fedProvider, u identity.User) identity.User {
	if p.Kind != "oidc" {
		u.Assurance = identity.AssuranceOAuth
	} else if u.Assurance == "" {
		u.Assurance = identity.AssuranceOIDC
	}
	if p.Public || p.Kind != "oidc" {
		u.Roles = slices.DeleteFunc(slices.Clone(u.Roles), func(r string) bool { return r != "observer" && r != "guest" })
	}
	return u
}

// fedAsUser is a federated user in the shape the key step reads.
func fedAsUser(u identity.User) user {
	fu := user{name: u.Name, roles: u.Roles}
	for _, k := range u.Keys {
		cred := webauthn.Credential{ID: k.CredID, COSEKey: k.COSEKey, Alg: k.Alg, UVRequired: k.UVRequired}
		if webauthn.CheckCredential(cred) != nil {
			continue
		}
		fu.keys = append(fu.keys, userKey{name: k.Name, added: k.Added, cred: cred})
	}
	return fu
}

// addFedKey enrols a key for a federated user, in the Well.
func (s *issuer) addFedKey(name, mark string, rec keyRecord) error {
	if s.fed == nil {
		return errors.New("no identity store")
	}
	id, err1 := base64.RawURLEncoding.Strict().DecodeString(rec.ID)
	cose, err2 := base64.RawURLEncoding.Strict().DecodeString(rec.COSEKey)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u, err := s.fed.store.ByName(ctx, name)
	if err != nil {
		return err
	}
	if u.FromCache {
		return identity.ErrWellDown
	}
	if fedAsUser(u).factorMark() != mark {
		return errFactorsChanged
	}
	return s.fed.store.AddKey(ctx, u.ID, identity.Key{CredID: id, COSEKey: cose, Alg: rec.Alg, UVRequired: rec.UVRequired, Name: rec.Name})
}

// jsonString is v as a JSON string (the key step's options in the page).
func jsonString(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// isFederatedName: a federated user's Kingdom name holds ':'; a local
// name never does (validUsername).
func isFederatedName(name string) bool {
	for i := 0; i < len(name); i++ {
		if name[i] == ':' {
			return true
		}
	}
	return false
}

// keyUser is the user a key step or an enrolment is for: local from the
// users file, federated from the identity store (its cache when the Well
// does not answer).
func (s *issuer) keyUser(name string) (user, bool) {
	if !isFederatedName(name) {
		s.syncUsers()
		s.mu.RLock()
		u, ok := s.users[name]
		s.mu.RUnlock()
		return u, ok
	}
	if s.fed == nil {
		return user{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u, err := s.fed.store.ByName(ctx, name)
	if err != nil || u.Status != identity.StatusActive {
		return user{}, false
	}
	return fedAsUser(u), true
}

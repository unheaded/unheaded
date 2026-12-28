// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/httputil"
	"unheaded/pkg/identity"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/scim"
)

// SCIM 2.0 per provider (ADR-158 section 3, S-FEDERATE Phase 6):
// /scim/v2/<provider>/. A provider creates, updates and above all removes
// its own people. Its token is 256 bits, kept as a SHA-256 in the Well and
// compared in constant time; with scim.allow_from, only from those
// addresses. A provider reaches only its own users; local users are not
// there at all. Deleting disables (never erases) and ends the person's
// sessions. More than scim.max_disables_per_hour disables pause the
// provider's SCIM writes until a person runs `unheaded-auth scim resume`.
// Every call is an event. Limits: 1 MiB a body, 10 requests a second.

const (
	maxLimiterKeys   = 10000
	maxSCIMBody      = 1 << 20
	scimPerSecond    = 10
	scimDefaultCount = 100
	scimContentType  = "application/scim+json"
)

var (
	scimRequests = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_auth_scim_requests_total",
		Help: "SCIM requests by provider, operation and result",
	}, []string{"provider", "op", "result"})
	scimPaused = auto.NewGaugeVec(prom.GaugeOpts{
		Name: "unheaded_auth_scim_paused",
		Help: "1 while a provider's SCIM writes are paused after too many disables in an hour; only `unheaded-auth scim resume` lifts it",
	}, []string{"provider"})
	sessionsNotEnded = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_auth_fed_sessions_not_ended_total",
		Help: "Times a federated person's browser sessions should have ended and the Well did not end them, by provider",
	}, []string{"provider"})
)

// sessionRevoker ends a federated person's sessions (migration 070).
type sessionRevoker interface {
	RevokeSubject(ctx context.Context, subject, by string) (int, error)
}

// wellRevoker calls bff_revoke_subject as identity_svc on unheaded_app.
type wellRevoker struct{ db *sql.DB }

func (w wellRevoker) RevokeSubject(ctx context.Context, subject, by string) (int, error) {
	var n int
	err := w.db.QueryRowContext(ctx, `SELECT bff_revoke_subject($1, $2)`, subject, by).Scan(&n)
	return n, err
}

// scimLimiter allows scimPerSecond requests a second per provider.
type scimLimiter struct {
	mu sync.Mutex
	w  map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func (l *scimLimiter) allow(provider string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.w) >= maxLimiterKeys {
		for k, w := range l.w {
			if now.Sub(w.start) >= time.Second {
				delete(l.w, k)
			}
		}
		if len(l.w) >= maxLimiterKeys {
			return false
		}
	}
	w, ok := l.w[provider]
	if !ok || now.Sub(w.start) >= time.Second || now.Before(w.start) {
		w = &window{start: now}
		l.w[provider] = w
	}
	w.n++
	return w.n <= scimPerSecond
}

// scimCall is one request after authentication.
type scimCall struct {
	p   *fedProvider
	op  string
	src string
	sub string // the subject an event names, when there is one
}

func scimError(w http.ResponseWriter, status int, scimType, detail string) {
	w.Header().Set("Content-Type", scimContentType)
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, status, scim.Error{Schemas: []string{scim.SchemaError}, Status: strconv.Itoa(status), ScimType: scimType, Detail: detail})
}

func scimJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", scimContentType)
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, status, v)
}

// scimAudit records one call: an event (a hash of the subject, never the
// subject or the token) and a counter.
func (s *issuer) scimAudit(c *scimCall, result string) {
	scimRequests.WithLabelValues(c.p.ID, c.op, result).Inc()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.fed.store.AppendEvent(ctx, identity.Event{Provider: c.p.ID, Subject: c.sub, Kind: identity.EventSCIM, Reason: clip(c.op+" "+result, 200), Source: c.src}); err != nil {
		log.Warn().Err(err).Msg("SCIM event not recorded")
	}
}

// scimOp is the operation as counted and recorded: from a fixed set, because
// it becomes a metric's label before anyone has shown a token.
func scimOp(method, endpoint string) string {
	if !slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, method) {
		method = "OTHER"
	}
	if !slices.Contains([]string{"Users", "Groups", "ServiceProviderConfig", "Schemas", "ResourceTypes"}, endpoint) {
		endpoint = "other"
	}
	return method + " " + endpoint
}

// scimHandler serves /scim/v2/{provider}/{rest...}.
func (s *issuer) scimHandler(w http.ResponseWriter, r *http.Request) {
	if s.fed == nil {
		http.NotFound(w, r)
		return
	}
	p, ok := s.fed.ps.byID[r.PathValue("provider")]
	if !ok || !p.SCIM.Enabled {
		http.NotFound(w, r)
		return
	}
	rest := strings.Trim(r.PathValue("rest"), "/")
	c := &scimCall{p: p, op: scimOp(r.Method, strings.SplitN(rest, "/", 2)[0]), src: sourceAddr(r)}
	// Before the token is known, a caller is a stranger: refusals are
	// counted, never written to the Well, and strangers have their own
	// budget per source, so they cannot use up the provider's (review F2).
	stranger := func(result string) { scimRequests.WithLabelValues(p.ID, c.op, result).Inc() }
	if len(p.SCIM.AllowFrom) > 0 {
		a, err := netip.ParseAddr(c.src)
		allowed := err == nil && slices.ContainsFunc(p.SCIM.AllowFrom, func(pf netip.Prefix) bool { return pf.Contains(a.Unmap()) })
		if !allowed {
			stranger("forbidden")
			scimError(w, http.StatusForbidden, "", "this source may not use SCIM for this provider")
			return
		}
	}
	now := s.now()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tok, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found || tok == "" || len(tok) > 256 {
		stranger("unauthorized")
		w.Header().Set("WWW-Authenticate", `Bearer realm="scim"`)
		scimError(w, http.StatusUnauthorized, "", "a valid SCIM token for this provider is required")
		return
	}
	if !s.fed.scimStrangers.allow(p.ID+"\x00"+c.src, now) {
		stranger("rate_limited")
		w.Header().Set("Retry-After", "1")
		scimError(w, http.StatusTooManyRequests, "", "at most 10 requests a second")
		return
	}
	st, err := s.fed.store.ProviderState(ctx, p.ID)
	if err != nil {
		stranger("unavailable")
		scimError(w, http.StatusServiceUnavailable, "", "the Well does not answer")
		return
	}
	sum := sha256.Sum256([]byte(tok))
	if len(st.TokenSHA256) != 32 || subtle.ConstantTimeCompare(sum[:], st.TokenSHA256) != 1 {
		stranger("unauthorized")
		w.Header().Set("WWW-Authenticate", `Bearer realm="scim"`)
		scimError(w, http.StatusUnauthorized, "", "a valid SCIM token for this provider is required")
		return
	}
	// The provider's own budget, charged only once it is known.
	if !s.fed.scimLimits.allow(p.ID, now) {
		s.scimAudit(c, "rate_limited")
		w.Header().Set("Retry-After", "1")
		scimError(w, http.StatusTooManyRequests, "", "at most 10 requests a second")
		return
	}
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	if write && !st.PausedAt.IsZero() {
		scimPaused.WithLabelValues(p.ID).Set(1)
		s.scimAudit(c, "paused")
		scimError(w, http.StatusServiceUnavailable, "", "this provider's SCIM writes are paused after too many disables; an administrator resumes them")
		return
	}
	if write {
		// Not paused (a resume is a host command, another process): say so.
		scimPaused.WithLabelValues(p.ID).Set(0)
	}
	var body []byte
	if write && r.Method != http.MethodDelete {
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxSCIMBody))
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				s.scimAudit(c, "too_large")
				scimError(w, http.StatusRequestEntityTooLarge, "", "at most 1 MiB")
				return
			}
			s.scimAudit(c, "bad_request")
			scimError(w, http.StatusBadRequest, "invalidSyntax", "the body could not be read")
			return
		}
	}
	parts := strings.Split(rest, "/")
	switch {
	case rest == "ServiceProviderConfig" && r.Method == http.MethodGet:
		s.scimAudit(c, "ok")
		scimJSON(w, http.StatusOK, s.scimServiceProviderConfig(p))
	case rest == "Schemas" && r.Method == http.MethodGet:
		s.scimAudit(c, "ok")
		scimJSON(w, http.StatusOK, scimSchemas())
	case rest == "ResourceTypes" && r.Method == http.MethodGet:
		s.scimAudit(c, "ok")
		scimJSON(w, http.StatusOK, scimResourceTypes())
	case parts[0] == "Users" && len(parts) == 1:
		s.scimUsers(ctx, w, r, c, body, now)
	case parts[0] == "Users" && len(parts) == 2:
		s.scimUser(ctx, w, r, c, parts[1], body, now)
	case parts[0] == "Groups" && len(parts) == 1:
		s.scimGroups(ctx, w, r, c, body)
	case parts[0] == "Groups":
		// The rest is the ID, slashes in it and all (Keycloak's group
		// paths), when they are escaped as in the Location we give: the
		// router redirects a path with two in a row before it gets here.
		id := strings.TrimPrefix(r.PathValue("rest"), "Groups/")
		if _, ok := c.p.Roles[id]; !ok {
			id = strings.TrimSuffix(id, "/")
		}
		s.scimGroup(ctx, w, r, c, id, body)
	default:
		s.scimAudit(c, "not_found")
		scimError(w, http.StatusNotFound, "", "no such endpoint")
	}
}

func (s *issuer) scimBase(p *fedProvider) string { return s.cfg.IssuerURL + "/scim/v2/" + p.ID }

func (s *issuer) scimServiceProviderConfig(p *fedProvider) map[string]any {
	no := map[string]bool{"supported": false}
	return map[string]any{
		"schemas":          []string{scim.SchemaSPConfig},
		"documentationUri": "https://github.com/unheaded/unheaded/wiki/Identity-Providers",
		"patch":            map[string]bool{"supported": true},
		"bulk":             map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":           map[string]any{"supported": true, "maxResults": scimDefaultCount},
		"changePassword":   no,
		"sort":             no,
		"etag":             no,
		"authenticationSchemes": []map[string]any{{
			"type": "oauthbearertoken", "name": "Bearer token", "primary": true,
			"description": "A per-provider token made with `unheaded-auth scim token rotate " + p.ID + "`",
		}},
		"meta": map[string]string{"resourceType": "ServiceProviderConfig", "location": s.scimBase(p) + "/ServiceProviderConfig"},
	}
}

func scimSchemas() scim.ListResponse {
	attr := func(name, typ string, required bool, mut string) map[string]any {
		return map[string]any{"name": name, "type": typ, "multiValued": false, "required": required, "mutability": mut, "returned": "default", "uniqueness": "none", "caseExact": true}
	}
	user := map[string]any{
		"schemas": []string{scim.SchemaSchema}, "id": scim.SchemaUser, "name": "User",
		"attributes": []map[string]any{
			attr("userName", "string", true, "readWrite"), attr("externalId", "string", true, "immutable"),
			attr("displayName", "string", false, "readWrite"), attr("active", "boolean", false, "readWrite"),
			{"name": "emails", "type": "complex", "multiValued": true, "required": false, "mutability": "readWrite", "returned": "default"},
		},
	}
	group := map[string]any{
		"schemas": []string{scim.SchemaSchema}, "id": scim.SchemaGroup, "name": "Group",
		"attributes": []map[string]any{attr("displayName", "string", true, "readOnly"), attr("externalId", "string", false, "immutable"),
			{"name": "members", "type": "complex", "multiValued": true, "required": false, "mutability": "readWrite", "returned": "default"}},
	}
	return scim.ListResponse{Schemas: []string{scim.SchemaList}, TotalResults: 2, StartIndex: 1, ItemsPerPage: 2, Resources: []any{user, group}}
}

func scimResourceTypes() scim.ListResponse {
	rt := func(name, endpoint, schema string) map[string]any {
		return map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"}, "id": name, "name": name, "endpoint": endpoint, "schema": schema}
	}
	return scim.ListResponse{Schemas: []string{scim.SchemaList}, TotalResults: 2, StartIndex: 1, ItemsPerPage: 2,
		Resources: []any{rt("User", "/Users", scim.SchemaUser), rt("Group", "/Groups", scim.SchemaGroup)}}
}

// scimUserOf is a stored user as a SCIM User.
func (s *issuer) scimUserOf(p *fedProvider, u identity.User) scim.User {
	active := u.Status == identity.StatusActive
	su := scim.User{Schemas: []string{scim.SchemaUser}, ID: strconv.FormatInt(u.ID, 10), ExternalID: u.ExternalID, UserName: u.UserName,
		DisplayName: u.DisplayName, Active: &active,
		Meta: &scim.Meta{ResourceType: "User", Created: u.CreatedAt.UTC().Format(time.RFC3339), Location: s.scimBase(p) + "/Users/" + strconv.FormatInt(u.ID, 10)}}
	if su.UserName == "" {
		su.UserName = u.Subject
	}
	if u.Email != "" {
		su.Emails = []scim.Email{{Value: u.Email, Primary: true}}
	}
	return su
}

// scimFind is the provider's own user with SCIM id, or 404 written.
func (s *issuer) scimFind(ctx context.Context, w http.ResponseWriter, c *scimCall, id string) (identity.User, bool) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		s.scimAudit(c, "not_found")
		scimError(w, http.StatusNotFound, "", "no such user")
		return identity.User{}, false
	}
	u, err := s.fed.store.ByID(ctx, n)
	if errors.Is(err, identity.ErrWellDown) {
		s.scimAudit(c, "unavailable")
		scimError(w, http.StatusServiceUnavailable, "", "the Well does not answer")
		return identity.User{}, false
	}
	// Another provider's user is not there for this one.
	if err != nil || u.Provider != c.p.ID {
		s.scimAudit(c, "not_found")
		scimError(w, http.StatusNotFound, "", "no such user")
		return identity.User{}, false
	}
	c.sub = u.Subject
	// Nor is a person bound to another issuer than the provider names now.
	if !s.scimIssuerHolds(c, u) {
		scimError(w, http.StatusNotFound, "", "no such user")
		return identity.User{}, false
	}
	return u, true
}

// scimIssuerHolds reports whether u is a person of the issuer this provider
// names now (or bound to none yet). When not, the call is recorded and
// logged for the operator, and the caller answers; nothing is changed.
func (s *issuer) scimIssuerHolds(c *scimCall, u identity.User) bool {
	if u.IssuerHolds(c.p.rp.Issuer) == nil {
		return true
	}
	c.sub = u.Subject
	logIssuerMismatch(u, c.p.rp.Issuer, "scim")
	s.scimAudit(c, "issuer")
	return false
}

func storeError(s *issuer, w http.ResponseWriter, c *scimCall, err error) {
	switch {
	case errors.Is(err, identity.ErrExists):
		s.scimAudit(c, "conflict")
		scimError(w, http.StatusConflict, "uniqueness", "this person, externalId or userName exists at this provider")
	case errors.Is(err, identity.ErrInvalid):
		s.scimAudit(c, "invalid")
		scimError(w, http.StatusBadRequest, "invalidValue", "refused by the schema's rules")
	case errors.Is(err, identity.ErrCapHour), errors.Is(err, identity.ErrCapTotal):
		s.scimAudit(c, "capped")
		w.Header().Set("Retry-After", "3600")
		scimError(w, http.StatusTooManyRequests, "", "not accepting new accounts now (the provider's caps)")
	case errors.Is(err, identity.ErrNotFound):
		s.scimAudit(c, "not_found")
		scimError(w, http.StatusNotFound, "", "no such user")
	default:
		s.scimAudit(c, "unavailable")
		scimError(w, http.StatusServiceUnavailable, "", "the Well does not answer")
	}
}

func (s *issuer) scimUsers(ctx context.Context, w http.ResponseWriter, r *http.Request, c *scimCall, body []byte, now time.Time) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		var users []identity.User
		var err error
		if f := q.Get("filter"); f != "" {
			flt, perr := scim.ParseFilter(f)
			if perr != nil {
				s.scimAudit(c, "invalid_filter")
				scimError(w, http.StatusBadRequest, scim.ScimType(perr), perr.Error())
				return
			}
			users, err = s.fed.store.FindSCIM(ctx, c.p.ID, flt.Attr, flt.Value)
		} else {
			users, err = s.fed.store.List(ctx, c.p.ID)
		}
		if err != nil {
			storeError(s, w, c, err)
			return
		}
		// People bound to another issuer are not this provider's (review F6).
		n := len(users)
		users = slices.DeleteFunc(users, func(u identity.User) bool { return u.IssuerHolds(c.p.rp.Issuer) != nil })
		if n != len(users) {
			log.Error().Str("event", "auth.fed_issuer_mismatch").Str("provider", c.p.ID).Int("accounts", n-len(users)).Str("issuer", c.p.rp.Issuer).Str("path", "scim").
				Msg("SCIM list: accounts bound to another issuer than the one this provider names now were left out (wiki/Identity-Providers.md, \"Changing a provider's issuer\")")
		}
		start, _ := strconv.Atoi(q.Get("startIndex"))
		if start < 1 {
			start = 1
		}
		count, cerr := strconv.Atoi(q.Get("count"))
		if cerr != nil || count < 0 || count > scimDefaultCount {
			count = scimDefaultCount
		}
		res := []any{}
		for i := start - 1; i < len(users) && len(res) < count; i++ {
			res = append(res, s.scimUserOf(c.p, users[i]))
		}
		s.scimAudit(c, "ok")
		scimJSON(w, http.StatusOK, scim.ListResponse{Schemas: []string{scim.SchemaList}, TotalResults: len(users), StartIndex: start, ItemsPerPage: len(res), Resources: res})
	case http.MethodPost:
		su, err := scim.ParseUser(body)
		if err != nil {
			s.scimAudit(c, "invalid")
			scimError(w, http.StatusBadRequest, scim.ScimType(err), err.Error())
			return
		}
		c.sub = su.ExternalID
		// A person made at first login has no externalId yet: the provider
		// naming their subject adopts them (no new account, no cap spent).
		// Never a person bound to another issuer than the provider's (review
		// F6): their subject at this issuer is somebody else.
		ex, lerr := s.fed.store.Lookup(ctx, c.p.ID, su.ExternalID)
		if lerr == nil && !s.scimIssuerHolds(c, ex) {
			scimError(w, http.StatusConflict, "uniqueness", "this externalId is an account of another issuer at this provider id; an administrator decides")
			return
		}
		if lerr == nil && ex.ExternalID == "" {
			s.scimAdoptByPost(ctx, w, c, ex, su, now)
			return
		}
		// The same POST again, after one that made them disabled and could not
		// end the sessions: that first, then the answer that they exist.
		if lerr == nil && su.Active != nil && !*su.Active && ex.Status != identity.StatusActive && !s.scimEndSessions(ctx, w, c, ex) {
			return
		}
		roles := []string{}
		if c.p.DefaultRole != "" {
			roles = append(roles, c.p.DefaultRole)
		}
		// A person who arrives inactive is made disabled in the same step:
		// they never had an access here to lose, so it is no disable and
		// the hour's cap on those has no say.
		inactive, reason := su.Active != nil && !*su.Active, "scim"
		if inactive {
			reason = "scim: arrived inactive"
		}
		// Bound from the start to the issuer this provider names: the one
		// whose tokens will carry this subject.
		u, err := s.fed.store.CreateCapped(ctx, identity.NewUser{Provider: c.p.ID, Subject: su.ExternalID, Issuer: c.p.rp.Issuer, ExternalID: su.ExternalID, UserName: su.UserName,
			DisplayName: su.DisplayName, Email: su.PrimaryEmail(), Assurance: identity.AssuranceOIDC, Roles: roles, Disabled: inactive},
			reason, c.src, c.p.MaxNewPerHour, c.p.MaxUsers, now)
		if err != nil {
			storeError(s, w, c, err)
			return
		}
		// A session under this name can only be of a person deleted here.
		if inactive && !s.scimEndSessions(ctx, w, c, u) {
			return
		}
		s.scimAudit(c, "created")
		w.Header().Set("Location", s.scimBase(c.p)+"/Users/"+strconv.FormatInt(u.ID, 10))
		scimJSON(w, http.StatusCreated, s.scimUserOf(c.p, u))
	default:
		s.scimAudit(c, "method")
		scimError(w, http.StatusMethodNotAllowed, "", "GET or POST")
	}
}

// scimAdopt records u's subject as their externalId: u was made at first
// login and the provider now names them over SCIM. Roles and status are
// not touched. false means the answer has been written.
func (s *issuer) scimAdopt(ctx context.Context, w http.ResponseWriter, c *scimCall, u *identity.User) bool {
	if err := s.fed.store.Adopt(ctx, u.ID, u.Subject); err != nil {
		storeError(s, w, c, err)
		return false
	}
	u.ExternalID = u.Subject
	_ = s.fed.store.AppendEvent(ctx, identity.Event{Provider: u.Provider, Subject: u.Subject, Kind: identity.EventSCIM, Reason: "adopted: made at first login", Source: c.src})
	log.Info().Str("provider", u.Provider).Str("user", u.Name).Msg("a first-login person is now managed by SCIM")
	return true
}

// scimAdoptByPost answers a POST that names a first-login person: the
// person they already are, with the profile the provider sent. It never
// enables anyone; active:false disables as it does for a new person.
func (s *issuer) scimAdoptByPost(ctx context.Context, w http.ResponseWriter, c *scimCall, u identity.User, su scim.User, now time.Time) {
	if !s.scimAdopt(ctx, w, c, &u) {
		return
	}
	if err := s.fed.store.UpdateProfile(ctx, u.ID, su.DisplayName, su.PrimaryEmail(), su.UserName); err != nil {
		storeError(s, w, c, err)
		return
	}
	if su.Active != nil && !*su.Active {
		if !s.scimDisable(ctx, w, c, u, now) {
			return
		}
	}
	u2, err := s.fed.store.ByID(ctx, u.ID)
	if err != nil {
		storeError(s, w, c, err)
		return
	}
	s.scimAudit(c, "adopted")
	w.Header().Set("Location", s.scimBase(c.p)+"/Users/"+strconv.FormatInt(u2.ID, 10))
	scimJSON(w, http.StatusCreated, s.scimUserOf(c.p, u2))
}

// scimDisable disables u and ends their sessions, unless the provider has
// used its disables for the hour: then its SCIM writes pause and nothing
// is disabled. false means the answer has been written.
func (s *issuer) scimDisable(ctx context.Context, w http.ResponseWriter, c *scimCall, u identity.User, now time.Time) bool {
	if u.Status == identity.StatusActive {
		err := s.fed.store.DisableCapped(ctx, u.ID, c.p.ID, "scim", c.src, c.p.SCIM.MaxDisablesPerHour, now.Add(-time.Hour), now)
		if errors.Is(err, identity.ErrCapDisable) {
			if err := s.fed.store.SetPaused(ctx, c.p.ID, now); err != nil {
				storeError(s, w, c, err)
				return false
			}
			scimPaused.WithLabelValues(c.p.ID).Set(1)
			log.Error().Str("provider", c.p.ID).Str("event", "auth.scim_paused").
				Msg("SCIM writes paused: more disables in an hour than scim.max_disables_per_hour; `unheaded-auth scim resume` lifts it")
			s.scimAudit(c, "paused")
			scimError(w, http.StatusServiceUnavailable, "", "this provider's SCIM writes are paused after too many disables; an administrator resumes them")
			return false
		}
		if err != nil {
			storeError(s, w, c, err)
			return false
		}
	}
	return s.scimEndSessions(ctx, w, c, u)
}

// scimEndSessions ends a disabled person's sessions. When that fails the
// provider gets a 503 and asks again; the disable stands, and the same call
// then ends them. false means the answer has been written.
func (s *issuer) scimEndSessions(ctx context.Context, w http.ResponseWriter, c *scimCall, u identity.User) bool {
	if s.revokeFederated(ctx, u, "scim:"+c.p.ID) == nil {
		return true
	}
	s.scimAudit(c, "sessions_not_ended")
	w.Header().Set("Retry-After", "30")
	scimError(w, http.StatusServiceUnavailable, "", "the person is disabled, but their sessions could not be ended; send the same request again")
	return false
}

// revokeFederated ends u's browser sessions; a failure is loud, and the
// disable stands (tokens end within 15 minutes regardless).
func (s *issuer) revokeFederated(ctx context.Context, u identity.User, by string) error {
	if s.cfg.Revoker == nil {
		return nil
	}
	n, err := s.cfg.Revoker.RevokeSubject(ctx, u.Name, by)
	if err != nil {
		sessionsNotEnded.WithLabelValues(u.Provider).Inc()
		log.Error().Err(err).Str("user", u.Name).Msg("sessions not ended; they end by themselves when idle")
		return err
	}
	log.Info().Str("user", u.Name).Int("sessions", n).Str("by", by).Msg("federated sessions ended")
	return nil
}

// sayPaused sets each SCIM provider's paused gauge from the Well: a pause
// outlives the issuer, and `scim resume` is another process. A Well that does
// not answer leaves the gauge as it was.
func (s *issuer) sayPaused(ctx context.Context) {
	for _, p := range s.fed.ps.list {
		if !p.SCIM.Enabled {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		st, err := s.fed.store.ProviderState(cctx, p.ID)
		cancel()
		if err != nil {
			continue
		}
		v := 0.0
		if !st.PausedAt.IsZero() {
			v = 1
		}
		scimPaused.WithLabelValues(p.ID).Set(v)
	}
}

func (s *issuer) scimUser(ctx context.Context, w http.ResponseWriter, r *http.Request, c *scimCall, id string, body []byte, now time.Time) {
	u, ok := s.scimFind(ctx, w, c, id)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.scimAudit(c, "ok")
		scimJSON(w, http.StatusOK, s.scimUserOf(c.p, u))
		return
	case http.MethodDelete:
		if !s.scimDisable(ctx, w, c, u, now) {
			return
		}
		s.scimAudit(c, "disabled")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodPut, http.MethodPatch:
	default:
		s.scimAudit(c, "method")
		scimError(w, http.StatusMethodNotAllowed, "", "GET, PUT, PATCH or DELETE")
		return
	}
	display, email, userName := u.DisplayName, u.Email, u.UserName
	var active *bool
	if r.Method == http.MethodPut {
		su, err := scim.ParseUser(body)
		if err != nil {
			s.scimAudit(c, "invalid")
			scimError(w, http.StatusBadRequest, scim.ScimType(err), err.Error())
			return
		}
		if su.ExternalID != u.ExternalID {
			// A person made at first login has none yet. The provider
			// naming them by the subject its tokens carry adopts them;
			// any other value is a change, and externalId never changes.
			if u.ExternalID != "" || su.ExternalID != u.Subject {
				s.scimAudit(c, "invalid")
				scimError(w, http.StatusBadRequest, "mutability", "externalId never changes")
				return
			}
			if !s.scimAdopt(ctx, w, c, &u) {
				return
			}
		}
		display, email, userName, active = su.DisplayName, su.PrimaryEmail(), su.UserName, su.Active
	} else {
		p, err := scim.ParseUserPatch(body)
		if err != nil {
			s.scimAudit(c, "invalid")
			scimError(w, http.StatusBadRequest, scim.ScimType(err), err.Error())
			return
		}
		if p.DisplayName != nil {
			display = *p.DisplayName
		}
		if p.Email != nil {
			email = *p.Email
		}
		if p.UserName != nil {
			userName = *p.UserName
		}
		active = p.Active
	}
	if display != u.DisplayName || email != u.Email || userName != u.UserName {
		if err := s.fed.store.UpdateProfile(ctx, u.ID, display, email, userName); err != nil {
			storeError(s, w, c, err)
			return
		}
	}
	if active != nil && !*active {
		if !s.scimDisable(ctx, w, c, u, now) {
			return
		}
	} else if active != nil && *active && u.Status != identity.StatusActive {
		if err := s.fed.store.Enable(ctx, u.ID); err != nil {
			storeError(s, w, c, err)
			return
		}
		_ = s.fed.store.AppendEvent(ctx, identity.Event{Provider: u.Provider, Subject: u.Subject, Kind: identity.EventEnabled, Reason: "scim", Source: c.src})
	}
	u2, err := s.fed.store.ByID(ctx, u.ID)
	if err != nil {
		storeError(s, w, c, err)
		return
	}
	s.scimAudit(c, "updated")
	scimJSON(w, http.StatusOK, s.scimUserOf(c.p, u2))
}

// The provider's groups are its roles table's group IDs, nothing else.
func (s *issuer) scimGroupOf(p *fedProvider, id string) scim.Group {
	return scim.Group{Schemas: []string{scim.SchemaGroup}, ID: id, ExternalID: id, DisplayName: id,
		Meta: &scim.Meta{ResourceType: "Group", Location: s.scimBase(p) + "/Groups/" + url.PathEscape(id)}}
}

func (s *issuer) scimGroups(ctx context.Context, w http.ResponseWriter, r *http.Request, c *scimCall, body []byte) {
	if r.Method == http.MethodPost {
		s.scimAdoptGroup(ctx, w, c, body)
		return
	}
	if r.Method != http.MethodGet {
		s.scimAudit(c, "forbidden")
		scimError(w, http.StatusForbidden, "mutability", "groups are the provider's roles table on the issuer's host; they are not created over SCIM")
		return
	}
	ids := make([]string, 0, len(c.p.Roles))
	for g := range c.p.Roles {
		ids = append(ids, g)
	}
	sort.Strings(ids)
	res := []any{}
	for _, g := range ids {
		res = append(res, s.scimGroupOf(c.p, g))
	}
	s.scimAudit(c, "ok")
	scimJSON(w, http.StatusOK, scim.ListResponse{Schemas: []string{scim.SchemaList}, TotalResults: len(res), StartIndex: 1, ItemsPerPage: len(res), Resources: res})
}

// scimAdoptGroup answers a POST whose externalId is a group ID of the roles
// table with that group: providers create a group before they send who is in
// it, and without an answer they never do. No group is made, and any other is
// refused.
func (s *issuer) scimAdoptGroup(ctx context.Context, w http.ResponseWriter, c *scimCall, body []byte) {
	g, err := scim.ParseGroupCreate(body)
	if err != nil {
		s.scimAudit(c, "invalid")
		scimError(w, http.StatusBadRequest, scim.ScimType(err), err.Error())
		return
	}
	role, ok := c.p.Roles[g.ExternalID]
	if !ok {
		s.scimAudit(c, "forbidden")
		scimError(w, http.StatusForbidden, "mutability", "groups are the provider's roles table on the issuer's host, found by externalId; no others are created over SCIM")
		return
	}
	users, ok := s.scimMembers(ctx, w, c, g.Members)
	c.about(users)
	if !ok || !s.scimRole(ctx, w, c, g.ExternalID, role, users, true) {
		return
	}
	s.scimAudit(c, "adopted")
	res := s.scimGroupOf(c.p, g.ExternalID)
	w.Header().Set("Location", res.Meta.Location)
	scimJSON(w, http.StatusCreated, res)
}

// scimMembers finds the provider's own users named, every one before anything
// changes; false when the answer is written already.
func (s *issuer) scimMembers(ctx context.Context, w http.ResponseWriter, c *scimCall, ids []string) ([]identity.User, bool) {
	users := make([]identity.User, 0, len(ids))
	for _, m := range ids {
		c.sub = "" // a refusal is not about the member found before it
		u, ok := s.scimFind(ctx, w, c, m)
		if !ok {
			return nil, false
		}
		users = append(users, u)
	}
	return users, true
}

// about names the call's one person in its event, and nobody when it is about
// several: a member whose role changes has an event of their own.
func (c *scimCall) about(users []identity.User) {
	c.sub = ""
	for _, u := range users {
		if c.sub != "" && c.sub != u.Subject {
			c.sub = ""
			return
		}
		c.sub = u.Subject
	}
}

// scimRole gives the users the group's role, or takes it from them; false
// when the answer is written already.
func (s *issuer) scimRole(ctx context.Context, w http.ResponseWriter, c *scimCall, group, role string, users []identity.User, grant bool) bool {
	for _, u := range users {
		// Named twice in one call, or in both lists: what is there now counts.
		u, err := s.fed.store.ByID(ctx, u.ID)
		if err != nil {
			storeError(s, w, c, err)
			return false
		}
		roles := slices.Clone(u.Roles)
		if grant && !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
		if !grant {
			roles = slices.DeleteFunc(roles, func(x string) bool { return x == role })
		}
		if slices.Equal(roles, u.Roles) {
			continue
		}
		if err := s.fed.store.SetRoles(ctx, u.ID, roles); err != nil {
			storeError(s, w, c, err)
			return false
		}
		verb := map[bool]string{true: "scim group add ", false: "scim group remove "}[grant]
		_ = s.fed.store.AppendEvent(ctx, identity.Event{Provider: u.Provider, Subject: u.Subject, Kind: identity.EventRole, Reason: clip(verb+group, 200), Source: c.src})
	}
	return true
}

// scimGroup: GET a mapped group, or PATCH its members, which adds or
// removes the group's role from each of this provider's users named.
func (s *issuer) scimGroup(ctx context.Context, w http.ResponseWriter, r *http.Request, c *scimCall, id string, body []byte) {
	role, ok := c.p.Roles[id]
	if !ok {
		s.scimAudit(c, "not_found")
		scimError(w, http.StatusNotFound, "", "no such group in this provider's roles table")
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.scimAudit(c, "ok")
		scimJSON(w, http.StatusOK, s.scimGroupOf(c.p, id))
		return
	case http.MethodPatch:
	default:
		s.scimAudit(c, "forbidden")
		scimError(w, http.StatusForbidden, "mutability", "a group's members change by PATCH only")
		return
	}
	gp, err := scim.ParseGroupPatch(body)
	if err != nil {
		s.scimAudit(c, "invalid")
		scimError(w, http.StatusBadRequest, scim.ScimType(err), err.Error())
		return
	}
	// externalId or id may be repeated, and only as it is.
	if slices.ContainsFunc(gp.Named, func(n string) bool { return n != id }) {
		s.scimAudit(c, "invalid")
		scimError(w, http.StatusBadRequest, "mutability", "a group's id and externalId never change")
		return
	}
	add := gp.Add
	if gp.Replace != nil {
		// Membership is not kept, only roles: replace adds the role to
		// those named; removing it from others needs their removal.
		add = append(add, *gp.Replace...)
	}
	in, ok := s.scimMembers(ctx, w, c, add)
	if !ok {
		return
	}
	out, ok := s.scimMembers(ctx, w, c, gp.Remove)
	c.about(slices.Concat(in, out))
	if !ok || !s.scimRole(ctx, w, c, id, role, in, true) || !s.scimRole(ctx, w, c, id, role, out, false) {
		return
	}
	s.scimAudit(c, "updated")
	w.WriteHeader(http.StatusNoContent)
}

// runSCIM implements `unheaded-auth scim token rotate <provider>`,
// `scim resume <provider>` and `scim status <provider>...`.
func runSCIM(args []string, stdout, stderr io.Writer) int {
	usage := "usage: unheaded-auth scim token rotate <provider> | resume <provider> | status <provider>..."
	ok := len(args) == 3 && args[0] == "token" && args[1] == "rotate" || len(args) == 2 && args[0] == "resume" || len(args) >= 2 && args[0] == "status"
	if !ok {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	store, closeStore, err := openFedStore()
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	defer closeStore()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	switch args[0] {
	case "token":
		p := args[2]
		if !identity.ValidProvider(p) {
			fmt.Fprintf(stderr, "unheaded-auth: provider id %q\n", p)
			return 2
		}
		tok, err := random256()
		if err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
			return 1
		}
		sum := sha256.Sum256([]byte(tok))
		if err := store.SetSCIMToken(ctx, p, sum[:], time.Now()); err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "SCIM token for %s, shown once (the old one no longer works):\n\n  %s\n\n", p, tok)
	case "resume":
		if err := store.SetPaused(ctx, args[1], time.Time{}); err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
			return 1
		}
		scimPaused.WithLabelValues(args[1]).Set(0)
		fmt.Fprintf(stdout, "SCIM writes of %s resumed\n", args[1])
	case "status":
		for _, p := range args[1:] {
			st, err := store.ProviderState(ctx, p)
			if err != nil {
				fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
				return 1
			}
			state := "no token"
			if len(st.TokenSHA256) == 32 {
				state = "token set " + st.TokenSetAt.UTC().Format(time.RFC3339)
			}
			if !st.PausedAt.IsZero() {
				state += ", PAUSED since " + st.PausedAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(stdout, "%s\t%s\n", p, state)
		}
	}
	return 0
}

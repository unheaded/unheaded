// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package identity keeps the people who sign in with an adopter's own
// identity provider (ADR-158, S-FEDERATE Phase 4): the Well's schema
// identity (migrations 068, 069), a memory store with the same rules for
// tests, and a cache that lets a known person log in for an hour while
// the Well does not answer. A person is (provider, subject) at the issuer
// that vouched for them: the row keeps that issuer, and a login whose
// issuer is another's is refused (review F6), so a provider id pointed at
// another issuer does not hand its accounts over. Their Kingdom name is
// "<provider>:<subject>", which no local name can be. Nothing is ever
// written from the cache.
package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Errors.
var (
	ErrNotFound = errors.New("identity: no such user")
	ErrExists   = errors.New("identity: the user exists")
	ErrInvalid  = errors.New("identity: refused by the schema's rules")
	ErrWellDown = errors.New("identity: the Well does not answer")
	// ErrCapHour and ErrCapTotal: a provider's new accounts in the last
	// hour, or its accounts in all, are at the cap (ADR-158 section 2).
	ErrCapHour  = errors.New("identity: the provider's new accounts this hour are at the cap")
	ErrCapTotal = errors.New("identity: the provider's accounts are at the cap")
	// ErrCapPublic: public accounts across every public provider are at
	// public.max_users_total.
	ErrCapPublic = errors.New("identity: public accounts are at the cap")
	// ErrCapDisable: the provider used its disables for the hour.
	ErrCapDisable = errors.New("identity: the provider's disables this hour are at the cap")
	// ErrIssuer: the account is bound to another issuer than the one that
	// vouches now (review F6). Never adopted, never re-bound.
	ErrIssuer = errors.New("identity: the account belongs to another issuer")
)

// MaxIssuer bounds an issuer identifier, in bytes (the column's CHECK
// counts characters, which are never more).
const MaxIssuer = 1024

// Status and assurance values.
const (
	StatusActive   = "active"
	StatusDisabled = "disabled"
	AssuranceOIDC  = "oidc"
	AssuranceOAuth = "oauth"
)

// Event kinds (identity.events.kind).
const (
	EventLogin    = "login"
	EventCreated  = "created"
	EventRole     = "role"
	EventSCIM     = "scim"
	EventRefused  = "refused"
	EventDisabled = "disabled"
	EventEnabled  = "enabled"
	EventDeleted  = "deleted"
	EventLogout   = "logout"
)

var eventKinds = []string{EventLogin, EventCreated, EventRole, EventSCIM, EventRefused, EventDisabled, EventEnabled, EventDeleted, EventLogout}

// Roles a federated user may hold: the issuer's roles; never service.
var Roles = []string{"admin", "operator", "viewer", "observer", "guest"}

// boundedRoles are what a public or OAuth-only user may hold.
var boundedRoles = []string{"observer", "guest"}

var providerRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidProvider reports whether id can name a provider.
func ValidProvider(id string) bool { return providerRe.MatchString(id) }

// Name is a federated user's Kingdom name.
func Name(provider, subject string) string { return provider + ":" + subject }

// SubjectHash is what the events table keeps instead of the subject: a
// SHA-256 of the Kingdom name, so the same subject at two providers is two
// hashes.
func SubjectHash(provider, subject string) []byte {
	s := sha256.Sum256([]byte(Name(provider, subject)))
	return s[:]
}

// User is one federated person.
type User struct {
	ID       int64
	Provider string
	Subject  string
	// Issuer is the issuer that vouched for this person: the verified iss
	// of the ID token at the login that made or first used the account
	// (an OAuth-only provider's configured issuer; the provider's
	// configured issuer for an account made over SCIM). "" for an account
	// nobody has logged in to since it was made by a host command or
	// before migration 073: RecordLogin binds it.
	Issuer      string
	Name        string
	DisplayName string
	Email       string
	Status      string
	Assurance   string
	Public      bool
	ExternalID  string
	UserName    string // SCIM's userName: display and lookup only
	Roles       []string
	Keys        []Key
	CreatedAt   time.Time
	LastLoginAt time.Time
	// FromCache is set when the Well did not answer and this is the last
	// answer it gave, less than an hour old.
	FromCache bool
}

// Key is one of a federated user's security keys (ADR-157). The counter
// is not kept here: the issuer keeps every key's counter in its state
// directory.
type Key struct {
	CredID     []byte
	COSEKey    []byte
	Alg        int
	UVRequired bool
	Name       string
	Added      time.Time
}

// IssuerHolds is nil when a person vouched for by issuer may be this user:
// the user is bound to that issuer, or to none yet. ErrIssuer otherwise,
// and for an empty issuer. The comparison is exact, as the iss claim's is.
func (u User) IssuerHolds(issuer string) error {
	if issuer == "" || (u.Issuer != "" && u.Issuer != issuer) {
		return ErrIssuer
	}
	return nil
}

// NewUser is a user to create.
type NewUser struct {
	Provider string
	Subject  string
	// Issuer binds the new account; "" leaves it to the first login.
	Issuer      string
	DisplayName string
	Email       string
	Assurance   string // "" is oidc
	Public      bool
	ExternalID  string
	UserName    string
	Roles       []string
	// Disabled makes the account disabled from the start: a person the
	// provider names who is not active there. No "disabled" event is
	// written, and none is counted: nobody lost an access they had.
	Disabled bool
}

// status is the status a new user starts with.
func (u NewUser) status() string {
	if u.Disabled {
		return StatusDisabled
	}
	return StatusActive
}

// Event is one line of identity.events.
type Event struct {
	Provider string
	Subject  string
	Kind     string
	Reason   string
	Source   string
}

// Store is where federated users live.
type Store interface {
	Lookup(ctx context.Context, provider, subject string) (User, error)
	ByName(ctx context.Context, name string) (User, error)
	List(ctx context.Context, provider string) ([]User, error)
	// Create makes the user and its roles, and appends a "created" event
	// with reason and source, in one transaction.
	Create(ctx context.Context, u NewUser, reason, source string) (User, error)
	SetRoles(ctx context.Context, id int64, roles []string) error
	Disable(ctx context.Context, id int64, at time.Time) error
	Enable(ctx context.Context, id int64) error
	// RecordLogin records a login at at by the person issuer vouched for:
	// last_login_at, and the issuer on a row that has none, in one step.
	// ErrIssuer when the row is bound to another issuer; nothing changes
	// then. ErrInvalid for an empty or oversized issuer.
	RecordLogin(ctx context.Context, id int64, issuer string, at time.Time) error
	CountCreatedSince(ctx context.Context, provider string, since time.Time) (int, error)
	CountUsers(ctx context.Context, provider string) (int, error)
	AppendEvent(ctx context.Context, e Event) error
	// CreateCapped is Create when, counted under the provider's lock, fewer
	// than maxHour accounts were created since now-1h and fewer than
	// maxTotal exist: two issuers behind one Well share the caps.
	CreateCapped(ctx context.Context, u NewUser, reason, source string, maxHour, maxTotal int, now time.Time) (User, error)
	// CreatePublic is CreateCapped for a public account (ADR-158 2a), also
	// capped at maxPublic public accounts across every provider, counted
	// under one lock all public creations share.
	CreatePublic(ctx context.Context, u NewUser, reason, source string, maxHour, maxTotal, maxPublic int, now time.Time) (User, error)
	// DisableCapped disables user id and appends a "disabled" event with
	// reason, if fewer than max such events of the provider are newer than
	// since, counted under the provider's lock in the same transaction
	// (review F10); ErrCapDisable otherwise, and nothing changes.
	DisableCapped(ctx context.Context, id int64, provider, reason, source string, max int, since, now time.Time) error
	// DeleteIdlePublic deletes provider's public accounts last used before
	// before, and returns who they were. Nothing else is ever deleted.
	DeleteIdlePublic(ctx context.Context, provider string, before time.Time) ([]User, error)
	// AddKey enrols a security key; a credential id belongs to one user.
	AddKey(ctx context.Context, id int64, k Key) error

	// SCIM (S-FEDERATE Phase 6).
	ByID(ctx context.Context, id int64) (User, error)
	// FindSCIM finds a provider's users by userName or externalId, exact.
	FindSCIM(ctx context.Context, provider, attr, value string) ([]User, error)
	UpdateProfile(ctx context.Context, id int64, displayName, email, userName string) error
	// Adopt gives a person who has none (made at first login) the
	// externalId SCIM names them by. ErrExists when they hold another
	// value or another person of the provider holds this one; the same
	// value again changes nothing.
	Adopt(ctx context.Context, id int64, externalID string) error
	ProviderState(ctx context.Context, provider string) (ProviderState, error)
	SetSCIMToken(ctx context.Context, provider string, sha256 []byte, at time.Time) error
	// SetPaused pauses a provider's SCIM writes at at; a zero at resumes.
	SetPaused(ctx context.Context, provider string, at time.Time) error
	// CountEvents counts a provider's events of kind and reason since.
	CountEvents(ctx context.Context, provider, kind, reason string, since time.Time) (int, error)
}

// ProviderState is a provider's row of provider_state.
type ProviderState struct {
	TokenSHA256 []byte
	TokenSetAt  time.Time
	PausedAt    time.Time
}

// SCIM's two filterable attributes.
const (
	AttrUserName   = "userName"
	AttrExternalID = "externalId"
)

// maxKeys matches the issuer's limit for a local user.
const maxKeys = 8

func checkKey(k Key) error {
	if len(k.CredID) < 16 || len(k.CredID) > 1023 || len(k.COSEKey) < 32 || len(k.COSEKey) > 1024 || (k.Alg != -7 && k.Alg != -8) || k.Name == "" || len(k.Name) > 64 {
		return fmt.Errorf("%w: key", ErrInvalid)
	}
	return nil
}

// checkNew applies the schema's rules before a write, so the memory store
// and the Well refuse the same users.
func checkNew(u NewUser) (NewUser, error) {
	if !ValidProvider(u.Provider) {
		return u, fmt.Errorf("%w: provider id %q", ErrInvalid, u.Provider)
	}
	if u.Subject == "" || len(u.Subject) > 255 || len(u.DisplayName) > 255 || len(u.Email) > 320 || len(u.ExternalID) > 255 || len(u.UserName) > 255 || len(u.Issuer) > MaxIssuer {
		return u, fmt.Errorf("%w: a field out of bounds", ErrInvalid)
	}
	if err := checkText(u.Subject, u.DisplayName, u.Email, u.ExternalID, u.UserName, u.Issuer); err != nil {
		return u, err
	}
	if u.Assurance == "" {
		u.Assurance = AssuranceOIDC
	}
	if u.Assurance != AssuranceOIDC && u.Assurance != AssuranceOAuth {
		return u, fmt.Errorf("%w: assurance %q", ErrInvalid, u.Assurance)
	}
	roles, err := checkRoles(u.Roles, u.Public || u.Assurance == AssuranceOAuth)
	if err != nil {
		return u, err
	}
	u.Roles = roles
	return u, nil
}

// checkText refuses what PostgreSQL's text cannot hold, a NUL: the Well
// refuses the statement, and SCIM would be told to try the same again.
func checkText(all ...string) error {
	for _, s := range all {
		if strings.ContainsRune(s, 0) {
			return fmt.Errorf("%w: a NUL in a field", ErrInvalid)
		}
	}
	return nil
}

// checkRoles returns roles sorted and de-duplicated, refusing an unknown
// one and, for a bounded (public or OAuth-only) user, anything above
// observer.
func checkRoles(roles []string, bounded bool) ([]string, error) {
	out := []string{}
	for _, r := range roles {
		if !slices.Contains(Roles, r) {
			return nil, fmt.Errorf("%w: role %q", ErrInvalid, r)
		}
		if bounded && !slices.Contains(boundedRoles, r) {
			return nil, fmt.Errorf("%w: a public or OAuth-only user may hold observer or guest only, not %s", ErrInvalid, r)
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out, nil
}

// MemStore is a Store in memory with the Well's rules, for tests and a
// development issuer.
type MemStore struct {
	states map[string]*ProviderState
	now    func() time.Time
	capMu  sync.Mutex // CreateCapped's count and create are one step
	mu     sync.Mutex
	next   int64
	users  map[int64]*User
	events []memEvent
}

type memEvent struct {
	Event
	at time.Time
}

// NewMemStore makes an empty memory store.
func NewMemStore(now func() time.Time) *MemStore {
	if now == nil {
		now = time.Now
	}
	return &MemStore{now: now, users: map[int64]*User{}, states: map[string]*ProviderState{}}
}

func cloneUser(u *User) User {
	c := *u
	c.Roles = slices.Clone(u.Roles)
	c.Keys = slices.Clone(u.Keys)
	return c
}

// AddKey implements Store.
func (m *MemStore) AddKey(_ context.Context, id int64, k Key) error {
	if err := checkKey(k); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	for _, o := range m.users {
		for _, ok := range o.Keys {
			if string(ok.CredID) == string(k.CredID) || (o.ID == id && ok.Name == k.Name) {
				return ErrExists
			}
		}
	}
	if len(u.Keys) >= maxKeys {
		return fmt.Errorf("%w: eight keys already", ErrInvalid)
	}
	if k.Added.IsZero() {
		k.Added = m.now()
	}
	u.Keys = append(u.Keys, k)
	return nil
}

// Lookup implements Store.
func (m *MemStore) Lookup(_ context.Context, provider, subject string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.users {
		if u.Provider == provider && u.Subject == subject {
			return cloneUser(u), nil
		}
	}
	return User{}, ErrNotFound
}

// ByName implements Store.
func (m *MemStore) ByName(_ context.Context, name string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.users {
		if u.Name == name {
			return cloneUser(u), nil
		}
	}
	return User{}, ErrNotFound
}

// List implements Store.
func (m *MemStore) List(_ context.Context, provider string) ([]User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []User{}
	for _, u := range m.users {
		if provider == "" || u.Provider == provider {
			out = append(out, cloneUser(u))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Create implements Store.
func (m *MemStore) Create(_ context.Context, nu NewUser, reason, source string) (User, error) {
	nu, err := checkNew(nu)
	if err != nil {
		return User{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.users {
		if (u.Provider == nu.Provider && u.Subject == nu.Subject) || (nu.ExternalID != "" && u.Provider == nu.Provider && u.ExternalID == nu.ExternalID) ||
			(nu.UserName != "" && u.Provider == nu.Provider && u.UserName == nu.UserName) {
			return User{}, ErrExists
		}
	}
	m.next++
	now := m.now()
	u := &User{ID: m.next, Provider: nu.Provider, Subject: nu.Subject, Issuer: nu.Issuer, Name: Name(nu.Provider, nu.Subject), DisplayName: nu.DisplayName,
		Email: nu.Email, Status: nu.status(), Assurance: nu.Assurance, Public: nu.Public, ExternalID: nu.ExternalID, UserName: nu.UserName, Roles: nu.Roles, CreatedAt: now}
	m.users[u.ID] = u
	m.events = append(m.events, memEvent{Event{Provider: nu.Provider, Subject: nu.Subject, Kind: EventCreated, Reason: reason, Source: source}, now})
	return cloneUser(u), nil
}

// CreateCapped implements Store.
func (m *MemStore) CreateCapped(ctx context.Context, nu NewUser, reason, source string, maxHour, maxTotal int, now time.Time) (User, error) {
	m.capMu.Lock()
	defer m.capMu.Unlock()
	if n, _ := m.CountCreatedSince(ctx, nu.Provider, now.Add(-time.Hour)); n >= maxHour {
		return User{}, ErrCapHour
	}
	if n, _ := m.CountUsers(ctx, nu.Provider); n >= maxTotal {
		return User{}, ErrCapTotal
	}
	return m.Create(ctx, nu, reason, source)
}

// CreatePublic implements Store.
func (m *MemStore) CreatePublic(ctx context.Context, nu NewUser, reason, source string, maxHour, maxTotal, maxPublic int, now time.Time) (User, error) {
	m.capMu.Lock()
	defer m.capMu.Unlock()
	m.mu.Lock()
	public := 0
	for _, u := range m.users {
		if u.Public {
			public++
		}
	}
	m.mu.Unlock()
	if public >= maxPublic {
		return User{}, ErrCapPublic
	}
	if n, _ := m.CountCreatedSince(ctx, nu.Provider, now.Add(-time.Hour)); n >= maxHour {
		return User{}, ErrCapHour
	}
	if n, _ := m.CountUsers(ctx, nu.Provider); n >= maxTotal {
		return User{}, ErrCapTotal
	}
	nu.Public = true
	return m.Create(ctx, nu, reason, source)
}

// DisableCapped implements Store.
func (m *MemStore) DisableCapped(ctx context.Context, id int64, provider, reason, source string, max int, since, now time.Time) error {
	m.capMu.Lock()
	defer m.capMu.Unlock()
	if n, _ := m.CountEvents(ctx, provider, EventDisabled, reason, since); n >= max {
		return ErrCapDisable
	}
	u, err := m.ByID(ctx, id)
	if err != nil {
		return err
	}
	if err := m.Disable(ctx, id, now); err != nil {
		return err
	}
	return m.AppendEvent(ctx, Event{Provider: u.Provider, Subject: u.Subject, Kind: EventDisabled, Reason: reason, Source: source})
}

// DeleteIdlePublic implements Store.
func (m *MemStore) DeleteIdlePublic(_ context.Context, provider string, before time.Time) ([]User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []User{}
	for id, u := range m.users {
		last := u.LastLoginAt
		if last.IsZero() {
			last = u.CreatedAt
		}
		if u.Public && u.Provider == provider && last.Before(before) {
			out = append(out, User{Provider: u.Provider, Subject: u.Subject, Name: u.Name})
			delete(m.users, id)
		}
	}
	return out, nil
}

// SetRoles implements Store.
func (m *MemStore) SetRoles(_ context.Context, id int64, roles []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	r, err := checkRoles(roles, u.Public || u.Assurance == AssuranceOAuth)
	if err != nil {
		return err
	}
	u.Roles = r
	return nil
}

func (m *MemStore) set(id int64, f func(*User)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	f(u)
	return nil
}

// Disable implements Store.
func (m *MemStore) Disable(_ context.Context, id int64, _ time.Time) error {
	return m.set(id, func(u *User) { u.Status = StatusDisabled })
}

// Enable implements Store.
func (m *MemStore) Enable(_ context.Context, id int64) error {
	return m.set(id, func(u *User) { u.Status = StatusActive })
}

// checkIssuer refuses an issuer no login can carry.
func checkIssuer(issuer string) error {
	if issuer == "" || len(issuer) > MaxIssuer {
		return fmt.Errorf("%w: an issuer is 1 to %d bytes", ErrInvalid, MaxIssuer)
	}
	return nil
}

// RecordLogin implements Store.
func (m *MemStore) RecordLogin(_ context.Context, id int64, issuer string, at time.Time) error {
	if err := checkIssuer(issuer); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	if err := u.IssuerHolds(issuer); err != nil {
		return err
	}
	u.Issuer, u.LastLoginAt = issuer, at
	return nil
}

// within reports whether e is of the time from since to now. One stamped
// after now was written while the clock was ahead: it would count against
// every hour until that time comes.
func (m *MemStore) within(e memEvent, since time.Time) bool {
	return !e.at.Before(since) && !e.at.After(m.now())
}

// CountCreatedSince implements Store.
func (m *MemStore) CountCreatedSince(_ context.Context, provider string, since time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.events {
		if e.Provider == provider && e.Kind == EventCreated && m.within(e, since) {
			n++
		}
	}
	return n, nil
}

// CountUsers implements Store.
func (m *MemStore) CountUsers(_ context.Context, provider string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, u := range m.users {
		if u.Provider == provider {
			n++
		}
	}
	return n, nil
}

// ByID implements Store.
func (m *MemStore) ByID(_ context.Context, id int64) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return cloneUser(u), nil
}

// FindSCIM implements Store.
func (m *MemStore) FindSCIM(_ context.Context, provider, attr, value string) ([]User, error) {
	if attr != AttrUserName && attr != AttrExternalID {
		return nil, fmt.Errorf("%w: attribute %q", ErrInvalid, attr)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []User{}
	for _, u := range m.users {
		if u.Provider != provider {
			continue
		}
		if (attr == AttrUserName && u.UserName == value && value != "") || (attr == AttrExternalID && u.ExternalID == value && value != "") {
			out = append(out, cloneUser(u))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateProfile implements Store.
func (m *MemStore) UpdateProfile(_ context.Context, id int64, displayName, email, userName string) error {
	if len(displayName) > 255 || len(email) > 320 || len(userName) > 255 {
		return fmt.Errorf("%w: a field out of bounds", ErrInvalid)
	}
	if err := checkText(displayName, email, userName); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	for _, o := range m.users {
		if o.ID != id && o.Provider == u.Provider && userName != "" && o.UserName == userName {
			return ErrExists
		}
	}
	u.DisplayName, u.Email, u.UserName = displayName, email, userName
	return nil
}

// Adopt implements Store.
func (m *MemStore) Adopt(_ context.Context, id int64, externalID string) error {
	if externalID == "" || len(externalID) > 255 {
		return fmt.Errorf("%w: an externalId is 1 to 255 bytes", ErrInvalid)
	}
	if err := checkText(externalID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return ErrNotFound
	}
	if u.ExternalID == externalID {
		return nil
	}
	if u.ExternalID != "" {
		return ErrExists
	}
	for _, o := range m.users {
		if o.ID != id && o.Provider == u.Provider && o.ExternalID == externalID {
			return ErrExists
		}
	}
	u.ExternalID = externalID
	return nil
}

func (m *MemStore) state(provider string) *ProviderState {
	st, ok := m.states[provider]
	if !ok {
		st = &ProviderState{}
		m.states[provider] = st
	}
	return st
}

// ProviderState implements Store.
func (m *MemStore) ProviderState(_ context.Context, provider string) (ProviderState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := *m.state(provider)
	st.TokenSHA256 = slices.Clone(st.TokenSHA256)
	return st, nil
}

// SetSCIMToken implements Store.
func (m *MemStore) SetSCIMToken(_ context.Context, provider string, sum []byte, at time.Time) error {
	if len(sum) != 32 {
		return fmt.Errorf("%w: a token hash is 32 bytes", ErrInvalid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.state(provider)
	st.TokenSHA256, st.TokenSetAt = slices.Clone(sum), at
	return nil
}

// SetPaused implements Store.
func (m *MemStore) SetPaused(_ context.Context, provider string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state(provider).PausedAt = at
	return nil
}

// CountEvents implements Store.
func (m *MemStore) CountEvents(_ context.Context, provider, kind, reason string, since time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.events {
		if e.Provider == provider && e.Kind == kind && e.Reason == reason && m.within(e, since) {
			n++
		}
	}
	return n, nil
}

// Events are the events appended so far (tests).
func (m *MemStore) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Event, 0, len(m.events))
	for _, e := range m.events {
		out = append(out, e.Event)
	}
	return out
}

// AppendEvent implements Store.
func (m *MemStore) AppendEvent(_ context.Context, e Event) error {
	if err := checkEvent(e); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, memEvent{e, m.now()})
	return nil
}

func checkEvent(e Event) error {
	if !slices.Contains(eventKinds, e.Kind) || e.Provider == "" || len(e.Provider) > 32 || len(e.Reason) > 200 || len(e.Source) > 100 {
		return fmt.Errorf("%w: event %q", ErrInvalid, e.Kind)
	}
	return nil
}

// Cached serves a known user's last answer, at most an hour old, when the
// Well does not answer. Every write goes to the Well or fails.
type Cached struct {
	Store
	now func() time.Time
	ttl time.Duration

	mu sync.Mutex
	m  map[string]cachedUser
	// writes counts this process's changes to people. An answer the Well gave
	// before one of them may be older than it, and is not remembered.
	writes uint64
}

type cachedUser struct {
	u  User
	at time.Time
}

// CacheTTL is how long a lookup is remembered for when the Well is down.
const CacheTTL = time.Hour

// maxCached bounds the cache; the oldest entry goes past it.
const maxCached = 10000

// NewCached wraps a store.
func NewCached(s Store, now func() time.Time) *Cached {
	if now == nil {
		now = time.Now
	}
	return &Cached{Store: s, now: now, ttl: CacheTTL, m: map[string]cachedUser{}}
}

func (c *Cached) remember(u User, writes uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writes != writes {
		return
	}
	if len(c.m) >= maxCached {
		var oldest string
		var at time.Time
		for k, v := range c.m {
			if oldest == "" || v.at.Before(at) {
				oldest, at = k, v.at
			}
		}
		delete(c.m, oldest)
	}
	c.m[u.Name] = cachedUser{u, c.now()}
}

func (c *Cached) recall(name string) (User, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[name]
	if !ok || c.now().Sub(e.at) > c.ttl {
		return User{}, false
	}
	u := e.u
	u.Roles = slices.Clone(u.Roles)
	u.Keys = slices.Clone(u.Keys)
	u.FromCache = true
	return u, true
}

// before is the count of writes to ask the Well after.
func (c *Cached) before() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes
}

func (c *Cached) forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, name)
	c.writes++
}

func (c *Cached) answer(name string, writes uint64, u User, err error) (User, error) {
	switch {
	case err == nil:
		c.remember(u, writes)
		return u, nil
	case errors.Is(err, ErrNotFound):
		c.forget(name) // deleted, here or by another process
	case errors.Is(err, ErrWellDown):
		if cu, ok := c.recall(name); ok {
			return cu, nil
		}
	}
	return User{}, err
}

// Lookup implements Store, with the cache behind it.
func (c *Cached) Lookup(ctx context.Context, provider, subject string) (User, error) {
	writes := c.before()
	u, err := c.Store.Lookup(ctx, provider, subject)
	return c.answer(Name(provider, subject), writes, u, err)
}

// change applies f to the cached entry of user id, if there is one: the
// cache follows this process's own writes, so a person disabled here is
// never served as active from it when the Well stops answering (review
// F3). A write by another process (a host command) reaches the cache when
// the Well next answers, or when the entry ages out.
func (c *Cached) change(id int64, f func(*User)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes++
	for k, e := range c.m {
		if e.u.ID == id {
			f(&e.u)
			c.m[k] = e
		}
	}
}

// Disable implements Store, and marks the cached entry disabled.
func (c *Cached) Disable(ctx context.Context, id int64, at time.Time) error {
	if err := c.Store.Disable(ctx, id, at); err != nil {
		return err
	}
	c.change(id, func(u *User) { u.Status = StatusDisabled })
	return nil
}

// DisableCapped implements Store, and marks the cached entry disabled.
func (c *Cached) DisableCapped(ctx context.Context, id int64, provider, reason, source string, max int, since, now time.Time) error {
	if err := c.Store.DisableCapped(ctx, id, provider, reason, source, max, since, now); err != nil {
		return err
	}
	c.change(id, func(u *User) { u.Status = StatusDisabled })
	return nil
}

// RecordLogin implements Store, and gives the cached entry the issuer the
// Well now holds: a person bound here is held to that issuer from the
// cache too.
func (c *Cached) RecordLogin(ctx context.Context, id int64, issuer string, at time.Time) error {
	if err := c.Store.RecordLogin(ctx, id, issuer, at); err != nil {
		return err
	}
	c.change(id, func(u *User) { u.Issuer, u.LastLoginAt = issuer, at })
	return nil
}

// Enable implements Store, and marks the cached entry active.
func (c *Cached) Enable(ctx context.Context, id int64) error {
	if err := c.Store.Enable(ctx, id); err != nil {
		return err
	}
	c.change(id, func(u *User) { u.Status = StatusActive })
	return nil
}

// SetRoles implements Store, and updates the cached entry's roles.
func (c *Cached) SetRoles(ctx context.Context, id int64, roles []string) error {
	if err := c.Store.SetRoles(ctx, id, roles); err != nil {
		return err
	}
	r, err := checkRoles(roles, false)
	if err != nil {
		r = nil
	}
	c.change(id, func(u *User) { u.Roles = r })
	return nil
}

// ByName implements Store, with the cache behind it.
func (c *Cached) ByName(ctx context.Context, name string) (User, error) {
	writes := c.before()
	u, err := c.Store.ByName(ctx, name)
	return c.answer(name, writes, u, err)
}

// AddKey implements Store, and gives the cached entry the key: without it a
// person who has just enrolled one would be let in from the cache as somebody
// who has none.
func (c *Cached) AddKey(ctx context.Context, id int64, k Key) error {
	if err := c.Store.AddKey(ctx, id, k); err != nil {
		return err
	}
	if k.Added.IsZero() {
		k.Added = c.now()
	}
	c.change(id, func(u *User) { u.Keys = append(slices.Clone(u.Keys), k) })
	return nil
}

// DeleteIdlePublic implements Store, and forgets who was deleted.
func (c *Cached) DeleteIdlePublic(ctx context.Context, provider string, before time.Time) ([]User, error) {
	gone, err := c.Store.DeleteIdlePublic(ctx, provider, before)
	for _, u := range gone {
		c.forget(u.Name)
	}
	return gone, err
}

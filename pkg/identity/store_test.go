// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// S-FEDERATE Step 80: the store's contract, run against the memory store
// here and against the Well (build tag wellint, scripts/well/test-identity.sh).

func runStoreSuite(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	if _, err := s.Lookup(ctx, "acme", "nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("lookup of nobody: %v", err)
	}
	u, err := s.Create(ctx, NewUser{Provider: "acme", Subject: "00u1", DisplayName: "Jo", Email: "jo@example.org", Roles: []string{"operator", "viewer"}}, "admin-command", "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if u.ID == 0 || u.Name != "acme:00u1" || u.Status != StatusActive || u.Assurance != AssuranceOIDC || !slices.Equal(u.Roles, []string{"operator", "viewer"}) {
		t.Fatalf("created %+v", u)
	}
	got, err := s.Lookup(ctx, "acme", "00u1")
	if err != nil || got.ID != u.ID || got.DisplayName != "Jo" || !slices.Equal(got.Roles, []string{"operator", "viewer"}) {
		t.Fatalf("lookup %+v %v", got, err)
	}
	if byName, err := s.ByName(ctx, "acme:00u1"); err != nil || byName.ID != u.ID {
		t.Fatalf("by name %+v %v", byName, err)
	}
	if _, err := s.Create(ctx, NewUser{Provider: "acme", Subject: "00u1"}, "x", ""); !errors.Is(err, ErrExists) {
		t.Fatalf("a second (provider, subject): %v", err)
	}
	// The same subject at another provider is another person.
	other, err := s.Create(ctx, NewUser{Provider: "other", Subject: "00u1", Email: "jo@example.org"}, "x", "")
	if err != nil || other.ID == u.ID || len(other.Roles) != 0 {
		t.Fatalf("another provider's 00u1: %+v %v", other, err)
	}

	if err := s.SetRoles(ctx, u.ID, []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Lookup(ctx, "acme", "00u1"); !slices.Equal(got.Roles, []string{"admin"}) {
		t.Fatalf("roles after SetRoles: %v", got.Roles)
	}
	if err := s.SetRoles(ctx, u.ID, []string{"service"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the service role: %v", err)
	}
	if got, _ := s.Lookup(ctx, "acme", "00u1"); !slices.Equal(got.Roles, []string{"admin"}) {
		t.Fatalf("a refused SetRoles changed the roles: %v", got.Roles)
	}

	if err := s.Disable(ctx, u.ID, now); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Lookup(ctx, "acme", "00u1"); got.Status != StatusDisabled {
		t.Fatalf("status after Disable: %q", got.Status)
	}
	if err := s.Enable(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLogin(ctx, u.ID, "https://idp.example", now); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Lookup(ctx, "acme", "00u1"); got.Status != StatusActive || !got.LastLoginAt.Equal(now) {
		t.Fatalf("after Enable and RecordLogin: %+v", got)
	}

	// Public and OAuth-only users: observer at most.
	if _, err := s.Create(ctx, NewUser{Provider: "demo", Subject: "1", Public: true, Roles: []string{"operator"}}, "x", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a public operator: %v", err)
	}
	if _, err := s.Lookup(ctx, "demo", "1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused Create left a user behind: %v", err)
	}
	pub, err := s.Create(ctx, NewUser{Provider: "demo", Subject: "1", Public: true, Roles: []string{"observer"}}, "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetRoles(ctx, pub.ID, []string{"admin"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("admin for a public user: %v", err)
	}
	if _, err := s.Create(ctx, NewUser{Provider: "github", Subject: "99", Assurance: AssuranceOAuth, Roles: []string{"admin"}}, "x", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an OAuth-only admin: %v", err)
	}
	for _, bad := range []NewUser{{Provider: "Acme", Subject: "x"}, {Provider: "a:b", Subject: "x"}, {Provider: "acme", Subject: ""}, {Provider: "", Subject: "x"}} {
		if _, err := s.Create(ctx, bad, "x", ""); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}

	// Keys.
	k1 := Key{CredID: []byte("credential-id-0001"), COSEKey: make([]byte, 77), Alg: -7, Name: "k1"}
	if err := s.AddKey(ctx, u.ID, k1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Lookup(ctx, "acme", "00u1"); len(got.Keys) != 1 || got.Keys[0].Name != "k1" || got.Keys[0].Alg != -7 || string(got.Keys[0].CredID) != "credential-id-0001" {
		t.Fatalf("keys after AddKey: %+v", got.Keys)
	}
	if err := s.AddKey(ctx, other.ID, k1); !errors.Is(err, ErrExists) {
		t.Fatalf("another user's credential: %v", err)
	}
	if err := s.AddKey(ctx, u.ID, Key{CredID: []byte("credential-id-0002"), COSEKey: make([]byte, 77), Alg: -257, Name: "k2"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an RS256 key: %v", err)
	}
	for i := 2; i <= 8; i++ {
		k := Key{CredID: []byte("credential-id-000" + string(rune('0'+i))), COSEKey: make([]byte, 77), Alg: -8, Name: "k" + string(rune('0'+i))}
		if err := s.AddKey(ctx, u.ID, k); err != nil {
			t.Fatalf("key %d: %v", i, err)
		}
	}
	if err := s.AddKey(ctx, u.ID, Key{CredID: []byte("credential-id-0099"), COSEKey: make([]byte, 77), Alg: -8, Name: "k9"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a ninth key: %v", err)
	}

	// SCIM's view: by id, by externalId or userName, the profile, the
	// provider's state, the count of events by kind and reason.
	sc, err := s.Create(ctx, NewUser{Provider: "acme", Subject: "ext-9", ExternalID: "ext-9", UserName: "jo@acme.example", DisplayName: "Jo"}, "scim", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.ByID(ctx, sc.ID); err != nil || got.UserName != "jo@acme.example" || got.ExternalID != "ext-9" {
		t.Fatalf("ByID %+v %v", got, err)
	}
	if _, err := s.ByID(ctx, 999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ByID of nobody: %v", err)
	}
	for attr, v := range map[string]string{"userName": "jo@acme.example", "externalId": "ext-9"} {
		if l, err := s.FindSCIM(ctx, "acme", attr, v); err != nil || len(l) != 1 || l[0].ID != sc.ID {
			t.Fatalf("FindSCIM %s: %+v %v", attr, l, err)
		}
		if l, err := s.FindSCIM(ctx, "other", attr, v); err != nil || len(l) != 0 {
			t.Fatalf("FindSCIM %s at another provider: %+v %v", attr, l, err)
		}
	}
	if l, err := s.FindSCIM(ctx, "acme", "userName", "x' OR '1'='1"); err != nil || len(l) != 0 {
		t.Fatalf("FindSCIM with SQL in the value: %+v %v", l, err)
	}
	if _, err := s.FindSCIM(ctx, "acme", "emails", "x"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("FindSCIM on another attribute: %v", err)
	}
	if _, err := s.Create(ctx, NewUser{Provider: "acme", Subject: "ext-10", UserName: "jo@acme.example"}, "scim", ""); !errors.Is(err, ErrExists) {
		t.Fatalf("a userName twice at one provider: %v", err)
	}
	if err := s.UpdateProfile(ctx, sc.ID, "Jo D.", "jo@acme.example", "jo.d@acme.example"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ByID(ctx, sc.ID); got.DisplayName != "Jo D." || got.UserName != "jo.d@acme.example" || got.Email != "jo@acme.example" {
		t.Fatalf("after UpdateProfile %+v", got)
	}
	if st, err := s.ProviderState(ctx, "acme"); err != nil || st.TokenSHA256 != nil || !st.PausedAt.IsZero() {
		t.Fatalf("a fresh provider state: %+v %v", st, err)
	}
	h := make([]byte, 32)
	h[0] = 7
	if err := s.SetSCIMToken(ctx, "acme", h, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPaused(ctx, "acme", now); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.ProviderState(ctx, "acme"); st.TokenSHA256[0] != 7 || !st.PausedAt.Equal(now) {
		t.Fatalf("provider state %+v", st)
	}
	if err := s.SetPaused(ctx, "acme", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.ProviderState(ctx, "acme"); !st.PausedAt.IsZero() {
		t.Fatalf("resumed: %+v", st)
	}
	for i := 0; i < 3; i++ {
		_ = s.AppendEvent(ctx, Event{Provider: "acme", Subject: "ext-9", Kind: EventDisabled, Reason: "scim"})
	}
	_ = s.AppendEvent(ctx, Event{Provider: "acme", Subject: "ext-9", Kind: EventDisabled, Reason: "host command"})
	if n, err := s.CountEvents(ctx, "acme", EventDisabled, "scim", now.Add(-time.Hour)); err != nil || n != 3 {
		t.Fatalf("CountEvents = %d %v", n, err)
	}

	// Public accounts: the shared cap, and the idle sweep.
	pubA, err := s.CreatePublic(ctx, NewUser{Provider: "demo2", Subject: "p1", Roles: []string{"observer"}}, "public", "", 20, 500, 3, now)
	if err != nil || !pubA.Public {
		t.Fatalf("CreatePublic: %+v %v", pubA, err)
	}
	if _, err := s.CreatePublic(ctx, NewUser{Provider: "demo2", Subject: "p2", Roles: []string{"operator"}}, "public", "", 20, 500, 3, now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a public operator: %v", err)
	}
	if _, err := s.CreatePublic(ctx, NewUser{Provider: "demo3", Subject: "p3"}, "public", "", 20, 500, 3, now); err != nil {
		t.Fatal(err)
	}
	// demo (Subject 1) is public too: three public accounts, the cap of 3.
	if _, err := s.CreatePublic(ctx, NewUser{Provider: "demo3", Subject: "p4"}, "public", "", 20, 500, 3, now); !errors.Is(err, ErrCapPublic) {
		t.Fatalf("past the public cap: %v", err)
	}
	gone, err := s.DeleteIdlePublic(ctx, "demo2", now.Add(time.Hour))
	if err != nil || len(gone) != 1 || gone[0].Name != "demo2:p1" {
		t.Fatalf("DeleteIdlePublic: %+v %v", gone, err)
	}
	if _, err := s.Lookup(ctx, "demo2", "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}
	if gone, _ := s.DeleteIdlePublic(ctx, "acme", now.Add(time.Hour)); len(gone) != 0 {
		t.Fatalf("a non-public account deleted: %+v", gone)
	}
	if gone, _ := s.DeleteIdlePublic(ctx, "demo3", now.Add(-time.Hour)); len(gone) != 0 {
		t.Fatalf("a fresh public account deleted: %+v", gone)
	}

	// Counts.
	if n, err := s.CountUsers(ctx, "acme"); err != nil || n != 2 {
		t.Fatalf("CountUsers(acme) = %d %v", n, err)
	}
	if n, err := s.CountCreatedSince(ctx, "acme", now.Add(-time.Hour)); err != nil || n != 2 {
		t.Fatalf("CountCreatedSince(acme) = %d %v", n, err)
	}
	if n, err := s.CountCreatedSince(ctx, "acme", time.Now().Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("CountCreatedSince(future) = %d %v", n, err)
	}
	if err := s.AppendEvent(ctx, Event{Provider: "acme", Subject: "00u1", Kind: EventRefused, Reason: "disabled", Source: "192.0.2.9"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendEvent(ctx, Event{Provider: "acme", Subject: "00u1", Kind: "became_admin"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown event kind: %v", err)
	}
	if l, err := s.List(ctx, "acme"); err != nil || len(l) != 2 || l[0].Name != "acme:00u1" {
		t.Fatalf("List(acme) = %+v %v", l, err)
	}
	if l, err := s.List(ctx, ""); err != nil || len(l) != 5 {
		t.Fatalf("List() = %d users %v", len(l), err)
	}

	// A person made disabled is so from the start, counts as created and not
	// as a disable, and can be enabled as any other.
	off, err := s.CreateCapped(ctx, NewUser{Provider: "off", Subject: "left", Disabled: true}, "scim", "", 1, 10, now)
	if err != nil || off.Status != StatusDisabled {
		t.Fatalf("made disabled: %q %v", off.Status, err)
	}
	if n, err := s.CountEvents(ctx, "off", EventDisabled, "scim", now.Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("%d disables counted, %v; want none", n, err)
	}
	if _, err := s.CreateCapped(ctx, NewUser{Provider: "off", Subject: "more", Disabled: true}, "scim", "", 1, 10, now); !errors.Is(err, ErrCapHour) {
		t.Fatalf("a second one past the hour's new accounts: %v", err)
	}
	if err := s.Enable(ctx, off.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Lookup(ctx, "off", "left"); err != nil || got.Status != StatusActive {
		t.Fatalf("enabled: %q %v", got.Status, err)
	}

	// Adopt gives a person made at first login the externalId SCIM names
	// them by, once: never a second value, never another person's.
	// (Its own provider, so the counts below stay acme's.)
	held, err := s.Create(ctx, NewUser{Provider: "adopt", Subject: "ext-a", ExternalID: "ext-a"}, "scim", "")
	if err != nil {
		t.Fatal(err)
	}
	jit, err := s.Create(ctx, NewUser{Provider: "adopt", Subject: "sub-jit"}, "jit", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Adopt(ctx, jit.ID, held.ExternalID); !errors.Is(err, ErrExists) {
		t.Fatalf("adopting another person's externalId: %v", err)
	}
	if err := s.Adopt(ctx, jit.ID, "sub-jit"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ByID(ctx, jit.ID); got.ExternalID != "sub-jit" {
		t.Fatalf("after Adopt %+v", got)
	}
	if err := s.Adopt(ctx, jit.ID, "sub-jit"); err != nil {
		t.Fatalf("the same externalId again: %v", err)
	}
	if err := s.Adopt(ctx, jit.ID, "another"); !errors.Is(err, ErrExists) {
		t.Fatalf("a second externalId: %v", err)
	}
	if err := s.Adopt(ctx, jit.ID, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an empty externalId: %v", err)
	}
	if err := s.Adopt(ctx, 1<<40, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("adopting nobody: %v", err)
	}
}

func TestMemStore(t *testing.T) { runStoreSuite(t, NewMemStore(time.Now)) }

// runDisableRace: 20 disables at once against a cap of 5 disable exactly 5
// (review F10).
func runDisableRace(t *testing.T, s Store, provider string) {
	t.Helper()
	ctx := context.Background()
	ids := []int64{}
	for i := 0; i < 20; i++ {
		u, err := s.Create(ctx, NewUser{Provider: provider, Subject: fmt.Sprintf("d-%02d", i)}, "x", "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, u.ID)
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(ids))
	for _, id := range ids {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			errs <- s.DisableCapped(ctx, id, provider, "scim", "", 5, time.Now().Add(-time.Hour), time.Now())
		}(id)
	}
	wg.Wait()
	close(errs)
	ok, capped := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrCapDisable):
			capped++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if ok != 5 || capped != 15 {
		t.Fatalf("%d disabled, %d refused; want 5 and 15", ok, capped)
	}
}

func TestMemStoreDisableRace(t *testing.T) { runDisableRace(t, NewMemStore(time.Now), "drace") }

// runCapRace: 50 first logins at once against an hourly cap of 20 make
// exactly 20 accounts (S-FEDERATE Step 104).
func runCapRace(t *testing.T, s Store, provider string) {
	t.Helper()
	ctx := context.Background()
	var wg sync.WaitGroup
	results := make(chan error, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.CreateCapped(ctx, NewUser{Provider: provider, Subject: fmt.Sprintf("r-%02d", i)}, "jit", "", 20, 500, time.Now())
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	ok, capped := 0, 0
	for err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrCapHour):
			capped++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if ok != 20 || capped != 30 {
		t.Fatalf("%d created, %d refused at the cap; want 20 and 30", ok, capped)
	}
	if n, _ := s.CountUsers(ctx, provider); n != 20 {
		t.Fatalf("%d accounts", n)
	}
	// The total cap.
	if _, err := s.CreateCapped(ctx, NewUser{Provider: provider, Subject: "over"}, "jit", "", 100, 20, time.Now()); !errors.Is(err, ErrCapTotal) {
		t.Fatalf("past the total: %v", err)
	}
}

func TestMemStoreCapRace(t *testing.T) { runCapRace(t, NewMemStore(time.Now), "race") }

// downStore answers every call with ErrWellDown once Down is set.
type downStore struct {
	Store
	down bool
}

func (d *downStore) Lookup(ctx context.Context, p, s string) (User, error) {
	if d.down {
		return User{}, ErrWellDown
	}
	return d.Store.Lookup(ctx, p, s)
}

func (d *downStore) ByName(ctx context.Context, n string) (User, error) {
	if d.down {
		return User{}, ErrWellDown
	}
	return d.Store.ByName(ctx, n)
}

func (d *downStore) Create(ctx context.Context, u NewUser, reason, source string) (User, error) {
	if d.down {
		return User{}, ErrWellDown
	}
	return d.Store.Create(ctx, u, reason, source)
}

func (d *downStore) RecordLogin(ctx context.Context, id int64, issuer string, at time.Time) error {
	if d.down {
		return ErrWellDown
	}
	return d.Store.RecordLogin(ctx, id, issuer, at)
}

func TestCacheServesKnownUsersWhileTheWellIsDown(t *testing.T) {
	ctx := context.Background()
	clock := time.Now()
	now := func() time.Time { return clock }
	ds := &downStore{Store: NewMemStore(now)}
	c := NewCached(ds, now)
	u, err := c.Create(ctx, NewUser{Provider: "acme", Subject: "00u1", Roles: []string{"operator"}}, "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Lookup(ctx, "acme", "00u1"); err != nil {
		t.Fatal(err)
	}
	ds.down = true
	got, err := c.Lookup(ctx, "acme", "00u1")
	if err != nil || got.ID != u.ID || !got.FromCache {
		t.Fatalf("a known user with the Well down: %+v %v", got, err)
	}
	if _, err := c.Lookup(ctx, "acme", "unknown"); !errors.Is(err, ErrWellDown) {
		t.Fatalf("an unknown user with the Well down: %v", err)
	}
	if _, err := c.Create(ctx, NewUser{Provider: "acme", Subject: "new"}, "x", ""); !errors.Is(err, ErrWellDown) {
		t.Fatalf("a write with the Well down: %v", err)
	}
	if err := c.RecordLogin(ctx, u.ID, "https://idp.example", clock); !errors.Is(err, ErrWellDown) {
		t.Fatalf("a login recorded with the Well down: %v", err)
	}
	clock = clock.Add(61 * time.Minute)
	if _, err := c.Lookup(ctx, "acme", "00u1"); !errors.Is(err, ErrWellDown) {
		t.Fatalf("a lookup cached more than an hour ago: %v", err)
	}
	// Back up: a fresh answer replaces the cached one, and a user disabled
	// meanwhile is seen as disabled.
	ds.down = false
	if err := ds.Store.Disable(ctx, u.ID, clock); err != nil {
		t.Fatal(err)
	}
	got, err = c.Lookup(ctx, "acme", "00u1")
	if err != nil || got.Status != StatusDisabled || got.FromCache {
		t.Fatalf("after the Well is back: %+v %v", got, err)
	}
	// Not found is never cached as found.
	if _, err := c.Lookup(ctx, "acme", "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestSubjectHash(t *testing.T) {
	a, b := SubjectHash("acme", "00u1"), SubjectHash("other", "00u1")
	if len(a) != 32 || string(a) == string(b) {
		t.Fatal("the hash must name the provider too")
	}
}

// Review F3: a disable or a role change made through the cache is what the
// cache serves while the Well is down.
func TestCacheFollowsItsOwnWrites(t *testing.T) {
	ctx := context.Background()
	ds := &downStore{Store: NewMemStore(time.Now)}
	c := NewCached(ds, time.Now)
	u, _ := c.Create(ctx, NewUser{Provider: "acme", Subject: "w1", Roles: []string{"operator"}}, "x", "")
	if _, err := c.Lookup(ctx, "acme", "w1"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRoles(ctx, u.ID, []string{"viewer"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Disable(ctx, u.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	ds.down = true
	got, err := c.Lookup(ctx, "acme", "w1")
	if err != nil || got.Status != StatusDisabled || strings.Join(got.Roles, ",") != "viewer" || !got.FromCache {
		t.Fatalf("from the cache after a disable: %+v %v", got, err)
	}
}

// Review F6: an account belongs to the issuer that vouched for it, not to
// whoever holds its subject at the issuer a provider id names today. Run
// against the memory store here and against the Well (build tag wellint).
func runIssuerSuite(t *testing.T, s Store, p string) {
	t.Helper()
	ctx := context.Background()
	const a, b = "https://idp-a.example", "https://idp-b.example/realms/x"
	t0 := time.Now().UTC().Truncate(time.Second)
	same := func(what string, id int64, issuer string, last time.Time, roles ...string) {
		t.Helper()
		got, err := s.ByID(ctx, id)
		if err != nil || got.Issuer != issuer || !got.LastLoginAt.Equal(last) || !slices.Equal(got.Roles, roles) || got.Status != StatusActive {
			t.Fatalf("%s: %+v %v; want issuer %q, last login %v, roles %v", what, got, err, issuer, last, roles)
		}
	}

	// An account made at a first login keeps the issuer that vouched.
	u, err := s.Create(ctx, NewUser{Provider: p, Subject: "s1", Issuer: a, Roles: []string{"operator"}}, "jit", "")
	if err != nil || u.Issuer != a {
		t.Fatalf("created %+v %v", u, err)
	}
	for what, f := range map[string]func() (User, error){
		"Lookup": func() (User, error) { return s.Lookup(ctx, p, "s1") },
		"ByName": func() (User, error) { return s.ByName(ctx, Name(p, "s1")) },
		"ByID":   func() (User, error) { return s.ByID(ctx, u.ID) },
	} {
		if got, err := f(); err != nil || got.Issuer != a {
			t.Fatalf("%s: issuer %q %v", what, got.Issuer, err)
		}
	}
	if l, err := s.List(ctx, p); err != nil || len(l) != 1 || l[0].Issuer != a {
		t.Fatalf("List: %+v %v", l, err)
	}
	// The same issuer again: the login is recorded.
	if err := s.RecordLogin(ctx, u.ID, a, t0); err != nil {
		t.Fatal(err)
	}
	same("a second login from the same issuer", u.ID, a, t0, "operator")
	// Another issuer with the same subject: refused, and the row is as it was.
	if err := s.RecordLogin(ctx, u.ID, b, t0.Add(time.Hour)); !errors.Is(err, ErrIssuer) {
		t.Fatalf("a login from another issuer: %v", err)
	}
	same("after the refused login", u.ID, a, t0, "operator")

	// A row from before the column (no issuer) is bound by its next login,
	// and held to that issuer from then on.
	leg, err := s.Create(ctx, NewUser{Provider: p, Subject: "legacy", Roles: []string{"viewer"}}, "host command", "host")
	if err != nil || leg.Issuer != "" {
		t.Fatalf("a user without an issuer: %+v %v", leg, err)
	}
	if err := s.RecordLogin(ctx, leg.ID, a, t0); err != nil {
		t.Fatal(err)
	}
	same("a legacy row after its first login", leg.ID, a, t0, "viewer")
	if err := s.RecordLogin(ctx, leg.ID, b, t0.Add(time.Hour)); !errors.Is(err, ErrIssuer) {
		t.Fatalf("another issuer after the bind: %v", err)
	}
	same("a legacy row after the refused login", leg.ID, a, t0, "viewer")
	if err := s.RecordLogin(ctx, leg.ID, a, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	same("a legacy row's later login", leg.ID, a, t0.Add(2*time.Hour), "viewer")

	// A login always names its issuer; nobody is bound to "".
	un, err := s.Create(ctx, NewUser{Provider: p, Subject: "unbound"}, "host command", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLogin(ctx, un.ID, "", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a login without an issuer: %v", err)
	}
	if err := s.RecordLogin(ctx, un.ID, "https://"+strings.Repeat("x", MaxIssuer), t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an issuer past %d bytes: %v", MaxIssuer, err)
	}
	same("after two refused issuers", un.ID, "", time.Time{})
	if err := s.RecordLogin(ctx, 1<<40, a, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a login of nobody: %v", err)
	}
	if _, err := s.Create(ctx, NewUser{Provider: p, Subject: "long", Issuer: "https://" + strings.Repeat("x", MaxIssuer)}, "x", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a new user with an issuer past %d bytes: %v", MaxIssuer, err)
	}

	// The capped creations keep the issuer too.
	if c, err := s.CreateCapped(ctx, NewUser{Provider: p, Subject: "capped", Issuer: b}, "jit", "", 100, 100, time.Now()); err != nil || c.Issuer != b {
		t.Fatalf("CreateCapped: %+v %v", c, err)
	}
	if c, err := s.CreatePublic(ctx, NewUser{Provider: p, Subject: "pub", Issuer: b}, "public", "", 100, 100, 1000, time.Now()); err != nil || c.Issuer != b || !c.Public {
		t.Fatalf("CreatePublic: %+v %v", c, err)
	}
	// (Swept again, so the count of public accounts other checks cap is theirs.)
	if gone, err := s.DeleteIdlePublic(ctx, p, time.Now().Add(time.Hour)); err != nil || len(gone) != 1 {
		t.Fatalf("sweeping the public account: %+v %v", gone, err)
	}

	// Two issuers racing for an unbound row: one wins, every login from the
	// other is refused, and the row holds the winner.
	race, err := s.Create(ctx, NewUser{Provider: p, Subject: "race"}, "host command", "host")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	type res struct {
		issuer string
		err    error
	}
	out := make(chan res, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			iss := a
			if i%2 == 1 {
				iss = b
			}
			out <- res{iss, s.RecordLogin(ctx, race.ID, iss, t0)}
		}(i)
	}
	wg.Wait()
	close(out)
	won, _ := s.ByID(ctx, race.ID)
	if won.Issuer != a && won.Issuer != b {
		t.Fatalf("the raced row is bound to %q", won.Issuer)
	}
	for r := range out {
		switch {
		case r.issuer == won.Issuer && r.err != nil:
			t.Errorf("a login from the winning issuer: %v", r.err)
		case r.issuer != won.Issuer && !errors.Is(r.err, ErrIssuer):
			t.Errorf("a login from the losing issuer: %v", r.err)
		}
	}
}

func TestMemStoreIssuer(t *testing.T) { runIssuerSuite(t, NewMemStore(time.Now), "iss") }

func TestIssuerHolds(t *testing.T) {
	for _, c := range []struct {
		stored, presented string
		want              error
	}{
		{"https://a.example", "https://a.example", nil},
		{"", "https://a.example", nil}, // not bound yet: RecordLogin binds it
		{"https://a.example", "https://b.example", ErrIssuer},
		{"https://a.example", "https://a.example/", ErrIssuer}, // compared as they are, like the iss claim
		{"https://a.example", "", ErrIssuer},
		{"", "", ErrIssuer},
	} {
		if err := (User{Issuer: c.stored}).IssuerHolds(c.presented); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Errorf("stored %q, presented %q: %v, want %v", c.stored, c.presented, err, c.want)
		}
	}
}

// The cache keeps the issuer, and follows a bind made through it: a person
// served from the cache while the Well is down is held to their issuer.
func TestCacheKeepsTheIssuer(t *testing.T) {
	ctx := context.Background()
	ds := &downStore{Store: NewMemStore(time.Now)}
	c := NewCached(ds, time.Now)
	const a, b = "https://idp-a.example", "https://idp-b.example"
	u, _ := c.Create(ctx, NewUser{Provider: "acme", Subject: "legacy"}, "x", "")
	if got, err := c.Lookup(ctx, "acme", "legacy"); err != nil || got.Issuer != "" {
		t.Fatalf("%+v %v", got, err)
	}
	if err := c.RecordLogin(ctx, u.ID, a, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordLogin(ctx, u.ID, b, time.Now()); !errors.Is(err, ErrIssuer) {
		t.Fatalf("another issuer through the cache: %v", err)
	}
	ds.down = true
	got, err := c.Lookup(ctx, "acme", "legacy")
	if err != nil || !got.FromCache || got.Issuer != a {
		t.Fatalf("from the cache after the bind: %+v %v", got, err)
	}
	if err := got.IssuerHolds(b); !errors.Is(err, ErrIssuer) {
		t.Fatalf("another issuer against the cached person: %v", err)
	}
}

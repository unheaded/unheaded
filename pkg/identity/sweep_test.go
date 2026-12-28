// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package identity

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

// What was written while the clock was ahead is of no hour that has been: it
// counts against no cap, or nobody new gets in, and no disable from SCIM is
// done, until that time comes.
func TestSweep_CapsAfterAClockThatWasAhead(t *testing.T) {
	ctx := context.Background()
	right := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	now := right.AddDate(0, 0, 3)
	m := NewMemStore(func() time.Time { return now })
	made := func(s string) (User, error) {
		return m.CreateCapped(ctx, NewUser{Provider: "p", Subject: s}, "r", "", 1, 100, now)
	}
	public := func(s string) error {
		_, err := m.CreatePublic(ctx, NewUser{Provider: "q", Subject: s}, "r", "", 1, 100, 100, now)
		return err
	}
	disable := func(u User) error {
		return m.DisableCapped(ctx, u.ID, "p", "scim", "", 1, now.Add(-time.Hour), now)
	}
	a, err := made("a")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(public("a"), disable(a)); err != nil {
		t.Fatal(err)
	}
	now = right
	b, err := made("b")
	if err != nil {
		t.Fatalf("a new person: %v", err)
	}
	if err := public("b"); err != nil {
		t.Errorf("a new public person: %v", err)
	}
	if err := disable(b); err != nil {
		t.Errorf("a disable: %v", err)
	}
	// This hour's own still count.
	if _, err := made("c"); !errors.Is(err, ErrCapHour) {
		t.Errorf("past the hour's cap: %v", err)
	}
	if err := public("c"); !errors.Is(err, ErrCapHour) {
		t.Errorf("past the public hour's cap: %v", err)
	}
	if err := disable(b); !errors.Is(err, ErrCapDisable) {
		t.Errorf("past the cap of disables: %v", err)
	}
}

// Text PostgreSQL cannot hold is refused as what it is. As "the Well does not
// answer" the provider sends it again for ever.
func TestSweep_NUL(t *testing.T) {
	ctx := context.Background()
	m := NewMemStore(nil)
	u, err := m.Create(ctx, NewUser{Provider: "p", Subject: "a"}, "r", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, nu := range []NewUser{{Subject: "x\x00"}, {Subject: "x", DisplayName: "\x00"}, {Subject: "x", Email: "\x00"},
		{Subject: "x", ExternalID: "\x00"}, {Subject: "x", UserName: "\x00"}, {Subject: "x", Issuer: "\x00"}} {
		nu.Provider = "p"
		if _, err := m.Create(ctx, nu, "r", ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", nu, err)
		}
	}
	if err := m.UpdateProfile(ctx, u.ID, "a\x00", "", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("a profile: %v", err)
	}
	if err := m.Adopt(ctx, u.ID, "a\x00"); !errors.Is(err, ErrInvalid) {
		t.Errorf("an externalId taken on: %v", err)
	}
	if err := classify(&pq.Error{Code: "22021"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("the Well's own refusal: %v", err)
	}
}

// The cache follows what this process writes and what the Well answers: a
// person who is gone is not served from it, and one with a new key is served
// with that key.
func TestSweep_TheCacheForgetsAndLearns(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	mem := NewMemStore(clock)
	down := &downStore{Store: mem}
	c := NewCached(down, clock)
	for _, s := range []string{"gone", "idle", "key"} {
		if _, err := mem.Create(ctx, NewUser{Provider: "p", Subject: s, Public: s == "idle"}, "r", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Lookup(ctx, "p", s); err != nil {
			t.Fatal(err)
		}
	}
	// Deleted by another process, and the Well said so.
	mem.mu.Lock()
	for id, u := range mem.users {
		if u.Subject == "gone" {
			delete(mem.users, id)
		}
	}
	mem.mu.Unlock()
	if _, err := c.ByName(ctx, "p:gone"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if gone, err := c.DeleteIdlePublic(ctx, "p", now.Add(time.Second)); err != nil || len(gone) != 1 {
		t.Fatalf("%v %v", gone, err)
	}
	k := Key{CredID: make([]byte, 16), COSEKey: make([]byte, 32), Alg: -7, Name: "k"}
	u, err := c.Lookup(ctx, "p", "key")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AddKey(ctx, u.ID, k); err != nil {
		t.Fatal(err)
	}
	down.down = true
	for _, s := range []string{"gone", "idle"} {
		if u, err := c.Lookup(ctx, "p", s); !errors.Is(err, ErrWellDown) {
			t.Errorf("%s is served from the cache: %+v, %v", s, u, err)
		}
	}
	if u, err := c.Lookup(ctx, "p", "key"); err != nil || len(u.Keys) != 1 || u.Keys[0].Name != "k" || !u.Keys[0].Added.Equal(now) {
		t.Errorf("a person with a new key: %+v, %v", u, err)
	}
}

// slowStore answers a Lookup with what it read before during ran.
type slowStore struct {
	*downStore
	during func()
}

func (s *slowStore) Lookup(ctx context.Context, p, sub string) (User, error) {
	u, err := s.downStore.Lookup(ctx, p, sub)
	if f := s.during; f != nil {
		s.during = nil
		f()
	}
	return u, err
}

// A lookup that began before a disable and ends after it does not bring the
// person back to the cache as active.
func TestSweep_AnOldAnswerIsNotRemembered(t *testing.T) {
	ctx := context.Background()
	mem := NewMemStore(nil)
	s := &slowStore{downStore: &downStore{Store: mem}}
	c := NewCached(s, nil)
	u, err := mem.Create(ctx, NewUser{Provider: "p", Subject: "a"}, "r", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, known := range []bool{false, true} {
		if err := mem.Enable(ctx, u.ID); err != nil {
			t.Fatal(err)
		}
		if known {
			if _, err := c.Lookup(ctx, "p", "a"); err != nil {
				t.Fatal(err)
			}
		}
		s.during = func() {
			if err := c.Disable(ctx, u.ID, time.Now()); err != nil {
				t.Error(err)
			}
		}
		if _, err := c.Lookup(ctx, "p", "a"); err != nil {
			t.Fatal(err)
		}
		s.down = true
		if got, err := c.Lookup(ctx, "p", "a"); err == nil && got.Status != StatusDisabled {
			t.Errorf("known before %v: %s from the cache after a disable", known, got.Status)
		}
		s.down = false
	}
}

// Who is disabled and enabled here is that in the cache too, by whichever
// way it was done; a disable the cap refused changes nothing.
func TestSweep_TheCacheFollowsDisableAndEnable(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	down := &downStore{Store: NewMemStore(func() time.Time { return now })}
	c := NewCached(down, func() time.Time { return now })
	u, err := c.Create(ctx, NewUser{Provider: "p", Subject: "a"}, "r", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Lookup(ctx, "p", "a"); err != nil {
		t.Fatal(err)
	}
	cached := func(want string) {
		t.Helper()
		down.down = true
		defer func() { down.down = false }()
		if got, err := c.Lookup(ctx, "p", "a"); err != nil || got.Status != want || !got.FromCache {
			t.Errorf("from the cache: %+v, %v; want %s", got, err, want)
		}
	}
	if err := c.DisableCapped(ctx, u.ID, "p", "scim", "", 0, now.Add(-time.Hour), now); !errors.Is(err, ErrCapDisable) {
		t.Fatal(err)
	}
	cached(StatusActive)
	if err := c.DisableCapped(ctx, u.ID, "p", "scim", "", 1, now.Add(-time.Hour), now); err != nil {
		t.Fatal(err)
	}
	cached(StatusDisabled)
	if err := c.Enable(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	cached(StatusActive)
}

// A deletion the Well told of while an older answer was on its way: the
// answer is not remembered. And a full cache lets the oldest go, no other.
func TestSweep_TheCacheIsBounded(t *testing.T) {
	now := time.Now()
	c := NewCached(NewMemStore(clockAt(&now)), clockAt(&now))
	writes := c.before()
	c.forget("p:x")
	c.remember(User{Name: "p:x"}, writes)
	if _, ok := c.recall("p:x"); ok {
		t.Error("an answer older than the deletion was remembered")
	}
	for i := range maxCached + 1 {
		now = now.Add(time.Millisecond)
		c.remember(User{Name: "p:" + strconv.Itoa(i)}, c.before())
	}
	_, first := c.recall("p:0")
	_, second := c.recall("p:1")
	if len(c.m) != maxCached || first || !second {
		t.Errorf("%d kept; the oldest kept: %v, the next: %v", len(c.m), first, second)
	}
}

func clockAt(t *time.Time) func() time.Time { return func() time.Time { return *t } }

// The memory store refuses what the Well's checks refuse.
func TestSweep_WhatIsRefused(t *testing.T) {
	ctx := t.Context()
	m := NewMemStore(nil)
	good := Key{CredID: make([]byte, 16), COSEKey: make([]byte, 32), Alg: -7, Name: strings.Repeat("n", 64)}
	u, err := m.Create(ctx, NewUser{Provider: "p", Subject: "a", Roles: []string{"viewer", "observer", "viewer"}}, "r", "")
	if err != nil || strings.Join(u.Roles, ",") != "observer,viewer" {
		t.Fatalf("%+v %v", u, err)
	}
	if err := m.AddKey(ctx, u.ID, good); err != nil {
		t.Fatal(err)
	}
	same := good
	same.CredID = append(make([]byte, 16), 1)
	if err := m.AddKey(ctx, u.ID, same); !errors.Is(err, ErrExists) {
		t.Errorf("two keys of one name: %v", err)
	}
	for name, f := range map[string]func(*Key){
		"a short id": func(k *Key) { k.CredID = make([]byte, 15) }, "a long id": func(k *Key) { k.CredID = make([]byte, 1024) },
		"a short key": func(k *Key) { k.COSEKey = make([]byte, 31) }, "a long key": func(k *Key) { k.COSEKey = make([]byte, 1025) },
		"no name": func(k *Key) { k.Name = "" }, "a long name": func(k *Key) { k.Name += "n" },
	} {
		k := good
		f(&k)
		if err := checkKey(k); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := m.Create(ctx, NewUser{Provider: "p", Subject: "b", Assurance: "saml"}, "r", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown assurance: %v", err)
	}
	for _, n := range []int{0, 31, 33} {
		if err := m.SetSCIMToken(ctx, "p", make([]byte, n), time.Now()); !errors.Is(err, ErrInvalid) {
			t.Errorf("a token hash of %d bytes: %v", n, err)
		}
	}
}

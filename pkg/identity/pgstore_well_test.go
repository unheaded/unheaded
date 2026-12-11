// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

// The Well store against a real PostgreSQL holding schema identity, as
// identity_svc on unheaded_config (WELL_TEST_IDENTITY_DSN;
// scripts/well/test-identity.sh). Never pointed at the live Well.

package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func wellStore(t *testing.T) (*WellStore, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("WELL_TEST_IDENTITY_DSN")
	if dsn == "" {
		t.Skip("WELL_TEST_IDENTITY_DSN unset (run scripts/well/test-identity.sh)")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// identity_svc may open 8 connections; the issuer's pool is 2.
	db.SetMaxOpenConns(2)
	// The SQL part of the script left rows behind; the suite counts its own,
	// so it works under providers of its own.
	return NewWellStore(db), db
}

func TestWellStoreSuite(t *testing.T) {
	s, _ := wellStore(t)
	runStoreSuite(t, prefixed{s, "w"})
}

func TestWellCapRace(t *testing.T) {
	s, _ := wellStore(t)
	for i := 0; i < 3; i++ { // -count=3 in one run: three providers
		runCapRace(t, s, fmt.Sprintf("wrace%d", i))
	}
}

func TestWellDisableRace(t *testing.T) {
	s, _ := wellStore(t)
	runDisableRace(t, s, "wdrace")
}

func TestWellDownIsErrWellDown(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://identity_svc:x@127.0.0.1:1/unheaded_config?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := NewWellStore(db)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.Lookup(ctx, "acme", "x"); !errors.Is(err, ErrWellDown) {
		t.Fatalf("a Well that does not answer: %v", err)
	}
	if _, err := s.Create(ctx, NewUser{Provider: "acme", Subject: "x"}, "x", ""); !errors.Is(err, ErrWellDown) {
		t.Fatalf("a write: %v", err)
	}
}

// prefixed runs the suite under providers no other check uses: "acme"
// becomes "wacme" and so on.
type prefixed struct {
	Store
	p string
}

func (s prefixed) Lookup(ctx context.Context, provider, subject string) (User, error) {
	return s.Store.Lookup(ctx, s.p+provider, subject)
}
func (s prefixed) ByName(ctx context.Context, name string) (User, error) {
	return s.Store.ByName(ctx, s.p+name)
}
func (s prefixed) List(ctx context.Context, provider string) ([]User, error) {
	all, err := s.Store.List(ctx, "")
	if err != nil {
		return nil, err
	}
	out := []User{}
	for _, u := range all {
		if len(u.Provider) > len(s.p) && u.Provider[:len(s.p)] == s.p && (provider == "" || u.Provider == s.p+provider) {
			u.Name = u.Name[len(s.p):]
			out = append(out, u)
		}
	}
	return out, nil
}
func (s prefixed) Create(ctx context.Context, u NewUser, reason, source string) (User, error) {
	if u.Provider != "" && u.Provider[0] >= 'a' && u.Provider[0] <= 'z' {
		u.Provider = s.p + u.Provider
	}
	got, err := s.Store.Create(ctx, u, reason, source)
	if err == nil {
		got.Name = got.Name[len(s.p):]
	}
	return got, err
}
func (s prefixed) CreateCapped(ctx context.Context, u NewUser, reason, source string, maxHour, maxTotal int, now time.Time) (User, error) {
	u.Provider = s.p + u.Provider
	return s.Store.CreateCapped(ctx, u, reason, source, maxHour, maxTotal, now)
}
func (s prefixed) FindSCIM(ctx context.Context, provider, attr, value string) ([]User, error) {
	return s.Store.FindSCIM(ctx, s.p+provider, attr, value)
}
func (s prefixed) ProviderState(ctx context.Context, provider string) (ProviderState, error) {
	return s.Store.ProviderState(ctx, s.p+provider)
}
func (s prefixed) SetSCIMToken(ctx context.Context, provider string, sum []byte, at time.Time) error {
	return s.Store.SetSCIMToken(ctx, s.p+provider, sum, at)
}
func (s prefixed) SetPaused(ctx context.Context, provider string, at time.Time) error {
	return s.Store.SetPaused(ctx, s.p+provider, at)
}
func (s prefixed) CountEvents(ctx context.Context, provider, kind, reason string, since time.Time) (int, error) {
	return s.Store.CountEvents(ctx, s.p+provider, kind, reason, since)
}
func (s prefixed) CreatePublic(ctx context.Context, u NewUser, reason, source string, maxHour, maxTotal, maxPublic int, now time.Time) (User, error) {
	u.Provider = s.p + u.Provider
	got, err := s.Store.CreatePublic(ctx, u, reason, source, maxHour, maxTotal, maxPublic, now)
	if err == nil {
		got.Name = got.Name[len(s.p):]
	}
	return got, err
}
func (s prefixed) DeleteIdlePublic(ctx context.Context, provider string, before time.Time) ([]User, error) {
	l, err := s.Store.DeleteIdlePublic(ctx, s.p+provider, before)
	for i := range l {
		l[i].Name = l[i].Name[len(s.p):]
	}
	return l, err
}
func (s prefixed) DisableCapped(ctx context.Context, id int64, provider, reason, source string, max int, since, now time.Time) error {
	return s.Store.DisableCapped(ctx, id, s.p+provider, reason, source, max, since, now)
}
func (s prefixed) CountCreatedSince(ctx context.Context, provider string, since time.Time) (int, error) {
	return s.Store.CountCreatedSince(ctx, s.p+provider, since)
}
func (s prefixed) CountUsers(ctx context.Context, provider string) (int, error) {
	return s.Store.CountUsers(ctx, s.p+provider)
}
func (s prefixed) AppendEvent(ctx context.Context, e Event) error {
	e.Provider = s.p + e.Provider
	return s.Store.AppendEvent(ctx, e)
}

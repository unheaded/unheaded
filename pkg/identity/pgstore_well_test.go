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

// Review F6 against the Well: the issuer is stored at a first login, the
// same issuer logs in again, another issuer is refused and the row is as it
// was, an unbound row is bound by its first login, and two issuers racing
// for an unbound row cannot both have it (migration 073).
func TestWellIssuer(t *testing.T) {
	s, _ := wellStore(t)
	runIssuerSuite(t, s, "f6-issuer") // not under "w": the suite above counts those
}

// A row written the way the issuer wrote it before migration 073 (no
// issuer column named) is NULL there, reads as unbound, and is bound by
// the next login in the UPDATE that records that login.
func TestWellIssuerLegacyRow(t *testing.T) {
	s, db := wellStore(t)
	ctx := context.Background()
	var id int64
	if err := db.QueryRowContext(ctx, `INSERT INTO identity.users (provider, subject, name) VALUES ('f6-legacy', '00u-old', 'f6-legacy:00u-old') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var null bool
	if err := db.QueryRowContext(ctx, `SELECT issuer IS NULL FROM identity.users WHERE id = $1`, id).Scan(&null); err != nil || !null {
		t.Fatalf("a row from before 073: issuer IS NULL = %v %v", null, err)
	}
	if u, err := s.Lookup(ctx, "f6-legacy", "00u-old"); err != nil || u.Issuer != "" || !u.LastLoginAt.IsZero() {
		t.Fatalf("read as unbound: %+v %v", u, err)
	}
	const a, b = "https://idp-a.example", "https://idp-b.example"
	at := time.Now().UTC().Truncate(time.Second)
	if err := s.RecordLogin(ctx, id, a, at); err != nil {
		t.Fatal(err)
	}
	var stored string
	var last time.Time
	if err := db.QueryRowContext(ctx, `SELECT issuer, last_login_at FROM identity.users WHERE id = $1`, id).Scan(&stored, &last); err != nil || stored != a || !last.Equal(at) {
		t.Fatalf("after the first login: issuer %q, last login %v, %v", stored, last, err)
	}
	if err := s.RecordLogin(ctx, id, b, at.Add(time.Hour)); !errors.Is(err, ErrIssuer) {
		t.Fatalf("another issuer: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT issuer, last_login_at FROM identity.users WHERE id = $1`, id).Scan(&stored, &last); err != nil || stored != a || !last.Equal(at) {
		t.Fatalf("after the refused login: issuer %q, last login %v, %v", stored, last, err)
	}
	// The column's CHECK: never an empty issuer, whoever writes it.
	if _, err := db.ExecContext(ctx, `UPDATE identity.users SET issuer = '' WHERE id = $1`, id); err == nil {
		t.Fatal("an empty issuer was stored")
	}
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

// An event of a time to come was written while the Well's clock was ahead. It
// counts against no hour; one of this hour does.
func TestWellCapsAfterAClockThatWasAhead(t *testing.T) {
	s, db := wellStore(t)
	ctx := context.Background()
	const p = "ahead" // not under "w": the suite above counts those
	stamp := func(kind string, at time.Duration) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO identity.events (provider, subject_sha256, kind, reason, source, at) VALUES ($1, $2, $3, 'scim', '', clock_timestamp() + $4 * interval '1 second')`,
			p, SubjectHash(p, "x"), kind, at.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	stamp(EventCreated, 48*time.Hour)
	stamp(EventDisabled, 48*time.Hour)
	now := time.Now()
	u, err := s.CreateCapped(ctx, NewUser{Provider: p, Subject: "a"}, "scim", "", 1, 100, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DisableCapped(ctx, u.ID, p, "scim", "", 1, now.Add(-time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountCreatedSince(ctx, p, now.Add(-time.Hour)); n != 1 || err != nil {
		t.Errorf("created: %d %v", n, err)
	}
	if n, err := s.CountEvents(ctx, p, EventDisabled, "scim", now.Add(-time.Hour)); n != 1 || err != nil {
		t.Errorf("disabled: %d %v", n, err)
	}
	if _, err := s.CreatePublic(ctx, NewUser{Provider: p, Subject: "b"}, "scim", "", 1, 100, 100000, now); !errors.Is(err, ErrCapHour) {
		t.Errorf("past the hour's cap: %v", err)
	}
	if _, err := s.Create(ctx, NewUser{Provider: p, Subject: "c", DisplayName: "\x00"}, "scim", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("a NUL: %v", err)
	}
	if err := s.UpdateProfile(ctx, u.ID, "\x00", "", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("a NUL in a profile: %v", err)
	}
}

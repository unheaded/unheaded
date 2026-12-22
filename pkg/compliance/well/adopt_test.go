// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package well

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"testing"
	"time"
)

func TestDifferingFields(t *testing.T) {
	for _, c := range []struct {
		name       string
		have, want string
		fields     []string
	}{
		{"the same, keys in another order", `{"a":1,"b":{"x":1,"y":2}}`, `{"b":{"y":2,"x":1},"a":1}`, nil},
		{"one value", `{"a":1,"b":2}`, `{"a":1,"b":3}`, []string{"b"}},
		{"a nested value", `{"accepted":{"until":"2026-12-30"}}`, `{"accepted":{"until":"2027-03-22"}}`, []string{"accepted"}},
		{"only The Well has it", `{"a":1,"plan":"x"}`, `{"a":1}`, []string{"plan"}},
		{"only the register has it", `{"a":1}`, `{"a":1,"accepted":{}}`, []string{"accepted"}},
		{"several, sorted", `{"z":1,"a":1,"m":1}`, `{"z":2,"a":2,"m":1}`, []string{"a", "z"}},
	} {
		got, err := differingFields([]byte(c.have), []byte(c.want))
		if err != nil || !slices.Equal(got, c.fields) {
			t.Errorf("%s: %v %v, want %v", c.name, got, err, c.fields)
		}
	}
	for _, bad := range [][2]string{{`[1]`, `{}`}, {`{}`, `nope`}} {
		if _, err := differingFields([]byte(bad[0]), []byte(bad[1])); err == nil {
			t.Errorf("%v: no error for an entry that is not a JSON object", bad)
		}
	}
}

// AdoptFindings asks who and why before it opens the register or the
// database: a nil connection is never reached.
func TestAdoptFindingsNeedsWhoAndWhy(t *testing.T) {
	for _, c := range [][2]string{{"", "renewed"}, {"test", ""}, {"test", "   "}, {"te\x00st", "renewed"}} {
		if _, err := AdoptFindings(context.Background(), repo, nil, c[0], c[1], nil, true); !errors.Is(err, ErrInvalidChange) {
			t.Errorf("actor %q reason %q: %v, want ErrInvalidChange", c[0], c[1], err)
		}
	}
}

// Integration against the throwaway ops database (the DSN of
// scripts/well/test-compliance-schema.sh --go). It writes findings only, and
// seeds them itself: the config database stays as the other tests expect it.
func TestIntegrationAdoptFindings(t *testing.T) {
	odsn := os.Getenv("WELL_TEST_OPS_DSN")
	if odsn == "" {
		t.Skip("WELL_TEST_OPS_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ops, err := sql.Open("postgres", odsn)
	if err != nil {
		t.Fatal(err)
	}
	defer ops.Close()
	cat, reg, err := loadRegister(repo)
	if err != nil {
		t.Fatal(err)
	}
	store := NewOpsStore(ops)
	for _, e := range reg.Entries {
		if err := store.UpsertFinding(ctx, cat, e, "test", "seeded for the test"); err != nil {
			t.Fatal(err)
		}
	}
	clean, err := AdoptFindings(ctx, repo, ops, "test", "nothing to do", nil, true)
	if err != nil || len(clean.Changed) != 0 || len(clean.Absent) != 0 || clean.Same == 0 {
		t.Fatalf("after levelling: %+v %v", clean, err)
	}

	// Two rows fall behind the register, as after an edit of the YAML: one
	// loses its acceptance dates, the other gets another plan.
	const k1, k2 = "host-sshd:east:passwordauthentication=no", "FND-001"
	stale := func(key, patch string) {
		t.Helper()
		res, err := ops.ExecContext(ctx, `UPDATE compliance_findings SET entry = entry || $2::jsonb, updated_by = 'test', change_reason = 'fall behind' WHERE key = $1`, key, patch)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("%s: %d rows", key, n)
		}
	}
	stale(k1, `{"accepted":{"reason":"old","compensating":"old","accepted_on":"2026-10-01","until":"2026-12-30"}}`)
	if _, err := ops.ExecContext(ctx, `UPDATE compliance_findings SET accepted_until = '2026-12-30', updated_by = 'test', change_reason = 'fall behind' WHERE key = $1`, k1); err != nil {
		t.Fatal(err)
	}
	stale(k2, `{"title":"an older title"}`)
	entry := func(key string) string {
		t.Helper()
		var e string
		if err := ops.QueryRowContext(ctx, `SELECT entry::text FROM compliance_findings WHERE key = $1`, key).Scan(&e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	before1, before2 := entry(k1), entry(k2)

	// Dry: both named with their fields, nothing written.
	dry, err := AdoptFindings(ctx, repo, ops, "test", "acceptances renewed", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Changed) != 2 {
		t.Fatalf("dry run: %+v, want the two stale rows", dry.Changed)
	}
	for _, c := range dry.Changed {
		switch c.Key {
		case k1:
			if !slices.Equal(c.Fields, []string{"accepted"}) {
				t.Errorf("%s fields %v", k1, c.Fields)
			}
		case k2:
			if !slices.Equal(c.Fields, []string{"title"}) {
				t.Errorf("%s fields %v", k2, c.Fields)
			}
		default:
			t.Errorf("unexpected %s", c.Key)
		}
	}
	if entry(k1) != before1 || entry(k2) != before2 {
		t.Fatal("the dry run wrote")
	}

	// A key the register does not hold: refused before any write.
	if _, err := AdoptFindings(ctx, repo, ops, "test", "acceptances renewed", []string{k1, "FND-99999"}, false); !errors.Is(err, ErrInvalidChange) {
		t.Fatalf("unknown key: %v", err)
	}
	if entry(k1) != before1 {
		t.Fatal("a refused call wrote")
	}

	// One key: only that row, with who and why on it.
	one, err := AdoptFindings(ctx, repo, ops, "stevie", "acceptances renewed 2026-12-22", []string{k1}, false)
	if err != nil || len(one.Changed) != 1 || one.Changed[0].Key != k1 {
		t.Fatalf("one key: %+v %v", one, err)
	}
	var until, by, why string
	if err := ops.QueryRowContext(ctx, `SELECT accepted_until::text, updated_by, change_reason FROM compliance_findings WHERE key = $1`, k1).Scan(&until, &by, &why); err != nil {
		t.Fatal(err)
	}
	if until == "2026-12-30" || by != "stevie" || why != "acceptances renewed 2026-12-22" {
		t.Errorf("row after adopt: until %s by %q why %q", until, by, why)
	}
	if entry(k2) != before2 {
		t.Error("a row that was not named was written")
	}

	// Every row that differs, then nothing left to do.
	rest, err := AdoptFindings(ctx, repo, ops, "test", "the rest", nil, false)
	if err != nil || len(rest.Changed) != 1 || rest.Changed[0].Key != k2 {
		t.Fatalf("the rest: %+v %v", rest, err)
	}
	again, err := AdoptFindings(ctx, repo, ops, "test", "again", nil, false)
	if err != nil || len(again.Changed) != 0 {
		t.Fatalf("second run: %+v %v", again, err)
	}

	// A row The Well does not have is named, never created.
	if err := store.ResolveFinding(ctx, k2, "test", "removed for the test"); err != nil {
		t.Fatal(err)
	}
	gone, err := AdoptFindings(ctx, repo, ops, "test", "absent", nil, false)
	if err != nil || !slices.Contains(gone.Absent, k2) || len(gone.Changed) != 0 {
		t.Fatalf("absent: %+v %v", gone, err)
	}
	var n int
	if err := ops.QueryRowContext(ctx, `SELECT count(*) FROM compliance_findings WHERE key = $1`, k2).Scan(&n); err != nil || n != 0 {
		t.Errorf("an absent row was created: %d %v", n, err)
	}
}

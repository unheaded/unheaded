// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/database/migrate"
)

// The runner connects as the superuser: an sslmode that could fall back to
// plaintext is refused before any connection (port 1: nothing listens, so
// an attempt would fail differently).
func TestRun_RefusesWeakSSLMode(t *testing.T) {
	for _, mode := range []string{"prefer", "allow", ""} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("WELL_HOST", "127.0.0.1")
			t.Setenv("WELL_PORT", "1")
			t.Setenv("WELL_SSLMODE", mode)
			t.Setenv("WELL_MIGRATE_PASSWORD", "x")
			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"-dir", "../../db/migrations", "status"}, &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), "sslmode") {
				t.Fatalf("exit %d, stderr %q: want 1 and an sslmode refusal", code, errb.String())
			}
		})
	}
}

// M12: the CA path reaches the check. A named file that is missing stops the
// run before any connection, and the message names that file.
func TestRun_RefusesMissingCA(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone.crt")
	t.Setenv("WELL_HOST", "127.0.0.1")
	t.Setenv("WELL_PORT", "1")
	t.Setenv("WELL_SSLMODE", "verify-full")
	t.Setenv("WELL_SSLROOTCERT", gone)
	t.Setenv("WELL_MIGRATE_PASSWORD", "x")
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"-dir", "../../db/migrations", "status"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), gone) {
		t.Fatalf("exit %d, stderr %q: want 1 and a refusal naming %s", code, errb.String(), gone)
	}
}

// apply takes -through FILE (a batch that stops at one file: two plans'
// migrations in one tree); status does not. Neither reaches a connection
// here: no password is set, so a parsed command line ends at that refusal.
func TestRun_ApplyTakesThrough(t *testing.T) {
	t.Setenv("WELL_MIGRATE_PASSWORD", "")
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"-dir", "../../db/migrations", "apply", "-through", "050_app_timeline_milestones.sql", "-yes"}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "WELL_MIGRATE_PASSWORD is not set") {
		t.Fatalf("apply -through: exit %d, stderr %q: want the flag parsed and the password refusal", code, errb.String())
	}
	errb.Reset()
	if code := run(context.Background(), []string{"-dir", "../../db/migrations", "status", "-through", "050_app_timeline_milestones.sql"}, &out, &errb); code != 2 {
		t.Fatalf("status -through: exit %d, want 2 (usage)", code)
	}
}

// What the command line decides before any connection. No password is set, so
// a line that got past its checks would end at that refusal with 1.
func TestRun_CommandLine(t *testing.T) {
	t.Setenv("WELL_MIGRATE_PASSWORD", "")
	const dir = "../../db/migrations"
	for _, tc := range []struct {
		args     []string
		code     int
		out, err string
	}{
		{[]string{"--version"}, 0, "well-migrate (unheaded)", ""},
		{[]string{"--help"}, 0, "Usage", ""},
		{nil, 2, "", "usage:"},
		{[]string{"-dir", dir, "check"}, 0, "every numbered file routed or skipped", ""},
		{[]string{"-dir", dir, "check", "extra"}, 2, "", "usage:"},
		{[]string{"-dir", dir, "aply"}, 2, "", "usage:"},
		{[]string{"-dir", dir, "status", "-nope"}, 2, "", "usage:"},
		{[]string{"-dir", t.TempDir(), "check"}, 1, "", "well-migrate:"},
		{[]string{"-dir", dir, "baseline"}, 2, "", "it needs -through FILE and -yes"},
		{[]string{"-dir", dir, "baseline", "-yes"}, 2, "", "it needs -through FILE and -yes"},
		{[]string{"-dir", dir, "baseline", "-through", "050_app_timeline_milestones.sql"}, 2, "", "it needs -through FILE and -yes"},
		{[]string{"-dir", dir, "baseline", "-through", "050_app_timeline_milestones.sql", "-yes"}, 1, "", "WELL_MIGRATE_PASSWORD is not set"},
	} {
		var out, errb bytes.Buffer
		code := run(context.Background(), tc.args, &out, &errb)
		if code != tc.code || !strings.Contains(out.String(), tc.out) || !strings.Contains(errb.String(), tc.err) {
			t.Errorf("%q: exit %d, stdout %.200q, stderr %.200q; want %d, %q, %q", tc.args, code, out.String(), errb.String(), tc.code, tc.out, tc.err)
		}
	}
}

func TestPrintPlan(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var b bytes.Buffer
	printPlan(&b, migrate.Plan{
		Steps: []migrate.Step{
			{File: migrate.File{Entry: migrate.Entry{File: "001_a.sql", DB: "app"}}, State: migrate.Applied, Record: &migrate.Record{Mode: "apply", AppliedAt: at, AppliedBy: "someone"}},
			{File: migrate.File{Entry: migrate.Entry{File: "002_b.sql", DB: "ops"}}, State: migrate.Pending},
		},
		Orphans: []migrate.Record{{DB: "app", File: "999_z.sql"}},
	})
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		got = append(got, strings.Join(strings.Fields(l), " "))
	}
	want := []string{"applied app 001_a.sql apply 2026-01-02T03:04:05Z by someone", "pending ops 002_b.sql", "orphan app 999_z.sql not in the manifest"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

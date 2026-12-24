// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// errTestWell is what the gate's reader of the Well answers in this package's
// tests unless a test puts its own in (stubWell).
var errTestWell = errors.New("a test reached the gate's reader of the Well without a stub")

// TestMain keeps every test of this package away from a real Well. The
// gate's default is localhost:5432, which on a host that runs the Kingdom is
// the live one: a test that forgets its stub, run by someone whose
// environment holds the service's password, would dial it. Here the reader
// is an error and the Well counts as not configured, whatever the
// environment says; a test that wants either sets it with stubWell. The one
// test that reads a real PostgreSQL (build tag well) names a throwaway
// server and puts the real reader back itself.
func TestMain(m *testing.M) {
	wellReader = func(context.Context) (map[string]string, uint64, error) { return nil, 0, errTestWell }
	wellConfigured = func() bool { return false }
	os.Exit(m.Run())
}

func TestNoTestDialsTheWellByDefault(t *testing.T) {
	// The service's password in the environment changes nothing here.
	t.Setenv("TYRIN_WELL_PASSWORD", "not-a-real-password")
	// Were the guard ever lost, this test would dial a port nothing
	// listens on, not the default one.
	t.Setenv("WELL_HOST", "127.0.0.1")
	t.Setenv("WELL_PORT", "9")
	if wellConfigured() {
		t.Fatal("the Well counts as configured in a test that set no stub")
	}
	if _, _, err := wellReader(context.Background()); !errors.Is(err, errTestWell) {
		t.Fatalf("the default reader in tests answered %v, want the guard", err)
	}
	code, _, errs := check(t, "-root", checkout(t))
	if code != 1 || !strings.Contains(errs, "verdicts from the seed built into the binary") {
		t.Fatalf("an unstubbed check: code %d, stderr %q", code, errs)
	}
	// What the binary itself does: the Well is configured when, and only
	// when, the service's password is in the environment.
	if !wellPasswordSet() {
		t.Fatal("TYRIN_WELL_PASSWORD is set and the binary's own check says it is not")
	}
	t.Setenv("TYRIN_WELL_PASSWORD", "")
	if wellPasswordSet() {
		t.Fatal("TYRIN_WELL_PASSWORD is empty and the binary's own check says it is set")
	}
}

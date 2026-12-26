// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package main

// Runs only under scripts/well/test-audit-chain.sh, against a throwaway server:
// WELL_TEST_CHAIN_ADDER is audit_writer, WELL_TEST_CHAIN_WRITER
// audit_writer_claude. Never the Well.

import (
	"context"
	"os"
	"strings"
	"testing"
)

// zhen-claude with the daemon's login has no trail, so its run is read-only.
func TestWellTrail_OthersLogin(t *testing.T) {
	t.Setenv("WELL_AUDIT_DSN", os.Getenv("WELL_TEST_CHAIN_WRITER"))
	if _, done, err := openTrail(context.Background()); err != nil {
		t.Errorf("its own login: %v", err)
	} else {
		done()
	}
	t.Setenv("WELL_AUDIT_DSN", os.Getenv("WELL_TEST_CHAIN_ADDER"))
	_, done, err := openTrail(context.Background())
	if err == nil {
		done()
	}
	if err == nil || !strings.Contains(err.Error(), "WELL_AUDIT_DSN") || !strings.Contains(err.Error(), "it takes audit_writer_claude (") {
		t.Errorf("the daemon's login: %v", err)
	}
}

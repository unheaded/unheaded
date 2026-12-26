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

// The daemon with zhen-claude's login has no trail, and knows it at its start.
func TestWellTrail_OthersLogin(t *testing.T) {
	t.Setenv("WELL_OPS_DSN", "")
	for env, missing := range map[string]bool{"WELL_TEST_CHAIN_ADDER": false, "WELL_TEST_CHAIN_WRITER": true} {
		t.Setenv("WELL_AUDIT_DSN", os.Getenv(env))
		a, err := buildAgentdAudit(context.Background(), true, false)
		if err != nil {
			t.Fatal(err)
		}
		if a.wellMissing() != missing {
			t.Errorf("%s: trail missing %v, want %v", env, a.wellMissing(), missing)
		}
		if missing {
			_, err = agentdWellAuditor(context.Background(), os.Getenv(env), "", &agentdAudit{})
			if err == nil || !strings.Contains(err.Error(), "WELL_AUDIT_DSN") || !strings.Contains(err.Error(), "it takes audit_writer (") {
				t.Errorf("the error names neither the variable nor the login it takes: %v", err)
			}
		}
		a.close()
	}
}

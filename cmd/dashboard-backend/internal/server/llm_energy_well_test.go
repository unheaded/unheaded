// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package server

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"
)

// The route's statement against a real unheaded_ops, logged in as ops_reader
// (WELL_TEST_OPS_READER_DSN). scripts/well/test-llm-requests.sh starts the
// throwaway server, writes the rows of step 5c and runs this; without the DSN
// it skips, and the script counts a skip as a failure.
func TestWellLLMEnergy(t *testing.T) {
	dsn := os.Getenv("WELL_TEST_OPS_READER_DSN")
	if dsn == "" {
		t.Skip("WELL_TEST_OPS_READER_DSN unset")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rows, err := queryLLMEnergy(ctx, db, "2026-01-15", llmEnergyMaxRows+1)
	if err != nil {
		t.Fatalf("read the view as ops_reader: %v", err)
	}
	out := buildLLMEnergy("2026-01-15", rows)
	if len(out.Rows) != 2 {
		t.Fatalf("rows %+v, want the local row and the claude row", out.Rows)
	}
	local, claude := out.Rows[0], out.Rows[1] // the row with joules sorts first
	if local.Backend != "local" || local.Model != "qwen-7b" || local.TaskFamily != "fam" {
		t.Errorf("local row %+v", local)
	}
	if local.WithEstimate != 2 || local.Joules == nil || *local.Joules != 100 || local.OutputTokens != 400 {
		t.Errorf("local row %+v, want 100 J over 2 requests and 400 output tokens", local)
	}
	if local.JoulesPerRequest == nil || *local.JoulesPerRequest != 50 || local.JoulesPer1kOut == nil || *local.JoulesPer1kOut != 250 {
		t.Errorf("local ratios %+v, want 50 J per request and 250 J per 1,000 output tokens", local)
	}
	if local.Requests < 3 {
		t.Errorf("local requests %d: the row without an estimate is not counted", local.Requests)
	}
	if claude.Backend != "claude" || claude.Requests != 2 || claude.WithEstimate != 0 || claude.Joules != nil || claude.JoulesPerRequest != nil {
		t.Errorf("claude row %+v, want 2 requests and no figure", claude)
	}
	td := out.Today
	if td == nil || td.WithEstimate != 2 || td.Joules == nil || *td.Joules != 100 || *td.JoulesPerRequest != 50 || *td.JoulesPer1kOut != 250 {
		t.Errorf("total %+v", td)
	}
	if td != nil && td.Requests != local.Requests+2 {
		t.Errorf("total requests %d, want %d", td.Requests, local.Requests+2)
	}

	// A timestamp late on the 15th in UTC-6 is the 16th in UTC; a row whose
	// server named no model is listed under the model requested.
	next, err := queryLLMEnergy(ctx, db, "2026-01-16", llmEnergyMaxRows+1)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 1 || next[0].Model != "fallback-m" || next[0].Joules == nil || *next[0].Joules != 7 || next[0].JoulesPer1kOut != nil {
		t.Errorf("2026-01-16: %+v, want one 7 J row for fallback-m with no per-token figure", next)
	}
	// A day with nothing.
	none, err := queryLLMEnergy(ctx, db, "2025-06-01", llmEnergyMaxRows+1)
	if err != nil || len(none) != 0 {
		t.Errorf("an empty day: %v %v", none, err)
	}
	if got := buildLLMEnergy("2025-06-01", none); got.Today != nil {
		t.Errorf("an empty day has a total: %+v", got.Today)
	}
	// The day is bound as a value: text that is not a date is an error, not SQL.
	if _, err := queryLLMEnergy(ctx, db, "2026-01-15'; DROP VIEW llm_energy_daily; --", 5); err == nil {
		t.Error("a day that is not a date was accepted")
	}
	if _, err := queryLLMEnergy(ctx, db, "2026-01-15", llmEnergyMaxRows+1); err != nil {
		t.Errorf("the view is gone after the bad day: %v", err)
	}
	// This login reads; it writes nothing.
	if _, err := db.ExecContext(ctx, `INSERT INTO llm_requests (occurred_at, source_service, backend, model_requested, conversation_id, iteration, duration_ms, sent) VALUES (now(), 'zhen-agentd', 'local', 'm', 'x', 0, 1, true)`); err == nil {
		t.Error("the reader's login inserted a row")
	}
}

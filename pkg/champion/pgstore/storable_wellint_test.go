// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package pgstore

// Runs only under scripts/well/test-audit-chain.sh, against a throwaway
// server, as app_zhen on unheaded_zhen (WELL_TEST_ZHEN_DSN). Never the Well.

import (
	"context"
	"database/sql"
	"math"
	"os"
	"strings"
	"testing"

	_ "github.com/lib/pq"

	"unheaded/pkg/champion"
)

// What a caller or a model says of itself keeps no action out of the log: a
// name longer than its column, a NUL, a byte that is no UTF-8.
func TestWellActions_NoContentRefuses(t *testing.T) {
	db, err := sql.Open("postgres", os.Getenv("WELL_TEST_ZHEN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	s := New(db)
	odd := "a\x00b\xff" + strings.Repeat("é\x00", 500)
	for name, a := range map[string]champion.Action{
		"an agent by its model": {SessionID: "s", ActionType: "tool_call_attempt", Status: "planned", Intent: "ToolCall: read_file", TriggeredBy: "zhen-agent/qwen2.5-coder-7b-instruct"},
		"a long name":           {SessionID: strings.Repeat("s", 500), ActionType: strings.Repeat("t", 500), Status: "planned", Intent: "i", TriggeredBy: strings.Repeat("u", 5000)},
		"odd bytes":             {SessionID: odd, ActionType: odd, Status: "planned", Intent: odd, TriggeredBy: odd, Parameters: `{"a":"\u0000"}`},
		"no JSON":               {SessionID: "s", ActionType: "t", Status: "planned", Intent: "i", Parameters: "{"},
		"the ordinary":          {SessionID: "s", ActionType: "t", Status: "planned", Intent: "i", Parameters: `{"a": 1}`, TriggeredBy: "zhen-cli"},
		"nothing at all":        {Status: "planned"},
	} {
		id, err := s.LogAction(ctx, &a)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := s.UpdateAction(ctx, id, "denied_unknown_tool", odd, odd, math.MaxInt); err != nil {
			t.Errorf("%s: complete: %v", name, err)
		}
		got, err := s.GetActions(ctx, a.SessionID, 1)
		if err != nil || len(got) != 1 || got[0].ID != id {
			t.Errorf("%s: not found by its session: %+v, %v", name, got, err)
			continue
		}
		if name == "an agent by its model" && (got[0].TriggeredBy != "zhen-agent/qwen2.5-…" || !strings.Contains(got[0].Parameters, a.TriggeredBy)) {
			t.Errorf("%s: %+v", name, got[0])
		}
		if name == "the ordinary" && (got[0].Parameters != `{"a": 1}` || got[0].TriggeredBy != "zhen-cli") {
			t.Errorf("%s: %+v", name, got[0])
		}
	}
}

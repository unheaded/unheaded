// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package zhenagent

import (
	"context"
	"encoding/json"
	"testing"
)

// The SQLStore against a throwaway Well as app_zhen
// (scripts/well/test-zhen-agent-runs.sh sets the DSNs; cards are created
// as app_kanban, the board's own writer).
func TestWellAgentRuns_Conformance(t *testing.T) {
	zdb, db, kdb := splitPools(t)
	add := func(c Card) {
		if _, err := kdb.ExecContext(context.Background(),
			`INSERT INTO kanban_tasks (id, title, description, status, type, owner) VALUES ($1, $2, $3, $4, $5, $6)`,
			c.ID, c.Title, c.Description, c.Status, c.Type, c.Owner); err != nil {
			t.Fatal(err)
		}
		if c.OptInSHA256 != "" {
			if _, err := kdb.ExecContext(context.Background(),
				`INSERT INTO kanban_zhen_optin (card_id, card_sha256, opted_in_by) VALUES ($1, $2, 'stevie')`,
				c.ID, c.OptInSHA256); err != nil {
				t.Fatal(err)
			}
		}
	}
	conformance(t, SQLStore{Board: db, Runs: zdb}, add, "w-")
	scheduledConformance(t, SQLStore{Board: db, Runs: zdb}, add, "w-")

	// The card moved and kept its commits as a JSON array.
	var status, commits string
	if err := kdb.QueryRow(`SELECT status, commits::text FROM kanban_tasks WHERE id = 'w-ok'`).Scan(&status, &commits); err != nil {
		t.Fatal(err)
	}
	var cs []CommitEntry
	if err := json.Unmarshal([]byte(commits), &cs); err != nil || status != "review" || len(cs) != 1 || cs[0].Branch != "zhen/w-ok" {
		t.Errorf("card = %s %s (%v)", status, commits, err)
	}
}

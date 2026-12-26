// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"unheaded/pkg/auth"
	"unheaded/pkg/database"
	"unheaded/pkg/zhenagent"
)

// The server holds the Well behind its gate, never the store itself. A
// feature that asks the server's store for more than a TaskStore has to look
// behind it; with a test's bare store it works either way.
// production_wiring_wellint_test.go asks the same of the whole wiring.

func behindGate(t *testing.T, st TaskStore) *Server {
	t.Helper()
	g := newWellGate()
	s := newServerOnGate(Config{}, g)
	t.Cleanup(s.cancel)
	g.attach(st)
	return s
}

func TestBehindTheGate_HandToZhen(t *testing.T) {
	dirWithZhen(t)
	_, st := optInServer()
	s := behindGate(t, st)
	id := &auth.Identity{Subject: "stevie", Roles: []string{auth.RoleOperator}}
	if rec := optInCall(s, id, http.MethodPost, "card-1"); rec.Code != http.StatusOK {
		t.Fatalf("hand over: %d %s", rec.Code, rec.Body)
	}
	if st.rows["card-1"].CardSHA256 != zhenagent.CardSHA256("t", "do the thing") {
		t.Errorf("row = %+v", st.rows["card-1"])
	}
	if o, _ := detailKeys(t, s, "card-1")["zhen_opt_in"].(map[string]any); o["by"] != "stevie" {
		t.Errorf("the card's detail shows %v", o)
	}
	if rec := optInCall(s, id, http.MethodDelete, "card-1"); rec.Code != http.StatusNoContent || len(st.rows) != 0 {
		t.Errorf("take back: %d, rows %v", rec.Code, st.rows)
	}

	// A Well not connected yet has nobody behind the gate.
	waiting := newServerOnGate(Config{}, newWellGate())
	t.Cleanup(waiting.cancel)
	if o := waiting.zhenOptInFor(context.Background(), &Task{ID: "card-1"}); o != nil {
		t.Errorf("an opt-in from no Well: %+v", o)
	}
}

func TestBehindTheGate_AgentRun(t *testing.T) {
	dirWithZhen(t)
	fake := &sql.DB{} // never dialled
	s := behindGate(t, &PgStore{})
	s.openRuns = func(context.Context, database.Config) (*sql.DB, error) { return fake, nil }
	if db := s.zhenRuns(context.Background()); db != fake {
		t.Error("the board on the Well opens no runs pool")
	}
	// A store that answers for itself.
	_, st := optInServer()
	s = behindGate(t, runStore{st, &AgentRun{RunID: "r1", Status: "running"}})
	if run, _ := detailKeys(t, s, "card-1")["agent_run"].(map[string]any); run["run_id"] != "r1" {
		t.Errorf("the card's detail shows the run %v", run)
	}
}

type runStore struct {
	*optInStore
	run *AgentRun
}

func (r runStore) LatestAgentRun(context.Context, string) (*AgentRun, error) { return r.run, nil }

// What the gate forwards itself.
var (
	_ archiveStore = (*wellGate)(nil)
	_ digester     = (*wellGate)(nil)
	_ changeReader = (*wellGate)(nil)
	_ pinger       = (*wellGate)(nil)
)

// A type assertion on the server's store finds the gate. Only what the gate
// forwards may be asked for so; the rest goes through storeAs.
func TestNoFeatureAsksTheGateForTheStore(t *testing.T) {
	forwarded := map[string]bool{"*wellGate": true, "archiveStore": true, "digester": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	asked := regexp.MustCompile(`\bstore\.\(([^)]+)\)`)
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range asked.FindAllStringSubmatch(string(src), -1) {
			seen++
			if !forwarded[m[1]] {
				t.Errorf("%s: store.(%s) never holds in production, where the store is the gate: use storeAs", f, m[1])
			}
		}
	}
	if seen == 0 {
		t.Error("no assertion found: this test looks at nothing")
	}
}

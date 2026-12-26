// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net/http"
	"testing"

	"unheaded/pkg/auth"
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

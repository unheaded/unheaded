// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/wotan-client/mock"
	"unheaded/pkg/zhenagent"
)

// productionBoard is the board as main builds it: the program's own
// connection from its environment, behind the gate, with a TaskManager. Only
// the bus is a mock. The Zhen module is on.
func productionBoard(t *testing.T) *Server {
	t.Helper()
	wellDSN(t, "WELL_TEST_KANBAN_DSN") // skips, and refuses port 5432
	u, err := url.Parse(os.Getenv("WELL_TEST_KANBAN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	for k, v := range map[string]string{"WELL_HOST": u.Hostname(), "WELL_PORT": u.Port(), "WELL_USER": u.User.Username(),
		"WELL_PASSWORD": pw, "WELL_DB": "unheaded_app", "WELL_ZHEN_DB": "unheaded_zhen", "WELL_SSLMODE": "disable"} {
		t.Setenv(k, v)
	}
	dirWithZhen(t)
	was := connectTaskStore
	connectTaskStore = productionStore
	t.Cleanup(func() { connectTaskStore = was })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	g := newWellGate()
	openWell(ctx, g)
	if !g.ready() {
		t.Fatal("the Well did not answer")
	}
	s, err := serverWithWotan(Config{}, mock.NewMockClient(mock.WithAutoApprove()), g, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.cancel(); _ = s.taskManager.Close(); _ = g.Close() })
	return s
}

func TestBoardProduction_HandToZhen(t *testing.T) {
	db := wellDSN(t, "WELL_TEST_KANBAN_DSN")
	sqlDo(t, db, `INSERT INTO kanban_tasks (id, title, type, owner) VALUES ('hand', 'h', 'task', 'zhen')`)
	t.Cleanup(func() { sqlDo(t, db, `DELETE FROM kanban_tasks WHERE id = 'hand'`) })
	s := productionBoard(t)
	id := &auth.Identity{Subject: "stevie", Roles: []string{auth.RoleOperator}}
	if rec := optInCall(s, id, http.MethodPost, "hand"); rec.Code != http.StatusOK {
		t.Fatalf("hand over: %d %s", rec.Code, rec.Body)
	}
	if o, _ := detailKeys(t, s, "hand")["zhen_opt_in"].(map[string]any); o["by"] != "stevie" || o["current"] != true {
		t.Errorf("the card's detail shows %v", o)
	}
	worker := zhenagent.SQLStore{Board: wellDSN(t, "WELL_TEST_APP_DSN"), Runs: wellDSN(t, "WELL_TEST_ZHEN_DSN")}
	cards, err := worker.Candidates(context.Background(), 100)
	found := false
	for _, c := range cards {
		found = found || c.ID == "hand"
	}
	if err != nil || !found {
		t.Errorf("the worker does not see the card handed to it: %v %v", cards, err)
	}
	if rec := optInCall(s, id, http.MethodDelete, "hand"); rec.Code != http.StatusNoContent {
		t.Errorf("take back: %d", rec.Code)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/gate"
)

// oneOfEach is a request to every route that it takes, and what it is
// answered without a Well.
var oneOfEach = map[string]struct {
	path, body string
	status     int
	says       string
}{
	"GET /":                                {"/", "", 200, "<!DOCTYPE html>"},
	"GET /health":                          {"/health", "", 200, `{"status":"ok","rag_ready":true,"well_connected":false,"error":null}`},
	"GET /static/":                         {"/static/chat.js", "", 200, "function"},
	"GET /api/v1/highlight.css":            {"/api/v1/highlight.css", "", 200, ".hl-k"},
	"GET /view/source":                     {"/view/source", "", 200, "<!DOCTYPE html>"},
	"GET /api/v1/source":                   {"/api/v1/source?id=wotan", "", 200, `"trust":"canonical"`},
	"POST /api/v1/highlight":               {"/api/v1/highlight", `{"blocks":[{"lang":"go","code":"func"}]}`, 200, "hl-k"},
	"POST /api/v1/query":                   {"/api/v1/query", `{"question":"what is wotan"}`, 200, `"answer":"Wotan is the bus."`},
	"POST /api/v1/search":                  {"/api/v1/search", `{"query":"wotan"}`, 200, `"total":2`},
	"POST /api/v1/context":                 {"/api/v1/context", `{"task":"wotan"}`, 200, `"relevance":1`},
	"GET /api/v1/audit/recent":             {"/api/v1/audit/recent", "", 503, "The Well not connected"},
	"GET /api/v1/conversations":            {"/api/v1/conversations", "", 200, "The Well is not connected"},
	"GET /api/v1/conversations/search":     {"/api/v1/conversations/search?q=x", "", 200, "The Well is not connected"},
	"GET /api/v1/kanban/summary":           {"/api/v1/kanban/summary", "", 503, "The Well not connected"},
	"GET /api/v1/runbooks/recent":          {"/api/v1/runbooks/recent", "", 503, "The Well not connected"},
	"POST /api/v1/remember":                {"/api/v1/remember", `{"question":"q","answer":"a"}`, 503, "The Well is not connected"},
	"POST /api/v1/forget":                  {"/api/v1/forget", `{"memory_id":1}`, 503, "The Well is not connected"},
	"GET /api/v1/stats":                    {"/api/v1/stats", "", 200, `"inference_model":"M-7B"`},
	"GET /api/v1/system/state":             {"/api/v1/system/state", "", 200, `"well_connected":false`},
	"GET /api/v1/trust":                    {"/api/v1/trust", "", 200, `"trust_level":2`},
	"GET /api/v1/models":                   {"/api/v1/models", "", 200, `"current":"m-7b"`},
	"POST /api/v1/models/switch":           {"/api/v1/models/switch", `{"key":"m-14b"}`, 403, "pending_confirmation"},
	"GET /api/v1/runbooks":                 {"/api/v1/runbooks", "", 200, `"total":3`},
	"GET /api/v1/runbooks/<name>":          {"/api/v1/runbooks/reload", "", 200, `"name":"wotan/reload"`},
	"POST /api/v1/runbooks/<name>/execute": {"/api/v1/runbooks/reload/execute", `{"dry_run":true}`, 200, "would run"},
	"POST /api/v1/agent/confirm":           {"/api/v1/agent/confirm", `{"token":"p-1"}`, 200, `"status":"ok"`},
	"POST /api/v1/kanban/create":           {"/api/v1/kanban/create", `{"task":{"id":"card-1"}}`, 200, "card-1"},
	"POST /api/v1/generate-file":           {"/api/v1/generate-file", `{"filename":"a.txt","content":"x"}`, 200, "x"},
}

// TestWithoutAWellTheAppReadsOnly is gate G10 over the whole app: with no
// password, with a server that is not there and with one that refuses the
// password, chat answers and nothing is saved, the Well's own routes say so,
// and no route is a 500.
func TestWithoutAWellTheAppReadsOnly(t *testing.T) {
	refuses := newFakeWell(t)
	for how, env := range map[string]map[string]string{
		"no password": nil, "nobody there": {"ZHEN_DB_PASSWORD": "p", "ZHEN_DB_SSLMODE": "require"}, "a refused password": refuses.env("p"),
	} {
		w := newWorld(t)
		socket := rundir(t) + "/app.sock"
		serveAsTheFrontSeesIt(t, socket, mustLoad(t, w.env(env)), zerolog.Nop())
		c := client(socket)
		for _, route := range gate.Table() {
			one, ok := oneOfEach[route.String()]
			if !ok {
				t.Fatalf("%s: a route without a line in this table", route)
			}
			resp, body := send(t, c, from(t, "olga", "operator", route.Method, one.path, one.body))
			if resp.StatusCode != one.status || !strings.Contains(body, one.says) {
				t.Errorf("%s, %s: %d %.300s", how, route, resp.StatusCode, body)
			}
			// And one that is no request at all.
			if route.Method == http.MethodPost {
				if resp, body := send(t, c, from(t, "olga", "operator", route.Method, one.path, `[1]`)); resp.StatusCode == http.StatusInternalServerError {
					t.Errorf("%s, %s: a bad body: %d %.300s", how, route, resp.StatusCode, body)
				}
			}
		}
		if _, strange := w.seen(); len(strange) != 0 {
			t.Errorf("%s: asked %q", how, strange)
		}
	}
	if passwords, statements := refuses.seen(); len(passwords) == 0 || statements != 0 {
		t.Errorf("the server that refuses was asked for %d logins and %d statements", len(passwords), statements)
	}
}

// TestTheWellIsFoundAgain, inside ten seconds and with no restart.
func TestTheWellIsFoundAgain(t *testing.T) {
	if testing.Short() {
		t.Skip("takes the ten seconds")
	}
	t.Parallel()
	db, w := newFakeWell(t), newWorld(t)
	socket := rundir(t) + "/app.sock"
	serveAsTheFrontSeesIt(t, socket, mustLoad(t, w.env(db.env("p"))), zerolog.Nop())
	c := client(socket)
	connected := func() bool {
		_, body := send(t, c, from(t, "", "", http.MethodGet, "/health", ""))
		return strings.Contains(body, `"well_connected":true`)
	}
	if connected() {
		t.Fatal("connected to a server that refuses the password")
	}
	db.letIn(true)
	for back := time.Now(); !connected(); time.Sleep(100 * time.Millisecond) {
		if time.Since(back) > 12*time.Second { // ten, and a slow machine
			t.Fatal("the Well is back, and the app does not know")
		}
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package well

// Runs only under scripts/well/test-zhen-app.sh, against a throwaway server
// bootstrapped from db/migrations, as app_zhen on both databases. Never point
// it at the real Well.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

func live(t *testing.T) *Store {
	t.Helper()
	port, err := strconv.Atoi(os.Getenv("WELL_TEST_ZHEN_APP_PORT"))
	if err != nil {
		t.Skip("WELL_TEST_ZHEN_APP_PORT not set (run scripts/well/test-zhen-app.sh)")
	}
	if port == 5432 {
		t.Fatal("5432 is the live Well's port")
	}
	st, err := Open(Config{Host: "127.0.0.1", Port: port, User: "app_zhen", Password: os.Getenv("WELL_TEST_ZHEN_APP_PASSWORD"),
		Name: "unheaded_zhen", BoardName: "unheaded_app", SSLMode: "verify-full", SSLRootCert: os.Getenv("WELL_TEST_ZHEN_APP_CA"),
		Timeout: 5 * time.Second}, zerolog.New(zerolog.NewTestWriter(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if !st.Connected() || st.board.ready() == nil {
		t.Fatal("no connection to the throwaway server")
	}
	return st
}

// tag is a word no other run has used: app_zhen cannot delete a conversation.
func tag() string { return "qa" + strings.ToLower(rand.Text()) }

func TestWell_OneTLSConnectionEach(t *testing.T) {
	st := live(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for name, p := range map[string]*pool{"unheaded_zhen": st.zhen, "unheaded_app": st.board} {
		db := p.ready()
		held, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var role, dbname string
		var tls bool
		if err := held.QueryRowContext(ctx, `SELECT current_user, current_database(), ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()`).Scan(&role, &dbname, &tls); err != nil {
			t.Fatal(err)
		}
		if role != "app_zhen" || dbname != name || !tls {
			t.Errorf("%s as %s, TLS %v; want %s as app_zhen over TLS", dbname, role, tls, name)
		}
		second := make(chan error, 1)
		go func() {
			var one int
			second <- p.query(ctx, "a second statement", `SELECT 1`, func(r *sql.Rows) error { return r.Scan(&one) })
		}()
		for db.Stats().WaitCount == 0 && ctx.Err() == nil {
			time.Sleep(5 * time.Millisecond)
		}
		var open int
		if err := held.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE usename = current_user AND datname = current_database()`).Scan(&open); err != nil {
			t.Fatal(err)
		}
		if open != 1 {
			t.Errorf("%s: %d connections with a second statement waiting, want 1", name, open)
		}
		select {
		case err := <-second:
			t.Errorf("%s: the second statement did not wait: %v", name, err)
		default:
		}
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-second; err != nil {
			t.Errorf("%s: the second statement: %v", name, err)
		}
	}
}

func TestWell_ARowArrivesRedacted(t *testing.T) {
	st := live(t)
	word := tag()
	st.Save(t.Context(), Turn{Role: "user", Content: word + " mail jane@example.org, key sk-ant-" + strings.Repeat("z", 24) + "\x00"},
		Turn{Role: "assistant", Content: word + " answer", Sources: `[{"preview":"cc bob@example.com\u0000"}]`, Model: strings.Repeat("m", 300), Elapsed: time.Second})
	rows, err := st.conversations(t.Context(), "read back", searchSQL, true, word, 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	for _, r := range rows {
		switch {
		case r.Role == "user" && r.Content == word+" mail [REDACTED:email], key [REDACTED:anthropic_key]" && string(r.Sources) == "[]":
		case r.Role == "assistant" && string(r.Sources) == `[{"preview": "cc [REDACTED:email]"}]` && len(r.Model) == 100 && r.ElapsedMS == 1000:
		default:
			t.Errorf("row %+v, sources %s", r, r.Sources)
		}
		if r.SessionID != st.session {
			t.Errorf("session %q", r.SessionID)
		}
	}
}

// TestWell_TheSideNoteRanksAsTheDaemonsRecall is the live case of
// raft/tests/test_zhen_memory_recall.py.
func TestWell_TheSideNoteRanksAsTheDaemonsRecall(t *testing.T) {
	st, ctx, word := live(t), t.Context(), tag()
	var ids []int64
	for _, m := range [][2]string{
		{word + " restart wotan", "drain the queue, then restart"},
		{word + " restart wotan restart wotan", "restart wotan"},
		{word + " rotate the wireguard key", "run the rotation runbook"},
	} {
		id, err := st.remember(ctx, m[0], m[1], "m")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for q, want := range map[string]int64{
		// Every word must be there; the denser row ranks first.
		word + " restarting wotan": ids[1],
		word + " wireguard":        ids[2],
		// Text is data: operators are dropped and quotes break nothing.
		word + ` ' | wotan & !restart :* \`: ids[1],
	} {
		n := st.SideNote(ctx, q)
		if n == nil || n.ID != want || n.Score <= 0 || n.Source != "user" || n.CreatedAt == nil || !strings.HasPrefix(n.Provenance, "[memory: "+word) {
			t.Errorf("%q: %+v, want memory %d", q, n, want)
		}
	}
	for _, q := range []string{word + " restart the dashboard", "'; DROP TABLE zhen_memories; --"} {
		if n := st.SideNote(ctx, q); n != nil {
			t.Errorf("%q: %+v", q, n)
		}
	}
	for _, id := range ids {
		if err := st.forget(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if n := st.SideNote(ctx, word); n != nil {
		t.Errorf("forgotten, and still found: %+v", n)
	}
}

func TestWell_RecallFallsBackToAnyWord(t *testing.T) {
	st, ctx := live(t), t.Context()
	alpha, beta := tag(), tag()
	st.Save(ctx, Turn{Role: "assistant", Content: "the " + alpha + " restart runbook drains the queue first"},
		Turn{Role: "assistant", Content: alpha + " " + beta + " notes: the " + beta + " needs the " + beta + " window"},
		Turn{Role: "user", Content: "nothing about the subject at all in this row"})
	first := func(found []line) (out []string) {
		for _, l := range found {
			w, _, _ := strings.Cut(l.content, " ")
			out = append(out, w)
		}
		return out
	}
	if got := first(st.anyWord(ctx, alpha+" "+beta, 1, 5)); len(got) != 2 || got[0] != alpha || got[1] != "the" {
		t.Errorf("any word: %q, want the closer row first", got)
	}
	if got := first(st.anyWord(ctx, alpha+" "+beta, 1, 1)); len(got) != 1 || got[0] != alpha {
		t.Errorf("one row: %q", got)
	}
	// Stop words only: no query, no error.
	if got, err := st.lines(ctx, "stop words", anyWordSQL, "the of and", 1, 5); err != nil || len(got) != 0 {
		t.Errorf("stop words: %v %v", got, err)
	}
	for q, want := range map[string]string{
		"recall " + alpha + " yesterday":                       `**Found 2 messages matching "` + alpha + `" (last 1 days):**`,
		"recall " + beta + " nosuchword":                       `**Found 1 messages matching any word of "` + beta + ` nosuchword" (last 30 days):**`,
		"recall nosuchword' ) %s \\":                           `No conversations found matching "nosuchword' ) %s \" in the last 30 days.`,
		"what did we decide about " + beta + "?":               `**Decisions about "` + beta + `":**`,
		"what did we decide about " + beta + " and nosuchword": `**Decisions about "` + beta + ` and nosuchword" (matching any word):**`,
	} {
		if got, ok := st.Command(ctx, q); !ok || !strings.HasPrefix(got, want) {
			t.Errorf("%q answers %s", q, got)
		}
	}
}

func TestWell_EveryStatementRuns(t *testing.T) {
	st, ctx := live(t), t.Context()
	st.Save(ctx, Turn{Role: "user", Content: "one row at least"})
	if err := st.zhen.exec(ctx, "two actions", `
		INSERT INTO zhen_actions (session_id, action_type, status, intent, parameters, triggered_by)
		VALUES ('qa', 'runbook.execute', 'completed', 'health sweep', '{"name": "sweep"}', 'zhen'), ('qa', 'file.read', 'planned', 'look', '{}', 'user')`); err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]string{
		"GET /api/v1/conversations?limit=1":                   `"total":1}`,
		"GET /api/v1/conversations/search?q=row+%26+%27":      `"rank":`,
		"GET /api/v1/audit/recent?limit=5":                    `"action_type":"file.read"`,
		"GET /api/v1/audit/recent?action_type=runbook":        `"parameters":{"name":"sweep"}`,
		"GET /api/v1/audit/recent?action_type=%27%25":         `"rows":[]`,
		"GET /api/v1/runbooks/recent":                         `"intent":"health sweep"`,
		"GET /api/v1/kanban/summary":                          `"counts":{"done":1,"todo":14}`,
		`POST /api/v1/remember {"question":"q","answer":"a"}`: `"status":"remembered"`,
		`POST /api/v1/forget {"memory_id":999999}`:            `"status":"forgotten"`,
	} {
		head, body, _ := strings.Cut(target, " {")
		if body != "" {
			body = "{" + body
		}
		if status, got := ask(t, st, head, body); status != http.StatusOK || !strings.Contains(got, want) {
			t.Errorf("%s: %d %s", target, status, got)
		}
	}
	for name, c := range map[string][2]string{
		"board":   {st.BoardContext(ctx), "### todo (14 total, showing up to 12 most recent)"},
		"more":    {st.BoardContext(ctx), "  ... and 2 more in todo"},
		"actions": {st.ActionsContext(ctx), "runbook.execute → completed (by zhen): health sweep"},
		"runs":    {st.RunsContext(ctx), "completed (0ms): health sweep"},
	} {
		if !strings.Contains(c[0], c[1]) {
			t.Errorf("%s: no %q in\n%s", name, c[1], c[0])
		}
	}
}

func TestWell_TheRoleCannotCreateATable(t *testing.T) {
	st := live(t)
	for _, p := range []*pool{st.zhen, st.board} {
		_, err := p.ready().ExecContext(t.Context(), `CREATE TABLE zhen_app_scratch (x int)`)
		var e *pq.Error
		if !errors.As(err, &e) || e.Code != "42501" {
			t.Errorf("%s: %v, want insufficient_privilege", p.cfg.DBName, err)
		}
	}
}

func TestWell_AnEndedConnectionIsReplaced(t *testing.T) {
	st := live(t)
	var gone bool
	err := st.zhen.query(t.Context(), "end this connection", `SELECT pg_terminate_backend(pg_backend_pid())`, func(r *sql.Rows) error { return r.Scan(&gone) })
	if !errors.Is(err, errAway) {
		t.Errorf("the server ended the connection: %v, want errAway", err)
	}
	if !st.Connected() {
		t.Error("not replaced at the next use")
	}
	if status, body := ask(t, st, "GET /api/v1/conversations", ""); status != 200 {
		t.Errorf("%d %s", status, body)
	}
}

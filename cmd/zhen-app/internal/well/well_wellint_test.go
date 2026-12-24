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
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

func live(t *testing.T) *Store {
	t.Helper()
	st := open(t, livePort(t), 5*time.Second)
	if !st.Connected() || st.board.ready() == nil {
		t.Fatal("no connection to the throwaway server")
	}
	return st
}

func livePort(t *testing.T) int {
	t.Helper()
	port, err := strconv.Atoi(os.Getenv("WELL_TEST_ZHEN_APP_PORT"))
	if err != nil {
		t.Skip("WELL_TEST_ZHEN_APP_PORT not set (run scripts/well/test-zhen-app.sh)")
	}
	if port == 5432 {
		t.Fatal("5432 is the live Well's port")
	}
	return port
}

func open(t *testing.T, port int, timeout time.Duration) *Store {
	t.Helper()
	st, err := Open(Config{Host: "127.0.0.1", Port: port, User: "app_zhen", Password: os.Getenv("WELL_TEST_ZHEN_APP_PASSWORD"),
		Name: "unheaded_zhen", BoardName: "unheaded_app", SSLMode: "verify-full", SSLRootCert: os.Getenv("WELL_TEST_ZHEN_APP_CA"),
		Timeout: timeout, MaxSaved: 32 << 10}, zerolog.New(zerolog.NewTestWriter(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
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
		// Those an earlier test closed may still be going.
		var open int
		for deadline := time.Now().Add(10 * time.Second); open != 1 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if err := held.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE usename = current_user AND datname = current_database()`).Scan(&open); err != nil {
				t.Fatal(err)
			}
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
	rows, err := st.conversations(t.Context(), "read back", searchSQL, true, word, st.maxSaved, 10)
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
	if err := st.zhen.exec(ctx, "two actions", time.Second, `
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

// TestWell_ALongRowIsCut: by the server, whoever wrote it, and JSON that is
// too long is left out.
func TestWell_ALongRowIsCut(t *testing.T) {
	st, ctx, word := live(t), t.Context(), tag()
	const most = 32 << 10
	long := word + " " + strings.Repeat("é ", most)
	if err := st.zhen.exec(ctx, "a long turn", time.Second, `INSERT INTO zhen_conversations (session_id, role, content, sources, model) VALUES ('qa', 'user', $1, to_jsonb(ARRAY[$1::text]), '')`, long); err != nil {
		t.Fatal(err)
	}
	if err := st.zhen.exec(ctx, "a long action", time.Second, `
		INSERT INTO zhen_actions (session_id, action_type, status, intent, parameters, triggered_by, result_summary, error)
		VALUES ('qa', 'runbook.execute', 'completed', $1, jsonb_build_object('x', $1::text), 'zhen', $1, $1)`, long); err != nil {
		t.Fatal(err)
	}
	found, err := st.conversations(ctx, "read it", searchSQL, true, word, st.maxSaved, 1)
	if err != nil || len(found) != 1 || len(found[0].Content) > most || len(found[0].Content) < most-1 || string(found[0].Sources) != "[]" {
		t.Errorf("%d rows, %v", len(found), err)
	}
	acts, err := st.actions(ctx, "runbook", 1)
	if err != nil || len(acts) != 1 || len(acts[0].Intent) > most || len(acts[0].ResultSummary) > most || len(acts[0].Error) > most || string(acts[0].Parameters) != `{"left_out": "too long"}` {
		t.Errorf("%d actions, %v", len(acts), err)
	}
	if got, _ := st.Command(ctx, "recall "+word); !strings.Contains(got, word) || len(got) > 1000 {
		t.Errorf("recall: %d bytes", len(got))
	}
	// Many of them end the list early, and the connection is still good.
	for range listTexts + 5 {
		if err := st.zhen.exec(ctx, "a long turn", time.Second, `INSERT INTO zhen_conversations (session_id, role, content, model) VALUES ('qa', 'user', $1, '')`, word+strings.Repeat(" a", most/2)); err != nil {
			t.Fatal(err)
		}
	}
	if found, err := st.conversations(ctx, "list them", conversationsSQL, false, st.maxSaved, 200); err != nil || len(found) != listTexts {
		t.Errorf("%d rows, %v", len(found), err)
	}
	if !st.Connected() {
		t.Error("the connection is gone")
	}
}

func TestWell_TheRoleCannotCreateATable(t *testing.T) {
	st := live(t)
	for _, p := range []*pool{st.zhen, st.board} {
		// In a transaction that may write: the board's are read-only of themselves.
		tx, err := p.ready().BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.ExecContext(t.Context(), `CREATE TABLE zhen_app_scratch (x int)`)
		_ = tx.Rollback()
		if !isCode(err, "42501") {
			t.Errorf("%s: %v, want insufficient_privilege", p.cfg.DBName, err)
		}
	}
}

func isCode(err error, code pq.ErrorCode) bool {
	var e *pq.Error
	return errors.As(err, &e) && e.Code == code
}

// TestWell_TheBoardIsReadOnly: app_zhen may move a card (migration 032), and
// this program may not.
func TestWell_TheBoardIsReadOnly(t *testing.T) {
	st := live(t)
	const move = `UPDATE kanban_tasks SET progress = progress WHERE id = 'card-1'`
	if _, err := st.board.ready().ExecContext(t.Context(), move); !isCode(err, "25006") {
		t.Errorf("%v, want read_only_sql_transaction", err)
	}
	if err := st.board.exec(t.Context(), "move a card", time.Second, move); !errors.Is(err, errRefused) {
		t.Errorf("%v, want errRefused", err)
	}
}

// proxy passes bytes to the server until it is frozen. What it carried then
// stays open and silent for good; thaw lets new connections through.
type proxy struct {
	ln     net.Listener
	mu     sync.Mutex
	frozen bool
	pipes  []*atomic.Bool
}

func newProxy(t *testing.T, server int) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &proxy{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(server)))
			if err != nil {
				_ = c.Close()
				return
			}
			t.Cleanup(func() { _, _ = c.Close(), s.Close() })
			dead := new(atomic.Bool)
			p.mu.Lock()
			dead.Store(p.frozen)
			p.pipes = append(p.pipes, dead)
			p.mu.Unlock()
			pass := func(to, from net.Conn) {
				b := make([]byte, 32<<10)
				for {
					n, err := from.Read(b)
					if err != nil && !dead.Load() {
						_ = to.Close()
					}
					if err != nil {
						return
					}
					if !dead.Load() {
						_, _ = to.Write(b[:n])
					}
				}
			}
			go pass(c, s)
			go pass(s, c)
		}
	}()
	return p
}

func (p *proxy) set(frozen bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frozen = frozen
	for _, dead := range p.pipes {
		dead.Store(dead.Load() || frozen)
	}
}

// TestWell_AFrozenServerCostsOneTimeout: the server goes silent under open
// connections and comes back.
func TestWell_AFrozenServerCostsOneTimeout(t *testing.T) {
	p := newProxy(t, livePort(t))
	st := open(t, p.ln.Addr().(*net.TCPAddr).Port, time.Second)
	var skip atomic.Int64
	for _, pool := range []*pool{st.zhen, st.board} {
		pool.now = func() time.Time { return time.Now().Add(time.Duration(skip.Load())) }
	}
	routes := []string{"GET /api/v1/conversations", "GET /api/v1/kanban/summary"}
	for _, target := range routes {
		if status, body := ask(t, st, target, ""); status != http.StatusOK || strings.Contains(body, "not connected") {
			t.Fatalf("%s through the proxy: %d %s", target, status, body)
		}
	}
	p.set(true)
	for _, target := range routes {
		inTime(t, target+" of a frozen server", time.Second+ioSlack+time.Second, func() {
			if status, body := ask(t, st, target, ""); status != awayAnswer[target].status || body != awayAnswer[target].body {
				t.Errorf("%s, frozen: %d %s", target, status, body)
			}
		})
	}
	inTime(t, "what follows", 200*time.Millisecond, func() {
		if st.Connected() {
			t.Error("/health still says connected")
		}
		for _, target := range routes {
			ask(t, st, target, "")
		}
		st.Save(t.Context(), Turn{Role: "user", Content: "x"})
	})
	p.set(false)
	skip.Store(int64(pingEvery))
	inTime(t, "the return", 5*time.Second, func() {
		if !st.Connected() {
			t.Error("not connected again")
		}
		for _, target := range routes {
			if status, body := ask(t, st, target, ""); status != http.StatusOK || strings.Contains(body, "not connected") {
				t.Errorf("%s, back: %d %s", target, status, body)
			}
		}
	})
}

// TestWell_ASlowStatementIsCancelled, and the server that said so is not lost.
func TestWell_ASlowStatementIsCancelled(t *testing.T) {
	st := open(t, livePort(t), time.Second)
	inTime(t, "a slow statement", 3*time.Second, func() {
		if err := st.zhen.exec(t.Context(), "sleep", time.Second, `SELECT pg_sleep(20)`); !errors.Is(err, errAway) {
			t.Errorf("%v", err)
		}
	})
	inTime(t, "after it", time.Second, func() {
		if !st.Connected() {
			t.Error("a server that cancelled a statement is taken for a silent one")
		}
	})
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

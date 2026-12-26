// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"unheaded/pkg/zhenagent"
)

// The board against a throwaway PostgreSQL and other writers at the same
// time. Runs only under scripts/well/test-board-writers.sh, which sets the
// DSNs (never port 5432): the board as app_kanban, the worker as app_zhen.

func wellDSN(t *testing.T, env string) *sql.DB {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skip(env + " not set (run scripts/well/test-board-writers.sh)")
	}
	if strings.Contains(dsn, ":5432") {
		t.Fatal(env + " names port 5432, the live Well's: refusing")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// wellBoard is a kanban-app of its own on the throwaway Well.
func wellBoard(t *testing.T) *Server {
	t.Helper()
	st, err := NewPgStore(wellDSN(t, "WELL_TEST_KANBAN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	g := newWellGate()
	g.attach(st)
	s := newServerOnGate(Config{}, g)
	t.Cleanup(s.cancel)
	s.sync = s.newWellSync(50 * time.Millisecond)
	return s
}

func sqlDo(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), q, args...); err != nil {
		t.Error(err)
	}
}

// Two boards and an SQL writer change one card at once, 60 times each. Every
// change must be in the card at the end: with whole cards saved from memory
// most were lost.
func TestBoardWriters_TwoBoardsAndSQLRace(t *testing.T) {
	db := wellDSN(t, "WELL_TEST_KANBAN_DSN")
	sqlDo(t, db, `INSERT INTO kanban_tasks (id, title, description, owner) VALUES ('race', 'T', 'D', 'stevie')`)
	const each = 60
	var conflicts atomic.Int32
	var wg sync.WaitGroup
	for _, mark := range []string{"a", "b"} {
		s := wellBoard(t)
		wg.Go(func() {
			for n := 0; n < each; {
				_, m := call(s, "GET", "/api/v1/tasks/race", "")
				title, _ := m["title"].(string)
				body, _ := json.Marshal(map[string]any{"title": title + mark, "updated_at": m["updated_at"]})
				switch code, m := call(s, "PUT", "/api/v1/tasks/race", string(body)); code {
				case http.StatusOK:
					n++
				case http.StatusConflict:
					conflicts.Add(1)
				default:
					t.Errorf("PUT: %d %v", code, m)
					return
				}
			}
		})
	}
	wg.Go(func() {
		for range each {
			sqlDo(t, db, `UPDATE kanban_tasks SET description = description || 'x' WHERE id = 'race'`)
			time.Sleep(time.Millisecond)
		}
	})
	wg.Wait()
	var title, desc, owner string
	if err := db.QueryRow(`SELECT title, description, owner FROM kanban_tasks WHERE id = 'race'`).Scan(&title, &desc, &owner); err != nil {
		t.Fatal(err)
	}
	a, b, x := strings.Count(title, "a"), strings.Count(title, "b"), strings.Count(desc, "x")
	if a != each || b != each || x != each || owner != "stevie" {
		t.Errorf("changes in the card: %d, %d and %d of %d each", a, b, x, each)
	}
	if conflicts.Load() == 0 {
		t.Error("no write was ever refused: the writers did not race")
	}
	t.Logf("%d saves, %d refused and made again", 2*each, conflicts.Load())
}

// A card deleted while the page saves it stays deleted, whichever was first.
func TestBoardWriters_ADeleteWins(t *testing.T) {
	db, s := wellDSN(t, "WELL_TEST_KANBAN_DSN"), wellBoard(t)
	for i := range 40 {
		id := fmt.Sprintf("gone-%d", i)
		sqlDo(t, db, `INSERT INTO kanban_tasks (id, title) VALUES ($1, 't')`, id)
		_, m := call(s, "GET", "/api/v1/tasks/"+id, "")
		seen := fmt.Sprint(m["updated_at"])
		var wg sync.WaitGroup
		wg.Go(func() { sqlDo(t, db, `UPDATE kanban_tasks SET deleted_at = now() WHERE id = $1`, id) })
		wg.Go(func() {
			code, _ := call(s, "PUT", "/api/v1/tasks/"+id, `{"title":"late","updated_at":"`+seen+`"}`)
			if code != 200 && code != 409 {
				t.Errorf("PUT: %d", code)
			}
		})
		wg.Wait()
	}
	var alive int
	if err := db.QueryRow(`SELECT count(*) FROM kanban_tasks WHERE id LIKE 'gone-%' AND deleted_at IS NULL`).Scan(&alive); err != nil || alive != 0 {
		t.Errorf("%d deleted cards came back (%v)", alive, err)
	}

	// Create, delete and restore through the board's own statements.
	if code, _ := call(s, "POST", "/api/v1/tasks", `{"id":"gone-1","title":"again","status":"todo"}`); code != 409 {
		t.Errorf("create over a deleted card: %d, want 409", code)
	}
	_, m := call(s, "GET", "/api/v1/tasks/deleted", "")
	var seen string
	for _, c := range m["tasks"].([]any) {
		if c := c.(map[string]any); c["id"] == "gone-1" {
			seen = strings.ReplaceAll(c["updated_at"].(string), "+", "%2B")
		}
	}
	if code, m := call(s, "POST", "/api/v1/tasks/gone-1/restore?updated_at="+seen, ""); code != 200 {
		t.Errorf("restore: %d %v", code, m)
	}
	if code, m := call(s, "POST", "/api/v1/tasks/gone-1/restore?updated_at="+seen, ""); code != 409 {
		t.Errorf("a second restore: %d %v, want 409", code, m)
	}
	code, m := call(s, "POST", "/api/v1/tasks", `{"id":"made","title":"new","status":"todo"}`)
	made, _ := m["task"].(map[string]any)
	if code != 201 || made["guid"] == "" || made["guid"] == nil {
		t.Fatalf("create: %d %v", code, m)
	}
	q := "?updated_at=" + strings.ReplaceAll(fmt.Sprint(made["updated_at"]), "+", "%2B")
	if code, m := call(s, "DELETE", "/api/v1/tasks/made"+q, ""); code != 200 {
		t.Errorf("delete: %d %v", code, m)
	}
	if code, m := call(s, "DELETE", "/api/v1/tasks/made"+q, ""); code != 409 || m["reason"] != "deleted" {
		t.Errorf("a second delete: %d %v, want 409 deleted", code, m)
	}
}

// Each condition of a delete, a restore and an edit is in the statement: a
// request that meets the card in another state writes nothing.
func TestBoardWriters_EachConditionHolds(t *testing.T) {
	db, s := wellDSN(t, "WELL_TEST_KANBAN_DSN"), wellBoard(t)
	type row struct {
		title, updated    string
		deleted, archived bool
	}
	get := func(id string) (r row) {
		t.Helper()
		if err := db.QueryRow(`SELECT title, updated_at::text, deleted_at IS NOT NULL, archived_at IS NOT NULL FROM kanban_tasks WHERE id = $1`, id).
			Scan(&r.title, &r.updated, &r.deleted, &r.archived); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, tc := range []struct {
		name, state, method, path, reason string
		stale                             bool
	}{
		{"delete of a card changed since", "", "DELETE", "", "changed", true},
		{"delete of an archived card", "archived_at = now()", "DELETE", "", "archived", false},
		{"restore of a deleted card changed since", "deleted_at = now()", "POST", "/restore", "deleted", true},
		{"restore of an archived card changed since", "archived_at = now()", "POST", "/restore", "archived", true},
		{"restore of a card on the board", "", "POST", "/restore", "changed", false},
		{"edit of an archived card", "archived_at = now()", "PUT", "", "archived", false},
		{"edit of a deleted card", "deleted_at = now()", "PUT", "", "deleted", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "cond-" + zhenagent.NewRunID()
			sqlDo(t, db, `INSERT INTO kanban_tasks (id, title) VALUES ($1, 't')`, id)
			if tc.state != "" {
				sqlDo(t, db, `UPDATE kanban_tasks SET `+tc.state+` WHERE id = $1`, id)
			}
			card, err := s.store.GetTask(id)
			if err != nil {
				t.Fatal(err)
			}
			if tc.stale {
				sqlDo(t, db, `UPDATE kanban_tasks SET title = 'theirs' WHERE id = $1`, id)
			}
			before := get(id)
			path, body := "/api/v1/tasks/"+id+tc.path+"?"+seenQuery(card.UpdatedAt), ""
			if tc.method == "PUT" {
				path, body = "/api/v1/tasks/"+id, `{"title":"mine","updated_at":"`+at(*card)+`"}`
			}
			code, m := call(s, tc.method, path, body)
			if code != http.StatusConflict || m["reason"] != tc.reason {
				t.Errorf("%d %v, want 409 %s", code, m, tc.reason)
			}
			if now := get(id); now != before {
				t.Errorf("it wrote: %+v, was %+v", now, before)
			}
		})
	}
}

// The worker's claim and the page's save on one card: the page is told, the
// claim stays; and the worker leaves a card a person took.
func TestBoardWriters_TheWorkerAndThePage(t *testing.T) {
	db, s := wellDSN(t, "WELL_TEST_KANBAN_DSN"), wellBoard(t)
	worker := zhenagent.SQLStore{Board: wellDSN(t, "WELL_TEST_APP_DSN"), Runs: wellDSN(t, "WELL_TEST_ZHEN_DSN")}
	ctx := context.Background()
	sqlDo(t, db, `INSERT INTO kanban_tasks (id, title, type, owner) VALUES ('work', 'w', 'task', 'zhen')`)
	sqlDo(t, db, `INSERT INTO kanban_zhen_optin (card_id, card_sha256, opted_in_by) VALUES ('work', $1, 'stevie')`, zhenagent.CardSHA256("w", ""))
	s.sync.step(ctx)
	_, shown := call(s, "GET", "/api/v1/tasks/work", "")
	if err := worker.Claim(ctx, zhenagent.Run{ID: zhenagent.NewRunID(), CardID: "work", Mode: zhenagent.ModeOvernight, Family: "repo-task",
		Branch: "zhen/work", BaseCommit: strings.Repeat("a", 40)}); err != nil {
		t.Fatal(err)
	}
	code, m := call(s, "PUT", "/api/v1/tasks/work", fmt.Sprintf(`{"description":"more","updated_at":"%s"}`, shown["updated_at"]))
	now, _ := m["task"].(map[string]any)
	if code != 409 || now["status"] != "in-progress" {
		t.Fatalf("a save on a card the worker claimed: %d %v", code, m)
	}
	code, m = call(s, "PUT", "/api/v1/tasks/work", fmt.Sprintf(`{"owner":"stevie","updated_at":"%s"}`, now["updated_at"]))
	if code != 200 {
		t.Fatalf("taking the card: %d %v", code, m)
	}
	if err := worker.MoveCard(ctx, zhenagent.Card{ID: "work", Owner: "zhen"}, "review", 90, nil); err != zhenagent.ErrCardChanged {
		t.Errorf("the worker's move of a card a person took: %v, want ErrCardChanged", err)
	}
	if _, m = call(s, "GET", "/api/v1/tasks/work", ""); m["status"] != "in-progress" || m["owner"] != "stevie" {
		t.Errorf("card = %v", m)
	}
}

// Every kind of change by others changes the digest; an unchanged table does
// not. One of them moves updated_at backwards: a transaction that began
// before the newest change and ended after it.
func TestBoardWriters_TheDigestSeesEveryChange(t *testing.T) {
	db := wellDSN(t, "WELL_TEST_KANBAN_DSN")
	st, err := NewPgStore(wellDSN(t, "WELL_TEST_KANBAN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	last := ""
	changed := func(what string, want bool) {
		t.Helper()
		d, err := st.Digest(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if (d != last) != want {
			t.Errorf("%s: digest changed %v, want %v", what, d != last, want)
		}
		last = d
	}
	changed("the first", true)
	changed("nothing", false)
	sqlDo(t, db, `INSERT INTO kanban_tasks (id, title) VALUES ('dig-1', 't'), ('dig-2', 't')`)
	changed("an insert", true)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT now()`); err != nil {
		t.Fatal(err)
	}
	sqlDo(t, db, `UPDATE kanban_tasks SET title = 'newer' WHERE id = 'dig-1'`)
	changed("an update", true)
	before, _, err := st.NewestChange(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE kanban_tasks SET title = 'older' WHERE id = 'dig-2'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := st.NewestChange(ctx); !after.Equal(before) {
		t.Fatal("the older transaction moved MAX(updated_at): this case tests nothing")
	}
	changed("an update by an older transaction", true)
	sqlDo(t, db, `UPDATE kanban_tasks SET commits = '[{"hash":"x"}]' WHERE id = 'dig-1'`)
	changed("a linked commit", true)
	sqlDo(t, db, `DELETE FROM kanban_tasks WHERE id = 'dig-1'`)
	changed("a hard delete", true)
	changed("nothing again", false)
}

// Ten open pages, a change by SQL: each is told within seconds, and the ten
// cost the Well no more than one.
func TestBoardWriters_TenPagesOneQuestion(t *testing.T) {
	db, s := wellDSN(t, "WELL_TEST_KANBAN_DSN"), wellBoard(t)
	sqlDo(t, db, `INSERT INTO kanban_tasks (id, title) VALUES ('seen', 't')`)
	s.sync.every = 500 * time.Millisecond
	s.sync.step(s.ctx)
	pages := make([]*told, 10)
	for i := range pages {
		pages[i] = openPage(s)
	}
	start := time.Now()
	go s.sync.run(s.ctx)
	sqlDo(t, db, `UPDATE kanban_tasks SET status = 'done' WHERE id = 'seen'`)
	for i, p := range pages {
		select {
		case msg := <-p.ch:
			if !strings.Contains(string(msg), `"done"`) {
				t.Errorf("page %d: %s", i, msg)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("page %d was not told", i)
		}
	}
	t.Logf("ten pages told after %s", time.Since(start).Round(time.Millisecond))
	time.Sleep(2 * time.Second)
	s.sync.mu.Lock()
	asked := s.sync.asked
	s.sync.mu.Unlock()
	if most := int(time.Since(start)/s.sync.every) + 3; asked > most {
		t.Errorf("%d questions in %s with ten pages, want at most %d", asked, time.Since(start), most)
	}
}

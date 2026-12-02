// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package main

// Runs only under scripts/well/test-zhen-confirm.sh, against a throwaway
// server, as app_zhen on unheaded_zhen (WELL_TEST_ZHEN_DSN). Never the real
// Well.

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge"
	"unheaded/pkg/zhenapproval"
	"unheaded/pkg/zhenapproval/approvaltest"
)

func TestWellConfirmExecutor_RoundTrip(t *testing.T) {
	dsn, xdsn := os.Getenv("WELL_TEST_ZHEN_DSN"), os.Getenv("WELL_TEST_ZHEN_EXEC_DSN")
	if dsn == "" || xdsn == "" {
		t.Skip("WELL_TEST_ZHEN_DSN or WELL_TEST_ZHEN_EXEC_DSN unset (run scripts/well/test-zhen-confirm.sh)")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	xdb, err := sql.Open("postgres", xdsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = xdb.Close() })
	ctx := context.Background()
	// Review 2026-12-02, L1: the executor runs only as its own login, and
	// Zhen's login can neither claim nor end a signed row.
	if err := checkLogin(ctx, db, ExecRole); err == nil {
		t.Fatal("app_zhen passed as the executor's login")
	}
	if err := checkLogin(ctx, xdb, ExecRole); err != nil {
		t.Fatal(err)
	}
	q := claudebridge.SQLConfirmQueue{DB: db}   // Zhen: queues, approves
	xq := claudebridge.SQLConfirmQueue{DB: xdb} // the executor: claims, ends
	r := newExecRig(t)
	r.x.store = xq
	champ, err := champion.New(champion.Config{ProjectRoot: r.root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	prov, err := champion.NewToolProvider(champ, "test")
	if err != nil {
		t.Fatal(err)
	}
	qc := &claudebridge.QueueConfirmer{Champion: champ, Queue: q, Source: "zhen-agentd"}
	queue := func(name string) claudebridge.QueuedCall {
		t.Helper()
		out := qc.Confirm(ctx, claudebridge.ConfirmRequest{Tool: "write_file", EmittedBy: "llama/m", Provider: prov,
			Args: map[string]any{"path": filepath.Join(r.root, name), "content": "é 1e3\n"}})
		if out.Decision != "queued" {
			t.Fatalf("%+v", out)
		}
		row, err := q.Get(ctx, out.QueueID)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	// Signed, read back through the Well, verified and run, once.
	row := queue("a.txt")
	at := time.Now().UTC().Truncate(time.Microsecond)
	sc := claudebridge.SignedCall{QueuedCall: row, SignedAt: at}
	sc.DecidedBy = "stevie@test"
	sig, err := zhenapproval.Sign(r.sign, approvalOf(sc, testDeployment))
	if err != nil {
		t.Fatal(err)
	}
	if err := q.ApproveSigned(ctx, row.ID, "stevie@test", sig, r.touch(sc, approvaltest.Touch|approvaltest.PIN), at); err != nil {
		t.Fatal(err)
	}
	if err := q.Claim(ctx, row.ID); err == nil {
		t.Fatal("app_zhen claimed a signed row")
	}
	if err := q.Finish(ctx, row.ID, "executed"); err == nil {
		t.Fatal("app_zhen said a signed row ran")
	}
	r.x.tick(ctx)
	if b, err := os.ReadFile(filepath.Join(r.root, "a.txt")); err != nil || string(b) != "é 1e3\n" {
		t.Fatalf("%q %v\n%s", b, err, r.log)
	}
	if got, _ := q.Get(ctx, row.ID); got.Status != "executed" {
		t.Fatal(got.Status)
	}
	if err := xq.Claim(ctx, row.ID); err != claudebridge.ErrNotPending {
		t.Fatalf("claimed twice: %v", err)
	}
	// What a stolen app_zhen login can do: approve with a signature it made up.
	forged := queue("b.txt")
	if err := q.ApproveSigned(ctx, forged.ID, "stevie@test", sig, r.touch(sc, approvaltest.Touch|approvaltest.PIN), at); err != nil {
		t.Fatal(err)
	}
	r.x.tick(ctx)
	if _, err := os.Stat(filepath.Join(r.root, "b.txt")); err == nil {
		t.Fatal("a forged approval ran")
	}
	if got, _ := q.Get(ctx, forged.ID); got.Status != "refused" { // kept apart from a failed run (review 2026-12-02, M1)
		t.Fatal(got.Status)
	}
	// An unsigned approval is left for the person's own command.
	plain := queue("c.txt")
	if err := q.Decide(ctx, plain.ID, "approved", "stevie@test"); err != nil {
		t.Fatal(err)
	}
	r.x.tick(ctx)
	if got, _ := q.Get(ctx, plain.ID); got.Status != "approved" {
		t.Fatal(got.Status)
	}
}

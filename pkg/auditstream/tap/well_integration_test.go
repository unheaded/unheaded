// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build wellint

package tap

// Runs only under scripts/well/test-audit-stream.sh, against a throwaway server
// bootstrapped from db/migrations. Never the Well.
//
//	WELL_TEST_CHAIN_ADDER     unheaded_ops as audit_writer
//	WELL_TEST_CHAIN_READER    unheaded_ops as audit_verifier

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"unheaded/pkg/audit"
	"unheaded/pkg/audit/chain"
	"unheaded/pkg/audit/storage"
)

func TestWell_EveryRowOnceAndWhole(t *testing.T) {
	open := func(env string) *sql.DB {
		dsn := os.Getenv(env)
		if dsn == "" {
			t.Fatalf("%s is not set (scripts/well/test-audit-stream.sh)", env)
		}
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	adder, reader := open("WELL_TEST_CHAIN_ADDER"), open("WELL_TEST_CHAIN_READER")
	adder.SetMaxOpenConns(4)
	reader.SetMaxOpenConns(1)
	ds, err := storage.NewDatabaseStorage(adder, "")
	if err != nil {
		t.Fatal(err)
	}
	s := &sink{}
	stop := running(t, &AuditEvents{Rows: WellRows(reader), Poll: 5 * time.Millisecond}, s)
	const writers, each = 8, 40
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				if err := ds.Store(context.Background(), &audit.AuditEvent{ID: fmt.Sprintf("w%d-%d", w, i), Timestamp: time.Now(), Type: audit.EventTypeAuthorization, Severity: audit.SeverityInfo,
					Action: "tool_call", Outcome: audit.OutcomeSuccess, Source: &audit.Source{Service: "zhen-agentd"}, Actor: &audit.Actor{ID: "claude-api/m", Type: "model"}, Details: map[string]any{"n": 1.5, "reason": "é"}}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	eventually(t, "every row", func() bool { return len(s.all()) >= writers*each })
	_ = stop()
	for i, r := range s.all() {
		var row chain.Row
		if err := json.Unmarshal(r.Data, &row); err != nil {
			t.Fatal(err)
		}
		if h, err := row.ComputeV2(); err != nil || h != *row.ChainHash || *row.Seq != int64(i+1) {
			t.Fatalf("line %d is row %d and does not give its hash: %v", i+1, *row.Seq, err)
		}
	}

	// Details no line can hold stay in the server.
	was := maxDetails
	defer func() { maxDetails = was }()
	maxDetails = 10
	got, err := WellRows(reader)(context.Background(), 1, 3)
	if err != nil || len(got) != 3 || got[0].Details != "" {
		t.Fatalf("%d rows, %v", len(got), err)
	}
	if r, err := rowRecord(got[0]); err != nil || !strings.HasPrefix(string(r.Data), `{"withheld":"it is too long","chain_seq":1,`) {
		t.Errorf("%s %v", r.Data, err)
	}
}

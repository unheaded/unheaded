//go:build well

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// `tyrin check` against a real PostgreSQL: a throwaway cluster, never the
// live Well. Set TYRIN_TEST_DSN as for the wellstore tests (a superuser's
// lib/pq URL on a loopback address). The test sets tyrin_svc's password, a
// cluster-wide role, so run it with -p 1 beside the wellstore tests:
//
//	go test -p 1 -tags well ./cmd/tyrin/ ./cmd/tyrin/internal/wellstore/
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"unheaded/cmd/tyrin/internal/verdict"
	"unheaded/cmd/tyrin/internal/wellstore"
)

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// The gate uses the Well when it answers, and names the seed fallback when
// it does not: with the real reader, the real login and the real schema.
func TestCheckAgainstARealWell(t *testing.T) {
	admin := os.Getenv("TYRIN_TEST_DSN")
	if admin == "" {
		t.Skip("TYRIN_TEST_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	// Never the live Well: this test sets the password of tyrin_svc, a
	// cluster-wide role, and the live service logs in with it. A throwaway
	// server is on a port docker picked, the live one on 5432.
	if p := u.Port(); p == "" || p == "5432" {
		t.Fatalf("TYRIN_TEST_DSN names port %q, the live Well's: give this test a throwaway server (scripts/well/test-tyrin-audit.sh starts one)", p)
	}
	adb, err := sql.Open("postgres", admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { adb.Close() }) // after the drop below: cleanups run last first
	name := "tyrin_gate_" + randHex(t, 6)
	if _, err := adb.ExecContext(ctx, "CREATE DATABASE "+pq.QuoteIdentifier(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := adb.ExecContext(c, "DROP DATABASE "+pq.QuoteIdentifier(name)+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	du := *u
	du.Path = "/" + name
	db, err := sql.Open("postgres", du.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, f := range []string{"065_tyrin_roles.sql", "066_config_tyrin.sql", "075_config_tyrin_verdict_audit.sql"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "db", "migrations", f))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, strings.ReplaceAll(string(b), "DATABASE unheaded_config", "DATABASE "+pq.QuoteIdentifier(name))); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	pass := randHex(t, 16)
	if _, err := db.ExecContext(ctx, "ALTER ROLE tyrin_svc PASSWORD "+pq.QuoteLiteral(pass)); err != nil {
		t.Fatal(err)
	}

	// The service's own start: catalog and seed in, then one verdict moves
	// on from the seed (toml: cut -> keep).
	cat, err := verdict.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	st, err := wellstore.Open(ctx, db, cat)
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := st.RecordAs(verdict.Event{ID: seedCut, V: verdict.VerdictKeep, Note: "it", By: "it", At: time.Now()}, verdict.Origin{Method: "session"}); err != nil || !changed {
		t.Fatalf("record: %v %v", changed, err)
	}
	rows := func() (n int) {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM tyrin.verdict`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := rows()

	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WELL_HOST", host)
	t.Setenv("WELL_PORT", port)
	t.Setenv("WELL_SSLROOTCERT", "")
	t.Setenv("WELL_MAX_OPEN_CONNS", "")
	t.Setenv("TYRIN_WELL_USER", "tyrin_svc")
	t.Setenv("TYRIN_WELL_DB", name)
	t.Setenv("TYRIN_WELL_SSLMODE", "disable") // a loopback throwaway; the default stays verify-full
	t.Setenv("TYRIN_WELL_PASSWORD", pass)
	// This test, and no other, uses the binary's own reader: the address
	// above is the throwaway server's.
	stubWell(t, false, readWell)
	wellConfigured = wellPasswordSet
	dir := checkout(t)

	// The Well answers: its verdict decides (keep), where the seed says cut.
	code, out, errs := check(t, "-root", dir)
	if code != 0 || out != "" || !strings.Contains(errs, "verdicts from the Well (32 verdicts, seq ") || strings.Contains(errs, "seed") {
		t.Fatalf("the Well answers: code %d, stdout %q, stderr %q", code, out, errs)
	}
	if rows() != before {
		t.Fatal("the gate wrote to the Well")
	}

	// A wrong password: the seed, said so, and the password is not printed.
	t.Setenv("TYRIN_WELL_PASSWORD", "wrong-"+pass)
	code, out, errs = check(t, "-root", dir)
	if code != 1 || !strings.Contains(out, seedCut) || !strings.Contains(errs, "verdicts from the seed built into the binary") || !strings.Contains(errs, "the Well was not read") {
		t.Fatalf("wrong password: code %d, stdout %q, stderr %q", code, out, errs)
	}
	if strings.Contains(errs, pass) {
		t.Fatalf("stderr holds the password: %q", errs)
	}

	// Nothing listens there: the seed, said so.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closed, _ := net.SplitHostPort(l.Addr().String())
	_ = l.Close()
	t.Setenv("TYRIN_WELL_PASSWORD", pass)
	t.Setenv("WELL_PORT", closed)
	code, out, errs = check(t, "-root", dir)
	if code != 1 || !strings.Contains(out, seedCut) || !strings.Contains(errs, "verdicts from the seed built into the binary") || !strings.Contains(errs, "the Well was not read") {
		t.Fatalf("no Well: code %d, stdout %q, stderr %q", code, out, errs)
	}

	// A Well whose certificate would not be checked is not read either
	// (verify-full is the default; require to another host is refused).
	t.Setenv("WELL_PORT", port)
	t.Setenv("WELL_HOST", "well.example.test")
	t.Setenv("TYRIN_WELL_SSLMODE", "require")
	code, _, errs = check(t, "-root", dir)
	if code != 1 || !strings.Contains(errs, "verdicts from the seed built into the binary") || !strings.Contains(errs, "does not verify the server") {
		t.Fatalf("unverified TLS: code %d, stderr %q", code, errs)
	}
}

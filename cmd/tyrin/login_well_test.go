//go:build wellint

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Tyrin's login with its sessions in a real PostgreSQL: a throwaway server
// with migrations 055, 056 and 076, never the live Well.
// scripts/well/test-bff-front-roles.sh --with-go starts one and sets:
//
//	WELL_TEST_FRONT_PORT           the throwaway server's port on 127.0.0.1
//	WELL_TEST_BFF_TYRIN_PASSWORD   bff_tyrin's password there
//	WELL_TEST_SESSION_ADMIN_DSN    app_auth's lib/pq URL (unheaded session)
package main

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq" // PostgreSQL driver

	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
	"unheaded/pkg/bff/sessions"
)

// The configured path, end to end: AUTH_SESSION_STORE=well in Tyrin's
// environment, logged in to the Well as bff_tyrin. A session outlives the
// process that made it, ends on a revocation from the command line's side,
// and ends on logout.
func TestLoginFront_SessionsInTheWellSurviveARestart(t *testing.T) {
	port, pw, adminDSN := os.Getenv("WELL_TEST_FRONT_PORT"), os.Getenv("WELL_TEST_BFF_TYRIN_PASSWORD"), os.Getenv("WELL_TEST_SESSION_ADMIN_DSN")
	if port == "" || pw == "" || adminDSN == "" {
		t.Skip("WELL_TEST_FRONT_PORT, WELL_TEST_BFF_TYRIN_PASSWORD or WELL_TEST_SESSION_ADMIN_DSN not set (scripts/well/test-bff-front-roles.sh --with-go)")
	}
	// The live Well listens on 5432; a throwaway server on a port docker picked.
	if port == "5432" {
		t.Fatal("WELL_TEST_FRONT_PORT is 5432, the live Well's: give this test a throwaway server")
	}
	noWell(t)
	t.Setenv("WELL_PORT", port)
	t.Setenv("AUTH_SESSION_WELL_PASSWORD", pw)
	t.Setenv("AUTH_SESSION_WELL_SSLMODE", "disable") // loopback only: pkg/database admits it for this host alone
	t.Setenv(bff.EnvSessionStore, bff.SessionStoreWell)
	is := bfftest.NewIssuer(t, serviceName)
	userPW := is.AddUser(t, "dev", "operator")
	t.Setenv("AUTH_ISSUER_URL", is.URL)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	adb, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer adb.Close()
	admin, err := sessions.NewWellAdmin(ctx, adb)
	if err != nil {
		t.Fatal(err)
	}
	// Earlier runs' rows on this throwaway server are not this run's.
	if _, err := admin.RevokeSubject(ctx, "dev", serviceName, time.Now(), sessions.CLIActor("test-setup")); err != nil {
		t.Fatal(err)
	}

	first := startLogin(t)
	cookie, maxAge := first.logIn("dev", userPW)
	if maxAge != 0 {
		t.Fatalf("a session kept in the Well has a cookie with Max-Age %d: the server ends it, not the browser", maxAge)
	}
	if !first.loggedIn(cookie) {
		t.Fatal("a fresh login is not accepted")
	}
	rows, err := admin.List(ctx, sessions.Filter{Subject: "dev", Front: serviceName})
	if err != nil || len(rows) != 1 || rows[0].Front != "tyrin" || rows[0].KeyHash != sessions.KeyHash(cookie.Value) {
		t.Fatalf("the Well's record of the login: %+v %v", rows, err)
	}
	first.b.Close() // the process ends

	second := startLogin(t)
	if !second.loggedIn(cookie) {
		t.Fatal("the session did not survive a restart of Tyrin")
	}
	// The issuer's token is not what keeps it: its key can go.
	is.RotateKey(t)
	if !second.loggedIn(cookie) {
		t.Fatal("the session ended with the issuer's key")
	}

	// unheaded session revoke: refused on the next request.
	if _, err := admin.Revoke(ctx, rows[0].ID(), time.Now(), sessions.CLIActor("tester")); err != nil {
		t.Fatal(err)
	}
	if second.loggedIn(cookie) {
		t.Fatal("a revoked session is still accepted")
	}

	// Logout ends the row, not only the cookie: a third process refuses it.
	cookie, _ = second.logIn("dev", userPW)
	if rec := second.do(http.MethodPost, "/auth/logout", "", cookie); rec.Code != http.StatusNoContent {
		t.Fatalf("logout: %d %s", rec.Code, rec.Body)
	}
	second.b.Close()
	if startLogin(t).loggedIn(cookie) {
		t.Fatal("a logged-out session is accepted after a restart")
	}
	all, err := admin.List(ctx, sessions.Filter{Subject: "dev", Front: serviceName, Revoked: true})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]bool{}
	for _, s := range all {
		by[s.RevokedBy] = true
	}
	if !by[sessions.ByLogout] || !by["cli:tester"] {
		t.Fatalf("what ended the sessions, by the Well's rows: %v", by)
	}
}

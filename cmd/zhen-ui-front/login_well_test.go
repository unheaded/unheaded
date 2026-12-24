//go:build wellint

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// The front's login with its sessions in a real PostgreSQL: a throwaway
// server with migrations 055, 056 and 076, never the live Well.
// scripts/well/test-bff-front-roles.sh --with-go starts one and sets:
//
//	WELL_TEST_FRONT_PORT                   the throwaway server's port on 127.0.0.1
//	WELL_TEST_BFF_ZHEN_UI_FRONT_PASSWORD   bff_zhen_ui_front's password there
//	WELL_TEST_SESSION_ADMIN_DSN            app_auth's lib/pq URL (unheaded session)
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
	"unheaded/pkg/bff/sessions"
)

// The configured path, end to end: AUTH_ISSUER_URL and
// AUTH_SESSION_STORE=well in the front's environment, logged in to the Well
// as bff_zhen_ui_front. The app behind a second front (a restart) is told
// the same person on the cookie the first one gave; a revocation and a
// logout end that.
func TestLogin_SessionsInTheWellSurviveARestart(t *testing.T) {
	port, pw, adminDSN := os.Getenv("WELL_TEST_FRONT_PORT"), os.Getenv("WELL_TEST_BFF_ZHEN_UI_FRONT_PASSWORD"), os.Getenv("WELL_TEST_SESSION_ADMIN_DSN")
	if port == "" || pw == "" || adminDSN == "" {
		t.Skip("WELL_TEST_FRONT_PORT, WELL_TEST_BFF_ZHEN_UI_FRONT_PASSWORD or WELL_TEST_SESSION_ADMIN_DSN not set (scripts/well/test-bff-front-roles.sh --with-go)")
	}
	// The live Well listens on 5432; a throwaway server on a port docker picked.
	if port == "5432" {
		t.Fatal("WELL_TEST_FRONT_PORT is 5432, the live Well's: give this test a throwaway server")
	}
	w := newLoginWorld(t)
	for _, k := range []string{"AUTH_BFF_DEV_PLAINTEXT", bff.EnvSessionIdle, bff.EnvSessionMaxAge, bff.EnvClientUserLoginFailures, bff.EnvClientLoginFailures, bff.EnvFlow} {
		t.Setenv(k, "")
	}
	t.Setenv("WELL_HOST", "127.0.0.1")
	t.Setenv("WELL_PORT", port)
	t.Setenv("AUTH_SESSION_WELL_PASSWORD", pw)
	t.Setenv("AUTH_SESSION_WELL_SSLMODE", "disable") // loopback only: pkg/database admits it for this host alone
	t.Setenv(bff.EnvSessionStore, bff.SessionStoreWell)
	t.Setenv("AUTH_ISSUER_URL", w.issuer.URL)
	t.Setenv("AUTH_KEY_FILE", w.keyFile())
	t.Setenv(envAgentdURL, w.daemon.srv.URL)
	userPW := w.issuer.AddUser(t, "dev", "operator")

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

	app := startApp(t, 0o600)
	start := func() (*testFront, *login) {
		t.Helper()
		lg, err := loginFromEnv()
		if err != nil || lg == nil {
			t.Fatalf("loginFromEnv: %v %v", lg, err)
		}
		t.Cleanup(lg.close)
		return startFrontWithLogin(t, app.socket, lg), lg
	}
	told := func(f *testFront, cookie *http.Cookie) string {
		t.Helper()
		f.call(t, http.MethodGet, "/api/v1/stats", "", cookie, nil)
		return who(t, app)
	}

	first, firstLogin := start()
	cookie := first.logIn(t, "dev", userPW)
	if told(first, cookie) != "dev" {
		t.Fatal("a fresh login is not forwarded")
	}
	rows, err := admin.List(ctx, sessions.Filter{Subject: "dev", Front: serviceName})
	if err != nil || len(rows) != 1 || rows[0].Front != "zhen-ui-front" || rows[0].KeyHash != sessions.KeyHash(cookie.Value) {
		t.Fatalf("the Well's record of the login: %+v %v", rows, err)
	}
	firstLogin.close() // the process ends

	second, secondLogin := start()
	if told(second, cookie) != "dev" {
		t.Fatal("the session did not survive a restart of the front")
	}
	w.issuer.RotateKey(t)
	if told(second, cookie) != "dev" {
		t.Fatal("the session ended with the issuer's key")
	}

	// unheaded session revoke: nobody on the next request.
	if _, err := admin.Revoke(ctx, rows[0].ID(), time.Now(), sessions.CLIActor("tester")); err != nil {
		t.Fatal(err)
	}
	if got := told(second, cookie); got != "" {
		t.Fatalf("after a revocation the app was told %q", got)
	}

	// Logout ends the row, not only the cookie: a third front refuses it.
	cookie = second.logIn(t, "dev", userPW)
	if r := second.call(t, http.MethodPost, "/auth/logout", "", cookie, xrw); r.status != http.StatusNoContent {
		t.Fatalf("logout: %d %s", r.status, r.body)
	}
	secondLogin.close()
	third, _ := start()
	if got := told(third, cookie); got != "" {
		t.Fatalf("after a logout and a restart the app was told %q", got)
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

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/bff"
	"unheaded/pkg/httputil"
)

func roadApp(t *testing.T) *app {
	return newApp(t, func(c *bff.Config) { c.Proxies, _ = httputil.ParseTrustedProxies("172.28.1.9") })
}

func TestRoad_SignInUndeclaredBehindDeclared(t *testing.T) {
	a := roadApp(t)
	pw := a.is.AddUser(t, "stevie", "operator")
	rec := a.do("POST", "/auth/login", loginBody("stevie", pw), withXRW(), fromAddr("172.28.1.9:1"),
		withHeader("X-Forwarded-For", "203.0.113.9, 172.28.1.1"), withHeader("CF-Connecting-IP", "203.0.113.9"))
	if rec.Code != 403 {
		t.Errorf("signed in through a tunnel in front of the declared proxy: %d", rec.Code)
	}
}

// One failing client behind a declared proxy, then another person.
func TestRoad_OneClientLocksOutTheProxy(t *testing.T) {
	a := roadApp(t)
	pw := a.is.AddUser(t, "stevie", "operator")
	for i := 0; i < 40; i++ {
		a.do("POST", "/auth/login", loginBody("stevie", "wrong"), withXRW(), fromAddr("172.28.1.9:1"), withHeader("X-Forwarded-For", "203.0.113.66"))
	}
	if rec := a.do("POST", "/auth/login", loginBody("stevie", pw), withXRW(), fromAddr("172.28.1.9:1"), withHeader("X-Forwarded-For", "198.51.100.7")); rec.Code != 200 {
		t.Errorf("another client's login behind the declared proxy: %d", rec.Code)
	}
}

func TestRoad_EverySignInRoute(t *testing.T) {
	a := roadApp(t)
	for _, m := range []string{"GET", "POST", "PUT", "HEAD", "OPTIONS"} {
		for _, p := range []string{"/auth/login", "/auth/mfa", "/auth/keys/begin", "/auth/keys/touch", "/auth/keys/finish", "/auth/login/", "/auth//login", "/auth/%6cogin", "/auth/x/../login"} {
			rec := a.do(m, p, `{}`, withXRW(), withHeader("X-Real-IP", "10.0.0.1"))
			t.Logf("%s %s: %d", m, p, rec.Code)
			if rec.Code < 300 || len(rec.Result().Cookies()) > 0 {
				t.Errorf("%s %s: %d", m, p, rec.Code)
			}
		}
	}
}

// Nobody has to sign in to be refused, so a refusal is not a line each.
func TestRoad_RefusalLogFlood(t *testing.T) {
	var buf bytes.Buffer
	saved := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = saved })
	a := roadApp(t)
	for i := 0; i < 500; i++ {
		a.do("GET", "/auth/keys/begin", "", withHeader("X-Forwarded-For", "x\",\"level\":\"info"))
	}
	n := strings.Count(buf.String(), "sign-in refused")
	if n != 1 {
		t.Errorf("%d lines for 500 refusals within a minute, want 1", n)
	}
}

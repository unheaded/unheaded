// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/bff"
	"unheaded/pkg/httputil"
)

const declaredProxy = "172.28.1.9"

func behindDeclaredProxy(t *testing.T) func(*bff.Config) {
	return func(c *bff.Config) {
		p, err := httputil.ParseTrustedProxies(declaredProxy)
		if err != nil {
			t.Fatal(err)
		}
		c.Proxies = p
	}
}

// forClient is a request the declared proxy brings for client.
func forClient(client string) []reqOpt {
	return []reqOpt{withXRW(), fromAddr(declaredProxy + ":4000"), withHeader("X-Forwarded-For", client)}
}

// lines catches what is logged through zerolog's package logger.
func lines(t *testing.T) func() []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	return func() []map[string]any {
		var out []map[string]any
		dec := json.NewDecoder(&buf)
		for dec.More() {
			var m map[string]any
			if err := dec.Decode(&m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
		return out
	}
}

// Two people behind one proxy are two clients: one cannot lock the other out.
func TestFailureBudget_IsPerClientBehindADeclaredProxy(t *testing.T) {
	a := newApp(t, behindDeclaredProxy(t))
	pw := a.is.AddUser(t, "dev", "operator")
	fail := func(client, user string) int {
		return a.do(http.MethodPost, "/auth/login", loginBody(user, "wrong"), forClient(client)...).Code
	}
	for i := range bff.DefaultClientLoginFailures {
		if got := fail("203.0.113.7", fmt.Sprintf("name-%d", i)); got != http.StatusUnauthorized {
			t.Fatalf("failure %d = %d, want 401", i+1, got)
		}
	}
	if got := fail("203.0.113.7", "one-more"); got != http.StatusTooManyRequests {
		t.Errorf("the client that failed: %d, want 429", got)
	}
	if got := a.do(http.MethodPost, "/auth/login", loginBody("dev", pw), forClient("203.0.113.8")...).Code; got != http.StatusOK {
		t.Errorf("another client behind the same proxy: %d, want 200", got)
	}
}

// An IPv6 subscriber picks any address of a /64: a new one is no new budget.
func TestFailureBudget_AnIPv6NetworkIsOneClient(t *testing.T) {
	a := newApp(t, behindDeclaredProxy(t))
	last := 0
	for i := range bff.DefaultClientLoginFailures + 1 {
		last = a.do(http.MethodPost, "/auth/login", loginBody(fmt.Sprintf("name-%d", i), "wrong"),
			forClient(fmt.Sprintf("2001:db8:0:1::%x", i+1))...).Code
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("a new address of one /64 each time: %d, want 429", last)
	}
	if got := a.do(http.MethodPost, "/auth/login", loginBody("x", "wrong"), forClient("2001:db8:0:2::1")...).Code; got != http.StatusUnauthorized {
		t.Errorf("another /64: %d, want 401", got)
	}
}

// Behind a proxy nobody declared no attempt is taken, so none is counted: the
// proxy's own address keeps its budget.
func TestFailureBudget_NobodyReachesItThroughAnUndeclaredProxy(t *testing.T) {
	a := newApp(t, nil)
	seen := a.is.Logins.Load()
	for i := range 2 * bff.DefaultClientLoginFailures {
		got := a.do(http.MethodPost, "/auth/login", loginBody(fmt.Sprintf("name-%d", i), "wrong"), forClient("203.0.113.7")...).Code
		if got != http.StatusForbidden {
			t.Fatalf("attempt %d: %d, want 403", i+1, got)
		}
	}
	if got := a.is.Logins.Load(); got != seen {
		t.Errorf("the issuer saw %d attempts", got-seen)
	}
	if got := a.do(http.MethodPost, "/auth/login", loginBody("x", "wrong"), withXRW(), fromAddr(declaredProxy+":4000")).Code; got != http.StatusUnauthorized {
		t.Errorf("the same address without a proxy's header: %d, want 401", got)
	}
}

// The login lines name the peer as source, as before, and now the client too.
func TestLoginLines_NameThePeerAndTheClient(t *testing.T) {
	a := newApp(t, behindDeclaredProxy(t))
	pw := a.is.AddUser(t, "dev", "operator")
	got := lines(t)
	a.do(http.MethodPost, "/auth/login", loginBody("dev", pw), forClient("203.0.113.7")...)
	a.do(http.MethodPost, "/auth/login", loginBody("dev", "wrong"), forClient("203.0.113.7")...)
	a.do(http.MethodPost, "/auth/login", loginBody("dev", pw), withXRW(), fromAddr("192.0.2.1:9"), withHeader("X-Forwarded-For", "203.0.113.7"))
	want := []map[string]any{
		{"level": "info", "message": "bff: login", "source": declaredProxy, "client": "203.0.113.7", "via": "trusted", "status": 200.0, "status_class": "2xx"},
		{"level": "warn", "message": "bff: login refused", "source": declaredProxy, "client": "203.0.113.7", "via": "trusted", "status": 401.0, "status_class": "4xx"},
		{"level": "warn", "source": "192.0.2.1", "client": "192.0.2.1", "via": "unknown", "status": 403.0, "status_class": "4xx"},
	}
	all := got()
	if len(all) != len(want) {
		t.Fatalf("%d lines, want %d: %v", len(all), len(want), all)
	}
	for i, w := range want {
		for k, v := range w {
			if all[i][k] != v {
				t.Errorf("line %d: %s = %v, want %v", i+1, k, all[i][k], v)
			}
		}
	}
}

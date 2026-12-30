// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"unheaded/pkg/bff"
	"unheaded/pkg/httputil"
)

const proxyLine = "this page is reached through a proxy the host does not know: ask the operator to declare it"

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }

// Nobody signs in through a proxy this host does not know (ADR-168 D4): the
// host cannot tell whose attempts it would count, and the password would have
// passed a program nobody named.
func TestSignIn_NotThroughAnUndeclaredProxy(t *testing.T) {
	a := newApp(t, func(c *bff.Config) {
		p, err := httputil.ParseTrustedProxies("172.28.1.9")
		if err != nil {
			t.Fatal(err)
		}
		c.Proxies = p
	})
	pw := a.is.AddUser(t, "stevie", "operator")
	tunnel := []reqOpt{fromAddr("172.28.1.1:1"), withHeader("CF-Connecting-IP", "203.0.113.9"), withXRW()}
	for _, path := range []string{"/auth/login", "/auth/mfa", "/auth/keys/begin", "/auth/keys/touch", "/auth/keys/finish"} {
		rec := a.do("POST", path, loginBody("stevie", pw), tunnel...)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v in %q", path, err, rec.Body.String())
		}
		if rec.Code != http.StatusForbidden || body["error"] != "unknown_proxy" || body["message"] != proxyLine {
			t.Errorf("POST %s through an undeclared proxy: %d %v, want 403 and the line", path, rec.Code, body)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Errorf("POST %s: a cookie came with the refusal", path)
		}
	}
	// Before it asks for a password the page is told, so it can say so.
	rec := a.do("GET", "/auth/me", "", tunnel...)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), proxyLine) {
		t.Errorf("GET /auth/me through an undeclared proxy: %d %s", rec.Code, rec.Body.String())
	}
	if rec := a.do("GET", "/auth/me", ""); strings.Contains(rec.Body.String(), proxyLine) {
		t.Errorf("GET /auth/me direct: %s", rec.Body.String())
	}

	// Direct, and through the declared proxy, the same login works.
	if rec := a.do("POST", "/auth/login", loginBody("stevie", pw), withXRW()); rec.Code != http.StatusOK {
		t.Errorf("direct login: %d %s", rec.Code, rec.Body.String())
	}
	rec = a.do("POST", "/auth/login", loginBody("stevie", pw), withXRW(), fromAddr("172.28.1.9:1"), withHeader("X-Forwarded-For", "203.0.113.9"))
	if rec.Code != http.StatusOK {
		t.Fatalf("login through the declared proxy: %d %s", rec.Code, rec.Body.String())
	}
	// A session is a credential: it works on every road, and so does its end.
	ck := sessionCookie(t, rec)
	if rec := a.do("GET", "/auth/me", "", append(tunnel, withCookie(ck))...); rec.Code != http.StatusOK {
		t.Errorf("a session through an undeclared proxy: %d", rec.Code)
	}
	if rec := a.do("POST", "/auth/logout", "", append(tunnel, withCookie(ck))...); rec.Code >= 400 {
		t.Errorf("logout through an undeclared proxy: %d", rec.Code)
	}
}

func TestCodeFlow_NotThroughAnUndeclaredProxy(t *testing.T) {
	a := newCodeApp(t, nil)
	for _, path := range []string{"/auth/start?return=/", "/auth/callback?code=x&state=y"} {
		rec := a.do("GET", path, "", withHeader("X-Forwarded-For", "203.0.113.9"))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), proxyLine) || len(rec.Result().Cookies()) != 0 {
			t.Errorf("GET %s through an undeclared proxy: %d %q, want 403 and the line", path, rec.Code, rec.Body.String())
		}
	}
}

func TestConfigFromEnv_Proxies(t *testing.T) {
	t.Setenv("AUTH_ISSUER_URL", "https://issuer.example")
	t.Setenv(httputil.EnvTrustedProxies, "172.28.1.9")
	if c := bff.ConfigFromEnv(svc); !c.Proxies.Declared() {
		t.Error("the declared proxy did not reach the config")
	}
	t.Setenv(httputil.EnvTrustedProxies, "0.0.0.0/0")
	if _, err := bff.New(bff.ConfigFromEnv(svc)); err == nil || !strings.Contains(err.Error(), httputil.EnvTrustedProxies) {
		t.Errorf("everybody declared a proxy: %v, want a refusal that names the setting", err)
	}
}

// TestAuthJSProxy runs testdata/authjs_proxy.cjs under node: the sign-in
// window says the server's line about an undeclared proxy, when it opens and
// when a sign-in is refused for it.
func TestAuthJSProxy(t *testing.T) {
	node := needNode(t)
	if out, err := exec.Command(node, "testdata/authjs_proxy.cjs", "static/auth.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

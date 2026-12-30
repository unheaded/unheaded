// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
)

// M-019 (a): no listener without auth, unless -no-auth on loopback.
func TestListenerAuth_RefusesWithoutToken(t *testing.T) {
	for name, cfg := range map[string]auth.ServiceAuthConfig{
		"auth off":           {},
		"enabled, no keys":   {Enabled: true},
		"keys but not on":    {APIKeys: []string{"k"}},
		"jwt key but not on": {JWTSigningKey: []byte("0123456789abcdef0123456789abcdef")},
	} {
		mw, err := listenerAuth(cfg, false, "127.0.0.1")
		if err == nil || mw != nil {
			t.Errorf("%s: started (err %v)", name, err)
			continue
		}
		for _, want := range []string{"no auth token set", "AUTH_API_KEYS", "-no-auth"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q lacks %q", name, err, want)
			}
		}
	}
}

func TestListenerAuth_AcceptsEachCredential(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(keyFile, []byte("k-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trust := t.TempDir()
	if _, err := auth.GenerateKeyPair(trust, "dashboard-backend"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(trust, "dashboard-backend.key")); err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]auth.ServiceAuthConfig{
		"api keys":  {Enabled: true, APIKeys: []string{"k1"}},
		"key file":  {Enabled: true, APIKeyFile: keyFile},
		"trust dir": {Enabled: true, ServiceName: "zhen-agentd", TrustDir: trust, AllowCallers: []string{"dashboard-backend"}},
	} {
		mw, err := listenerAuth(cfg, false, "0.0.0.0")
		if err != nil || mw == nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
}

// ADR-103: a configuration pkg/auth refuses stops the daemon (exit 2)
// rather than serving 401 to everyone.
func TestListenerAuth_RefusesBrokenConfig(t *testing.T) {
	for name, cfg := range map[string]auth.ServiceAuthConfig{
		"shared jwt key":     {Enabled: true, APIKeys: []string{"k"}, JWTSigningKey: []byte("0123456789abcdef0123456789abcdef")},
		"missing key file":   {Enabled: true, APIKeyFile: "/nonexistent/keys"},
		"hs256-test outside": {Enabled: true, Mode: auth.ModeHS256Test, APIKeys: []string{"k"}},
	} {
		if mw, err := listenerAuth(cfg, false, "127.0.0.1"); err == nil || mw != nil {
			t.Errorf("%s: started (err %v)", name, err)
		}
	}
	_, err := listenerAuth(auth.ServiceAuthConfig{Enabled: true, JWTSigningKey: []byte("x")}, false, "127.0.0.1")
	if !errors.Is(err, auth.ErrSharedKeyForbidden) {
		t.Errorf("AUTH_JWT_KEY: err %v, want ErrSharedKeyForbidden", err)
	}
}

func TestListenerAuth_NoAuthOnlyOnLoopback(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1", "localhost", "127.0.0.2"} {
		mw, err := listenerAuth(auth.ServiceAuthConfig{}, true, host)
		if err != nil || mw != nil {
			t.Errorf("-no-auth on %s: mw %v err %v, want no middleware and no error", host, mw != nil, err)
		}
	}
	for _, host := range []string{"0.0.0.0", "", "::", "10.10.10.5", "192.168.13.2", "example.org"} {
		if _, err := listenerAuth(auth.ServiceAuthConfig{}, true, host); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("-no-auth on %q accepted (err %v)", host, err)
		}
	}
}

func TestListenerAuth_NoAuthConflictsWithAuthEnabled(t *testing.T) {
	_, err := listenerAuth(auth.ServiceAuthConfig{Enabled: true, APIKeys: []string{"k"}}, true, "127.0.0.1")
	if err == nil || !strings.Contains(err.Error(), "AUTH_ENABLED") {
		t.Errorf("-no-auth with AUTH_ENABLED=true: err %v", err)
	}
}

// The middleware listenerAuth returns is the real one: a key is needed for
// the API, the spec and probes stay open.
func TestListenerAuth_MiddlewareGuardsTheAPI(t *testing.T) {
	mw, err := listenerAuth(auth.ServiceAuthConfig{Enabled: true, APIKeys: []string{"right"}, ServiceName: "zhen-agentd"}, false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := mw(ok)
	for _, c := range []struct {
		path, key string
		want      int
	}{
		{"/api/v1/tool/exec", "", http.StatusUnauthorized},
		{"/api/v1/tool/exec", "wrong", http.StatusUnauthorized},
		{"/api/v1/tool/exec", "right", http.StatusOK},
		{"/api/v1/agent/ask", "", http.StatusUnauthorized},
		{"/api/v1/openapi.json", "", http.StatusOK},
		{"/health", "", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodPost, c.path, nil)
		if c.key != "" {
			req.Header.Set("X-API-Key", c.key)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s key %q: %d, want %d", c.path, c.key, rec.Code, c.want)
		}
	}
}

// M-019 (b): the per-IP limiter is on unless the operator turns it off.
func TestRateLimitDefaultIsOn(t *testing.T) {
	if defaultRateLimitRPS <= 0 {
		t.Fatalf("defaultRateLimitRPS = %v, want > 0", defaultRateLimitRPS)
	}
	if newRateLimiter(defaultRateLimitRPS, defaultRateBurst, httputil.Proxies{}) == nil {
		t.Fatal("the default rate limit builds no limiter")
	}
}

// The real binary: main exits 2 before opening anything when auth is
// missing or -no-auth is asked for off loopback. Runs main in a child
// process (this test binary re-executed).
func TestMain_RefusesToStartUnauthenticated(t *testing.T) {
	if os.Getenv("ZHEN_AGENTD_MAIN_CHILD") == "1" {
		flag.CommandLine = flag.NewFlagSet("zhen-agentd", flag.ExitOnError)
		os.Args = append([]string{"zhen-agentd"}, strings.Fields(os.Getenv("ZHEN_AGENTD_MAIN_ARGS"))...)
		main()
		return
	}
	for name, args := range map[string]string{
		"no token":          "-port 1 -project-root " + t.TempDir(),
		"-no-auth off loop": "-no-auth -host 0.0.0.0 -port 1 -project-root " + t.TempDir(),
	} {
		out, code := runMain(t, args)
		if code != 2 {
			t.Errorf("%s: exit %d, want 2\n%s", name, code, out)
		}
		if name == "no token" && !strings.Contains(string(out), "no auth token set") {
			t.Errorf("%s: output lacks the reason:\n%s", name, out)
		}
	}
}

// runMain runs main with args in a child process (this test binary, whose
// TestMain_RefusesToStartUnauthenticated is main when it is the child) and
// returns what it printed and its exit code. No setting of this host's
// daemon and no Well reaches the child, only env.
func runMain(t *testing.T, args string, env ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMain_RefusesToStartUnauthenticated$") // #nosec G204 -- re-executes this test binary
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AUTH_") && !strings.HasPrefix(kv, "ZHEN_") && !strings.HasPrefix(kv, "WELL_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(append(cmd.Env, "ZHEN_AGENTD_MAIN_CHILD=1", "ZHEN_AGENTD_MAIN_ARGS="+args), env...)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &ee):
		return string(out), ee.ExitCode()
	}
	t.Fatalf("running main in a child: %v", err)
	return "", 0
}

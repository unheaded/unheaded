// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/metrics"
)

func writeCanaries(t *testing.T, path string, keys ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("# canary keys planted by decoys (ADR-154)\n")
	for _, k := range keys {
		b.WriteString(LegacyAPIKeyHash(k) + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newKey(t *testing.T) string {
	t.Helper()
	k, err := NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// A canary is refused exactly like a key nobody has, and its use is counted
// and audited, without the key, before any store is asked.
func TestCanaryRefusedAndReported(t *testing.T) {
	dir := t.TempDir()
	svc := fmt.Sprint("canary-svc-", time.Now().UnixNano()) // a series of its own, also under -count=2
	store := filepath.Join(dir, "apikeys.jsonl")
	s, err := NewFileAPIKeyStore(store)
	if err != nil {
		t.Fatal(err)
	}
	real, _, err := s.Create(t.Context(), "ops", RoleOperator, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	canary, unknown := newKey(t), newKey(t)
	cf, audit := filepath.Join(dir, "canary.sha256"), filepath.Join(dir, "audit.log")
	writeCanaries(t, cf, canary)
	h, err := NewServiceHandler(okHandler(), ServiceAuthConfig{Enabled: true, ServiceName: svc, APIKeyStore: "file:" + store,
		CanaryFile: cf, AuditLog: audit}, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	// There at 0 before any use: CanaryKeyUsed tells a second use after a
	// restart from the first by it.
	var series strings.Builder
	if err := metrics.DefaultRegistry.Gather(&series); err != nil || !strings.Contains(series.String(), `unheaded_auth_canary_used_total{service="`+svc+`"} 0`) {
		t.Errorf("no counter before the first use (%v)", err)
	}
	do := func(set func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/x?q=1", nil)
		r.RemoteAddr = "203.0.113.7:4444"
		set(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	before := canaryUsed.WithLabelValues(svc).Value()
	c := do(func(r *http.Request) { r.Header.Set("X-API-Key", canary) })
	u := do(func(r *http.Request) { r.Header.Set("X-API-Key", unknown) })
	if c.Code != http.StatusUnauthorized || c.Code != u.Code || c.Body.String() != u.Body.String() || len(c.Header()) != len(u.Header()) {
		t.Fatalf("canary %d %q, unknown %d %q", c.Code, c.Body.String(), u.Code, u.Body.String())
	}
	for _, set := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+canary) },
		func(r *http.Request) { r.URL.RawQuery = "api_key=" + canary },
		func(r *http.Request) { r.Header.Set("X-Something", "token "+canary+" trailing") },
	} {
		if w := do(set); w.Code != http.StatusUnauthorized {
			t.Fatalf("canary elsewhere: %d", w.Code)
		}
	}
	if got := canaryUsed.WithLabelValues(svc).Value() - before; got != 4 {
		t.Fatalf("canary uses counted %v, want 4", got)
	}
	if w := do(func(r *http.Request) { r.Header.Set("X-API-Key", real) }); w.Code != http.StatusOK {
		t.Fatalf("a real key: %d", w.Code)
	}
	if got := canaryUsed.WithLabelValues(svc).Value() - before; got != 4 {
		t.Fatal("a real key counted as a canary")
	}
	log, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(log, []byte(`"event_type":"`+AuditCanaryUsed+`"`)) != 4 || !bytes.Contains(log, []byte(`"ip":"203.0.113.7"`)) ||
		!bytes.Contains(log, []byte(`"endpoint":"/api/v1/x"`)) || bytes.Contains(log, []byte(canary)) || bytes.Contains(log, []byte(canary[4:20])) {
		t.Fatalf("audit:\n%s", log)
	}
}

type countingAuth struct{ n *int }

func (c countingAuth) Authenticate(context.Context, *http.Request) (*Identity, error) {
	*c.n++
	return &Identity{Subject: "x", Roles: []string{RoleOperator}}, nil
}

// The canary is checked before the authenticators, so a service with no key
// store at all still catches it; anything else goes on to them.
func TestCanaryBeforeAnyStore(t *testing.T) {
	cf := filepath.Join(t.TempDir(), "canary.sha256")
	canary := newKey(t)
	writeCanaries(t, cf, canary)
	n := 0
	mw, err := NewServiceChain(ServiceAuthConfig{Enabled: true, ServiceName: "nostore", CanaryFile: cf}, ServiceRoutes{Authenticators: []Authenticator{countingAuth{&n}}})
	if err != nil {
		t.Fatal(err)
	}
	h := mw(okHandler())
	r := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
	r.Header.Set("Authorization", "Bearer "+canary)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || n != 0 {
		t.Fatalf("%d, authenticator asked %d times", w.Code, n)
	}
	r = httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
	r.Header.Set("Authorization", "Bearer "+newKey(t))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || n != 1 {
		t.Fatalf("another key: %d, asked %d", w.Code, n)
	}
}

func TestCanaryFile(t *testing.T) {
	dir := t.TempDir()
	// No file: no canaries, and the service starts.
	set, err := loadCanaries(filepath.Join(dir, "missing"))
	if err != nil || set.match(httptest.NewRequest("GET", "/", nil)) {
		t.Fatalf("a missing file: %v", err)
	}
	// Anything but comments and 64-hex lines: the service does not start.
	for _, bad := range []string{"nothex\n", strings.Repeat("a", 63) + "\n", strings.Repeat("A", 64) + "\n", strings.Repeat("a", 64) + " x\n"} {
		p := filepath.Join(dir, "bad")
		if err := os.WriteFile(p, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadCanaries(p); err == nil {
			t.Errorf("%q accepted", bad)
		}
		if _, err := NewServiceChain(ServiceAuthConfig{Enabled: true, ServiceName: "x", CanaryFile: p},
			ServiceRoutes{Authenticators: []Authenticator{countingAuth{new(int)}}}); err == nil {
			t.Errorf("%q: the service starts", bad)
		}
	}
	// A new canary is picked up without a restart; a broken rewrite keeps
	// the last good set.
	p := filepath.Join(dir, "canary.sha256")
	k1, k2 := newKey(t), newKey(t)
	writeCanaries(t, p, k1)
	set, err = loadCanaries(p)
	if err != nil {
		t.Fatal(err)
	}
	req := func(k string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-API-Key", k)
		return r
	}
	if !set.match(req(k1)) || set.match(req(k2)) {
		t.Fatal("first set")
	}
	writeCanaries(t, p, k1, k2)
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	set.checked = time.Time{}
	if !set.match(req(k2)) {
		t.Fatal("a new canary is not picked up")
	}
	if err := os.WriteFile(p, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evenLater := later.Add(time.Minute)
	if err := os.Chtimes(p, evenLater, evenLater); err != nil {
		t.Fatal(err)
	}
	set.checked = time.Time{}
	if !set.match(req(k1)) || !set.match(req(k2)) {
		t.Fatal("a broken rewrite dropped the canaries")
	}
}

func TestCanaryConfigFromEnv(t *testing.T) {
	t.Setenv("AUTH_CANARY_FILE", "/tmp/x.sha256")
	if c := LoadServiceAuthConfig("svc"); c.CanaryFile != "/tmp/x.sha256" {
		t.Fatalf("%q", c.CanaryFile)
	}
	t.Setenv("AUTH_CANARY_FILE", "")
	if c := LoadServiceAuthConfig("svc"); c.CanaryFile != DefaultCanaryFile {
		t.Fatalf("default %q", c.CanaryFile)
	}
}

// TestCanaryLive is run by scripts/test-honeypot-personas.sh with the key the
// web persona served over the network and the hash file it wrote: pkg/auth
// refuses that key and counts it. Skipped otherwise.
func TestCanaryLive(t *testing.T) {
	key, file := os.Getenv("UNHEADED_CANARY_LIVE_KEY"), os.Getenv("UNHEADED_CANARY_LIVE_FILE")
	if key == "" || file == "" {
		t.Skip("run by scripts/test-honeypot-personas.sh")
	}
	n := 0
	mw, err := NewServiceChain(ServiceAuthConfig{Enabled: true, ServiceName: "canary-live", CanaryFile: file},
		ServiceRoutes{Authenticators: []Authenticator{countingAuth{&n}}})
	if err != nil {
		t.Fatal(err)
	}
	before := canaryUsed.WithLabelValues("canary-live").Value()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
	r.Header.Set("X-API-Key", key)
	w := httptest.NewRecorder()
	mw(okHandler()).ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || n != 0 || canaryUsed.WithLabelValues("canary-live").Value()-before != 1 {
		t.Fatalf("the served key: %d, asked %d", w.Code, n)
	}
}

// Kingdom audit 2026-12-02 (KA-07): the canary guard stood only in
// NewServiceChain, so Cuirass, kev-poller, anomaly and trace-collector
// (NewServiceMiddleware) refused a canary like any unknown key and never
// counted it: CanaryKeyUsed could not fire for them. Both paths guard now.
func TestCanaryOnTheMiddlewarePath(t *testing.T) {
	dir := t.TempDir()
	svc := fmt.Sprint("canary-mw-", time.Now().UnixNano()) // a series of its own, also under -count=2
	store := filepath.Join(dir, "apikeys.jsonl")
	if _, err := NewFileAPIKeyStore(store); err != nil {
		t.Fatal(err)
	}
	canary := newKey(t)
	cf := filepath.Join(dir, "canary.sha256")
	writeCanaries(t, cf, canary)
	mw, err := NewServiceMiddleware(ServiceAuthConfig{Enabled: true, ServiceName: svc, APIKeyStore: "file:" + store,
		CanaryFile: cf, AuditLog: filepath.Join(dir, "audit.log")})
	if err != nil {
		t.Fatal(err)
	}
	h := mw(okHandler())
	var series strings.Builder
	if err := metrics.DefaultRegistry.Gather(&series); err != nil || !strings.Contains(series.String(), `unheaded_auth_canary_used_total{service="`+svc+`"} 0`) {
		t.Errorf("no counter before the first use (%v)", err)
	}
	before := canaryUsed.WithLabelValues(svc).Value()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
	r.Header.Set("X-API-Key", canary)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("canary: %d", w.Code)
	}
	if got := canaryUsed.WithLabelValues(svc).Value() - before; got != 1 {
		t.Fatalf("canary on the middleware path counted %v, want 1", got)
	}
	if v := authEnabled.WithLabelValues(svc).Value(); v != 1 {
		t.Fatalf("unheaded_auth_enabled %v on the middleware path", v)
	}
	SetupMiddleware(ServiceAuthConfig{Enabled: false, ServiceName: "mw-off"})
	if v := authEnabled.WithLabelValues("mw-off").Value(); v != 0 {
		t.Fatalf("auth off on the middleware path: %v", v)
	}
}

// Kingdom audit 2026-12-02 (KA-08): an open route (a public read, /metrics,
// /health) never reached an authenticator, so a canary key presented there
// was never looked at. It is counted once on every route; an open route
// still answers as it would to anyone, so the key's holder learns nothing.
func TestCanaryOnOpenRoutes(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "apikeys.jsonl")
	if _, err := NewFileAPIKeyStore(store); err != nil {
		t.Fatal(err)
	}
	canary := newKey(t)
	cf := filepath.Join(dir, "canary.sha256")
	writeCanaries(t, cf, canary)
	h, err := NewServiceHandler(okHandler(), ServiceAuthConfig{Enabled: true, ServiceName: "canary-open", APIKeyStore: "file:" + store,
		CanaryFile: cf, AuditLog: filepath.Join(dir, "audit.log")}, ServiceRoutes{OpenReads: []string{"/api/v1/public"}, OpenPaths: []string{"/auth"}})
	if err != nil {
		t.Fatal(err)
	}
	before := canaryUsed.WithLabelValues("canary-open").Value()
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/v1/public", http.StatusOK},
		{"GET", "/auth/me", http.StatusOK},
		{"GET", "/metrics", http.StatusOK},
		{"GET", "/health", http.StatusOK},
		{"POST", "/api/v1/private", http.StatusUnauthorized},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		r.Header.Set("X-API-Key", canary)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s %s with the canary: %d, want %d", c.method, c.path, w.Code, c.want)
		}
	}
	if got := canaryUsed.WithLabelValues("canary-open").Value() - before; got != 5 {
		t.Fatalf("canary counted %v times over five requests, want 5 (once each)", got)
	}
}

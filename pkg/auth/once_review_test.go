// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pqtls "unheaded/pkg/tls"
)

// The tests of the security review of this branch (round5/review-auth-once.md):
// its probes, kept as tests.

// tlsIssuer is an OIDC issuer over TLS on loopback, with one key.
type tlsIssuer struct {
	srv  *httptest.Server
	priv ed25519.PrivateKey
	kid  string
	hits atomic.Int64
}

func newTLSIssuer(t *testing.T) *tlsIssuer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ti := &tlsIssuer{priv: priv, kid: KeyID(pub)}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		ti.hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": ti.srv.URL, "jwks_uri": ti.srv.URL + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		ti.hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "OKP", "crv": "Ed25519", "kid": ti.kid, "use": "sig", "alg": "EdDSA",
			"x": base64.RawURLEncoding.EncodeToString(pub),
		}}})
	})
	ti.srv = httptest.NewTLSServer(mux)
	t.Cleanup(ti.srv.Close)
	return ti
}

func (ti *tlsIssuer) token(t *testing.T, aud string) string {
	t.Helper()
	now := time.Now()
	tok, err := SignEdDSA(ti.priv, ti.kid, &JWTClaims{Sub: "stevie", Iss: ti.srv.URL, Aud: aud, Iat: now.Unix(), Exp: now.Add(10 * time.Minute).Unix(), Roles: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// firstRoadWithItsOwnClient builds a verifier with a client that trusts the
// issuer and that nothing else holds once this returns. It says where the
// client was, and whether it has been collected.
//
//go:noinline
func firstRoadWithItsOwnClient(t *testing.T, ti *tlsIssuer) (addr string, v *JWKSVerifier, collected *atomic.Bool) {
	c := new(http.Client)
	*c = *ti.srv.Client() // trusts the issuer's certificate
	collected = new(atomic.Bool)
	runtime.SetFinalizer(c, func(*http.Client) { collected.Store(true) })
	v, err := NewJWKSVerifier(ti.srv.URL, "road-a", c, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Authenticate(context.Background(), bearerReq(ti.token(t, "road-a"))); err != nil {
		t.Fatalf("road A, with the client that trusts the issuer: %v", err)
	}
	return fmt.Sprintf("%p", c), v, collected
}

// S1. An issuer's keys are shared by the issuer and the HTTP client they are
// read with, and the client is told by what it is, not by where it was: the
// source holds its client, so the client cannot be collected and another
// made at its address while the source lives. A client with other roots that
// comes later is never given the first one's keys.
func TestJWKS_SourceHoldsTheClientItIsToldBy(t *testing.T) {
	isolateShared(t)
	ti := newTLSIssuer(t)
	addr, roadA, collected := firstRoadWithItsOwnClient(t, ti)
	for i := 0; i < 20 && !collected.Load(); i++ {
		runtime.GC()
		time.Sleep(time.Millisecond)
	}
	if collected.Load() {
		t.Error("the client a source of keys is told by was collected while the source lives: its address can become another client's")
	}
	// The reviewer's probe: look for another client at that address.
	hits := ti.hits.Load()
	var keep []*http.Client
	var other *http.Client
	for round := 0; round < 100 && other == nil; round++ {
		runtime.GC()
		for i := 0; i < 20000; i++ {
			c := &http.Client{} // the system's roots: it does not trust this issuer
			if fmt.Sprintf("%p", c) == addr {
				other = c
				break
			}
			keep = append(keep, c)
		}
		if len(keep) > 400000 {
			keep = nil
		}
	}
	runtime.KeepAlive(keep)
	if other == nil {
		return // the address never came round again: it is held
	}
	roadB, err := NewJWKSVerifier(ti.srv.URL, "road-b", other, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, authErr := roadB.Authenticate(context.Background(), bearerReq(ti.token(t, "road-b")))
	if roadB.jwksSource == roadA.jwksSource || authErr == nil {
		t.Fatalf("a client that cannot read the issuer was given the keys another client fetched (accepted: %v, fetches for it: %d)", authErr == nil, ti.hits.Load()-hits)
	}
}

// S2. A trust directory, an API-key file and a canary file are shared by the
// path as it was written. A road that names one through a link reads through
// that link: when the link is pointed elsewhere, that road follows it, as it
// did when every road had a reader of its own. Two spellings are two
// readers.
func TestSharedReaders_ASpellingReadsItsOwnPath(t *testing.T) {
	t.Run("trust directory", func(t *testing.T) {
		isolateShared(t)
		cfg, _ := serviceHandlerFixture(t)
		base := t.TempDir()
		link := filepath.Join(base, "trust.d")
		if err := os.Symlink(cfg.TrustDir, link); err != nil {
			t.Fatal(err)
		}
		roadA, err := NewTrustDir(cfg.TrustDir)
		if err != nil {
			t.Fatal(err)
		}
		roadB, err := NewTrustDir(link)
		if err != nil {
			t.Fatal(err)
		}
		if roadA == roadB {
			t.Fatal("a road that names the directory through a link shares the reader of the road that names it directly")
		}
		if roadB.Path() != link || len(roadB.Kids()) != 3 {
			t.Fatalf("road B reads %q and trusts %d keys, want its own path and 3", roadB.Path(), len(roadB.Kids()))
		}
		// The operator points road B's link at a directory with no keys.
		empty := filepath.Join(base, "empty")
		if err := os.Mkdir(empty, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(empty, link); err != nil {
			t.Fatal(err)
		}
		clock := time.Now().Add(2 * trustReloadInterval)
		roadB.now = func() time.Time { return clock }
		roadB.refreshIfDue()
		if got := len(roadB.Kids()); got != 0 {
			t.Fatalf("after its link was pointed at an empty directory road B still trusts %d keys", got)
		}
		if got := len(roadA.Kids()); got != 3 {
			t.Fatalf("road A, whose path did not change, trusts %d keys", got)
		}
	})
	t.Run("API-key file", func(t *testing.T) {
		isolateShared(t)
		base := t.TempDir()
		d1, d2 := filepath.Join(base, "d1"), filepath.Join(base, "d2")
		for _, d := range []string{d1, d2} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		link := filepath.Join(base, "current")
		if err := os.Symlink(d1, link); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		roadA, err := NewFileAPIKeyStore(filepath.Join(d1, "keys.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		key, rec, err := roadA.Create(ctx, "stevie", RoleAdmin, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		roadB, err := NewFileAPIKeyStore(filepath.Join(link, "keys.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := roadB.Authenticate(ctx, key); err != nil {
			t.Fatal(err)
		}
		// The new directory holds the store with that key revoked, and road
		// B's link is pointed at it.
		b, err := os.ReadFile(filepath.Join(d1, "keys.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d2, "keys.jsonl"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		forD2, err := NewFileAPIKeyStore(filepath.Join(d2, "keys.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := forD2.Revoke(ctx, rec.ID); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(d2, link); err != nil {
			t.Fatal(err)
		}
		if _, err := roadB.Authenticate(ctx, key); err == nil {
			t.Fatal("road B still takes a key that is revoked in the store its link leads to now")
		}
		if _, err := roadA.Authenticate(ctx, key); err != nil {
			t.Fatalf("road A, whose path did not change, refuses the key: %v", err)
		}
	})
	t.Run("canary file", func(t *testing.T) {
		isolateShared(t)
		base := t.TempDir()
		d1, d2 := filepath.Join(base, "d1"), filepath.Join(base, "d2")
		for _, d := range []string{d1, d2} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		link := filepath.Join(base, "current")
		if err := os.Symlink(d1, link); err != nil {
			t.Fatal(err)
		}
		old, added := newKey(t), newKey(t)
		writeCanaries(t, filepath.Join(d1, "canary.sha256"), old)
		writeCanaries(t, filepath.Join(d2, "canary.sha256"), old, added)
		// The two files carry the same time, as two written in one tick of
		// the clock do: the file is told by more than its time.
		same := time.Now().Add(-time.Hour)
		for _, d := range []string{d1, d2} {
			if err := os.Chtimes(filepath.Join(d, "canary.sha256"), same, same); err != nil {
				t.Fatal(err)
			}
		}
		roadA, err := loadCanaries(filepath.Join(d1, "canary.sha256"))
		if err != nil {
			t.Fatal(err)
		}
		roadB, err := loadCanaries(filepath.Join(link, "canary.sha256"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(d2, link); err != nil {
			t.Fatal(err)
		}
		for _, s := range []*canarySet{roadA, roadB} {
			s.mu.Lock()
			s.checked = time.Time{} // the recheck is due
			s.refresh()
			s.mu.Unlock()
		}
		roadB.mu.Lock()
		knows := roadB.in(added)
		roadB.mu.Unlock()
		if roadA == roadB || !knows {
			t.Fatalf("road B does not know a canary added in the file its link leads to now (one reader for both: %v)", roadA == roadB)
		}
	})
	t.Run("service key", func(t *testing.T) {
		isolateShared(t)
		base := t.TempDir()
		d1, d2 := filepath.Join(base, "d1"), filepath.Join(base, "d2")
		for _, d := range []string{d1, d2} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := GenerateKeyPair(d, "svc"); err != nil {
				t.Fatal(err)
			}
		}
		link := filepath.Join(base, "current")
		if err := os.Symlink(d1, link); err != nil {
			t.Fatal(err)
		}
		direct, err := LoadServiceTokenMinter("svc", filepath.Join(d1, "svc.key"))
		if err != nil {
			t.Fatal(err)
		}
		byLink, err := LoadServiceTokenMinter("svc", filepath.Join(link, "svc.key"))
		if err != nil {
			t.Fatal(err)
		}
		if byLink.kid != direct.kid {
			t.Fatal("the same key file by its link is another key")
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(d2, link); err != nil {
			t.Fatal(err)
		}
		reads := privateKeyReads.Load()
		for i := 0; i < 6; i++ { // the two spellings in turn: each has its own minter, and neither is read again
			moved, err := LoadServiceTokenMinter("svc", filepath.Join(link, "svc.key"))
			if err != nil {
				t.Fatal(err)
			}
			if moved.kid == direct.kid {
				t.Fatal("a load through the link still has the key the link led to before")
			}
			still, err := LoadServiceTokenMinter("svc", filepath.Join(d1, "svc.key"))
			if err != nil || still != direct {
				t.Fatalf("the path that did not change lost its minter (%v)", err)
			}
		}
		if got := privateKeyReads.Load() - reads; got != 1 {
			t.Fatalf("the keys were read %d times for twelve loads by two spellings, want 1 (the link's new key)", got)
		}
	})
}

// S3. The keys and the fetch are an issuer's for the process; the budget of
// one forced refetch every 30 s for an unknown kid is each verifier's own.
// Somebody who sends unknown kids to one road spends that road's budget and
// no other's: when the issuer starts signing with a new key, a road that was
// left alone takes it at once, as it did when every road had its own keys.
func TestJWKS_UnknownKidsOnOneRoadDoNotHoldBackANewKeyOnAnother(t *testing.T) {
	isolateShared(t)
	fi := newFakeIssuer(t)
	k1 := fi.addKey(t, true)
	ghost := fi.addKey(t, false)
	open, err := NewJWKSVerifier(fi.srv.URL, "open-road", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	inner, err := NewJWKSVerifier(fi.srv.URL, "inner-road", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if open.jwksSource != inner.jwksSource {
		t.Fatal("the two roads do not share the issuer's keys")
	}
	clock := time.Now()
	open.now = func() time.Time { return clock }
	ctx := context.Background()
	for _, v := range []*JWKSVerifier{inner, open} {
		if _, err := v.Authenticate(ctx, bearerReq(fi.token(t, k1, v.audience, RoleAdmin))); err != nil {
			t.Fatal(err)
		}
	}
	flood := func() {
		for i := 0; i < 20; i++ {
			if _, err := open.Authenticate(ctx, bearerReq(fi.token(t, ghost, "open-road", RoleAdmin))); !errors.Is(err, ErrUnknownKey) {
				t.Fatalf("unknown kid: %v", err)
			}
		}
	}
	flood()
	// One second later the issuer starts signing with a new key, and the
	// flood on the open road goes on.
	clock = clock.Add(time.Second)
	k2 := fi.addKey(t, true)
	before := fi.requests.Load()
	flood()
	if got := fi.requests.Load() - before; got != 0 {
		t.Fatalf("a road whose budget is spent made %d requests at the issuer for more unknown kids", got)
	}
	if _, err := inner.Authenticate(ctx, bearerReq(fi.token(t, k2, "inner-road", RoleAdmin))); err != nil {
		t.Fatalf("the issuer's new key is refused on a road nobody sent an unknown kid to: %v", err)
	}
	if got := fi.requests.Load() - before; got != 2 {
		t.Fatalf("the inner road's refetch made %d requests, want 2", got)
	}
	// The keys are shared: the open road has the new key too, with no fetch
	// of its own.
	if _, err := open.Authenticate(ctx, bearerReq(fi.token(t, k2, "open-road", RoleAdmin))); err != nil {
		t.Fatalf("the new key, fetched for the inner road, is not the open road's: %v", err)
	}
	if got := fi.requests.Load() - before; got != 2 {
		t.Fatalf("%d requests, want 2: the open road fetched again", got)
	}
	// And a road keeps its own budget: 30 s after its last refetch the open
	// road may ask again.
	clock = clock.Add(jwksUnknownKidInterval)
	before = fi.requests.Load()
	flood()
	if got := fi.requests.Load() - before; got != 2 {
		t.Fatalf("30 s on, 20 unknown kids on the open road made %d requests, want one refetch (2)", got)
	}
}

// S3, the bound. However many verifiers a program builds for one issuer, a
// flood of unknown kids down all of them costs the issuer at most
// jwksForcedPerInterval forced refetches in 30 s.
func TestJWKS_ManyVerifiersCannotMultiplyTheRefetches(t *testing.T) {
	isolateShared(t)
	fi := newFakeIssuer(t)
	k1 := fi.addKey(t, true)
	ghost := fi.addKey(t, false)
	ctx := context.Background()
	clock := time.Now()
	verifiers := make([]*JWKSVerifier, 40)
	for i := range verifiers {
		v, err := NewJWKSVerifier(fi.srv.URL, fmt.Sprintf("road-%d", i), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		verifiers[i] = v
	}
	verifiers[0].now = func() time.Time { return clock }
	if _, err := verifiers[0].Authenticate(ctx, bearerReq(fi.token(t, k1, "road-0"))); err != nil {
		t.Fatal(err)
	}
	before := fi.requests.Load()
	for round := 0; round < 3; round++ {
		for i, v := range verifiers {
			if _, err := v.Authenticate(ctx, bearerReq(fi.token(t, ghost, fmt.Sprintf("road-%d", i)))); !errors.Is(err, ErrUnknownKey) {
				t.Fatalf("unknown kid: %v", err)
			}
		}
	}
	if jwksForcedPerInterval != 8 {
		t.Fatalf("the bound is %d: the README and the wiki say 8", jwksForcedPerInterval)
	}
	if got := fi.requests.Load() - before; got != 2*8 {
		t.Fatalf("unknown kids down 40 verifiers made %d requests at the issuer in one interval, want 16 (8 refetches)", got)
	}
	// The window moves: 30 s on, eight more and no more. A verifier the
	// bound refused did not spend its own budget on that: the last one, asked
	// first now, refetches.
	clock = clock.Add(jwksUnknownKidInterval)
	before = fi.requests.Load()
	last := len(verifiers) - 1
	_, _ = verifiers[last].Authenticate(ctx, bearerReq(fi.token(t, ghost, fmt.Sprintf("road-%d", last))))
	if got := fi.requests.Load() - before; got != 2 {
		t.Fatalf("a verifier the bound had refused made %d requests once the bound allowed, want one refetch (2)", got)
	}
	for i, v := range verifiers {
		_, _ = v.Authenticate(ctx, bearerReq(fi.token(t, ghost, fmt.Sprintf("road-%d", i))))
	}
	if got := fi.requests.Load() - before; got != 2*8 {
		t.Fatalf("30 s on: %d requests, want 16", got)
	}
}

// A verifier that the process's bound refuses keeps its own budget: when a
// place in the bound comes free it refetches at once, and is not made to
// wait out an interval it never used.
func TestJWKS_TheBoundDoesNotSpendAVerifiersBudget(t *testing.T) {
	isolateShared(t)
	fi := newFakeIssuer(t)
	k1 := fi.addKey(t, true)
	ghost := fi.addKey(t, false)
	ctx := context.Background()
	clock := time.Now()
	verifiers := make([]*JWKSVerifier, jwksForcedPerInterval+1)
	for i := range verifiers {
		v, err := NewJWKSVerifier(fi.srv.URL, fmt.Sprintf("road-%d", i), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		verifiers[i] = v
	}
	verifiers[0].now = func() time.Time { return clock }
	if _, err := verifiers[0].Authenticate(ctx, bearerReq(fi.token(t, k1, "road-0"))); err != nil {
		t.Fatal(err)
	}
	unknown := func(i int) {
		_, _ = verifiers[i].Authenticate(ctx, bearerReq(fi.token(t, ghost, fmt.Sprintf("road-%d", i))))
	}
	unknown(0) // the first place of the bound, at the start
	clock = clock.Add(10 * time.Second)
	for i := 1; i < jwksForcedPerInterval; i++ {
		unknown(i) // the other seven, ten seconds in
	}
	before := fi.requests.Load()
	unknown(jwksForcedPerInterval) // the ninth verifier: the bound refuses it
	if got := fi.requests.Load() - before; got != 0 {
		t.Fatalf("a ninth refetch in one interval made %d requests", got)
	}
	clock = clock.Add(20 * time.Second) // 30 s after the first: one place is free
	unknown(jwksForcedPerInterval)
	if got := fi.requests.Load() - before; got != 2 {
		t.Fatalf("the verifier the bound refused 20 s ago made %d requests now that a place is free, want one refetch (2): its own budget was spent on the refusal", got)
	}
}

// A process that forgets what it holds closes its audit trails: no file and
// no directory of a test stays open behind it.
func TestForgetShared_ClosesTheAuditTrails(t *testing.T) {
	isolateShared(t)
	dir := t.TempDir()
	if _, err := NewServiceAudit(ServiceAuthConfig{AuditLog: filepath.Join(dir, "audit.log"), ServiceName: "svc"}); err != nil {
		t.Fatal(err)
	}
	if got := descriptorsUnder(t, dir); got != 2 {
		t.Fatalf("%d descriptors in the log directory, want the root and the file", got)
	}
	files := auditFilesOpen.Value()
	forgetShared()
	if got := descriptorsUnder(t, dir); got != 0 {
		t.Fatalf("%d descriptors left in the log directory by a process that forgot its trails", got)
	}
	if got := files - auditFilesOpen.Value(); got != 1 {
		t.Fatalf("the gauge of open audit files fell by %v, want 1", got)
	}
}

// S3: two roads that meet the same new key at the same moment make one
// fetch between them. A refetch that finds the keys already fetched since it
// looked does not fetch again.
func TestJWKS_ARefetchSomebodyElseJustMadeIsNotMadeAgain(t *testing.T) {
	isolateShared(t)
	fi := newFakeIssuer(t)
	k1 := fi.addKey(t, true)
	a, err := NewJWKSVerifier(fi.srv.URL, "a", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewJWKSVerifier(fi.srv.URL, "b", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := a.Authenticate(ctx, bearerReq(fi.token(t, k1, "a"))); err != nil {
		t.Fatal(err)
	}
	k2 := fi.addKey(t, true)
	before := fi.requests.Load()
	// Road b looked at the keys before road a fetched the new one: by the
	// time it holds the fetch lock the keys have moved on.
	_, _, seen := b.lookup(k2)
	if _, err := a.Authenticate(ctx, bearerReq(fi.token(t, k2, "a"))); err != nil {
		t.Fatal(err)
	}
	b.refresh(ctx, true, seen)
	if got := fi.requests.Load() - before; got != 2 {
		t.Fatalf("%d requests at the issuer for one new key met by two roads, want one fetch (2)", got)
	}
	if _, ok, _ := b.lookup(k2); !ok {
		t.Fatal("road b does not have the key road a fetched")
	}
}

// S5. The key of the roads' HTTP client for the issuer is what the transport
// is made from: internal TLS on or off, the CA file, the profile. The same
// settings give the same client; any of them changed gives another.
func TestOIDCHTTPClient_OneForItsSettings(t *testing.T) {
	isolateShared(t)
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	dir := t.TempDir()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	ca1, ca2 := filepath.Join(dir, "ca1.pem"), filepath.Join(dir, "ca2.pem")
	for _, p := range []string{ca1, ca2} {
		if err := os.WriteFile(p, caPEM, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	get := func(enabled, ca, profile string) *http.Client {
		t.Helper()
		t.Setenv(pqtls.EnvEnabled, enabled)
		t.Setenv(pqtls.EnvCACert, ca)
		t.Setenv(pqtls.EnvProfile, profile)
		c, err := oidcHTTPClient()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	off := get("false", "", "")
	if get("false", "", "") != off {
		t.Fatal("the same settings gave two clients")
	}
	on1 := get("true", ca1, "")
	if on1 == off {
		t.Fatal("a client made without the deployment CA is used with internal TLS on")
	}
	if get("true", ca1, "") != on1 {
		t.Fatal("the same settings gave two clients")
	}
	on2 := get("true", ca2, "")
	if on2 == on1 {
		t.Fatal("a client that trusts one CA file is used for another")
	}
	if strict := get("true", ca2, "strict"); strict == on2 {
		t.Fatal("a client of one profile is used for another")
	}
	if held, built := oidcClients.count(); held != 4 || built != 4 {
		t.Fatalf("%d clients held, %d built, want 4 and 4", held, built)
	}
	// With TLS on and no CA the client cannot be made, and none is kept.
	t.Setenv(pqtls.EnvCACert, "")
	t.Setenv(pqtls.EnvProfile, "")
	if _, err := oidcHTTPClient(); err == nil {
		t.Fatal("a client was made with internal TLS on and no CA")
	}
	if held, _ := oidcClients.count(); held != 4 {
		t.Fatal("a client that could not be made was kept")
	}
}

// S5. First use of every shared thing by many goroutines at once: one of
// each is built, every caller holds the same one, nobody waits for ever. The
// race detector holds the tables' locks to it.
func TestShared_FirstUseByManyAtOnce(t *testing.T) {
	for round := 0; round < 10; round++ {
		isolateShared(t)
		cfg, _ := serviceHandlerFixture(t)
		fi := newFakeIssuer(t)
		fi.addKey(t, true)
		_, pools := useFakeWell(t)
		dir := t.TempDir()
		canary := filepath.Join(dir, "canary.sha256")
		writeCanaries(t, canary, newKey(t))
		store := filepath.Join(dir, "keys.jsonl")
		if _, err := GenerateKeyPair(dir, "me"); err != nil {
			t.Fatal(err)
		}
		keyFile := filepath.Join(dir, "me.key")
		forgetShared()

		const n = 48
		var wg sync.WaitGroup
		tds := make([]*TrustDir, n)
		cans := make([]*canarySet, n)
		files := make([]apiKeyBackend, n)
		wells := make([]apiKeyBackend, n)
		srcs := make([]*jwksSource, n)
		clients := make([]*http.Client, n)
		mints := make([]*ServiceTokenMinter, n)
		errs := make([]error, n)
		start := make(chan struct{})
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				var err error
				note := func(e error) {
					if e != nil && err == nil {
						err = e
					}
				}
				td, e := NewTrustDir(cfg.TrustDir)
				note(e)
				tds[i] = td
				cs, e := loadCanaries(canary)
				note(e)
				cans[i] = cs
				fs, e := NewFileAPIKeyStore(store)
				note(e)
				if e == nil {
					files[i] = fs.(*apiKeyStore).b
				}
				ws, e := OpenAPIKeyStore(context.Background(), "well")
				note(e)
				if e == nil {
					wells[i] = ws.(*apiKeyStore).b
				}
				c, e := oidcHTTPClient()
				note(e)
				clients[i] = c
				v, e := NewJWKSVerifier(fi.srv.URL, "svc", c, 0)
				note(e)
				if e == nil {
					srcs[i] = v.jwksSource
				}
				m, e := LoadServiceTokenMinter("me", keyFile)
				note(e)
				mints[i] = m
				if e == nil {
					_, e = m.Mint("wotan")
					note(e)
				}
				errs[i] = err
			}()
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		close(start)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			t.Fatal("first use by many goroutines did not come back in 20 s")
		}
		for i := 0; i < n; i++ {
			if errs[i] != nil {
				t.Fatalf("round %d, caller %d: %v", round, i, errs[i])
			}
			if tds[i] != tds[0] || cans[i] != cans[0] || files[i] != files[0] || wells[i] != wells[0] || srcs[i] != srcs[0] || clients[i] != clients[0] || mints[i] != mints[0] {
				t.Fatalf("round %d: caller %d holds another one than caller 0", round, i)
			}
		}
		if got := pools.Load(); got != 1 {
			t.Fatalf("round %d: %d pools to the Well", round, got)
		}
		for _, c := range []func() (int, int){trustDirs.count, canarySets.count, fileKeyStores.count, wellKeyStores.count, jwksSources.count, oidcClients.count} {
			if held, built := c(); held != 1 || built != 1 {
				t.Fatalf("round %d: a table holds %d, built %d", round, held, built)
			}
		}
		if mints[0].signed != 1 {
			t.Fatalf("round %d: %d tokens signed for one target", round, mints[0].signed)
		}
	}
}

// S5. A replaced key file is told by each part of its state alone: a new
// file of the same size and time (the inode), and the same file written over
// (the time).
func TestLoadServiceTokenMinter_TellsAReplacedKeyByEachPartOfItsState(t *testing.T) {
	isolateShared(t)
	keys, fresh := t.TempDir(), t.TempDir()
	for _, d := range []string{keys, fresh} {
		if _, err := GenerateKeyPair(d, "svc"); err != nil {
			t.Fatal(err)
		}
	}
	keyFile := filepath.Join(keys, "svc.key")
	first, err := LoadServiceTokenMinter("svc", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	// A new file under the name, of the same size, with the old one's time.
	if err := os.Rename(filepath.Join(fresh, "svc.key"), keyFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(keyFile, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	second, err := LoadServiceTokenMinter("svc", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if second == first || second.kid == first.kid {
		t.Fatal("a new file under the key's name, of the same size and time, was not seen")
	}
	// The same file written over with another key: same inode, same size.
	other := t.TempDir()
	if _, err := GenerateKeyPair(other, "svc"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(other, "svc.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyFile, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	later := st.ModTime().Add(time.Hour)
	if err := os.Chtimes(keyFile, later, later); err != nil {
		t.Fatal(err)
	}
	third, err := LoadServiceTokenMinter("svc", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if third == second || third.kid == second.kid {
		t.Fatal("the key file written over in place was not seen")
	}
}

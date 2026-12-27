// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/database"
)

// isolateShared gives a test a process that has built none of the things a
// process has one of, and leaves none of its own behind.
func isolateShared(t *testing.T) {
	t.Helper()
	isolateServiceTrails(t)
	forgetShared()
	t.Cleanup(forgetShared)
}

// The table every constructor uses: one build for a destination, the same
// thing for every caller, a refusal for other settings that names both and
// blames the program, and nothing kept of a build that failed.
func TestShared_OneForADestination(t *testing.T) {
	table := newShared[*int]("thing under test")
	builds := 0
	build := func() (*int, error) { builds++; n := builds; return &n, nil }
	a, built, err := table.get("here", "fast", "a fast setting", build)
	if err != nil || !built {
		t.Fatal(err, built)
	}
	b, built, err := table.get("here", "fast", "a fast setting", build)
	if err != nil || built || a != b || builds != 1 {
		t.Fatalf("a second ask built again or gave another: %v built=%v builds=%d", err, built, builds)
	}
	if _, _, err := table.get("here", "slow", "a slow setting", build); err == nil {
		t.Fatal("other settings for one destination were given the first caller's thing")
	} else {
		for _, want := range []string{"thing under test", "here", "a fast setting", "a slow setting", "fault in the program"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal does not hold %q: %v", want, err)
			}
		}
	}
	if builds != 1 {
		t.Fatalf("a refused ask built: %d", builds)
	}
	if c, built, err := table.get("there", "slow", "a slow setting", build); err != nil || !built || c == a {
		t.Fatalf("another destination shares, or fails: %v", err)
	}
	failing := errors.New("cannot be built")
	if _, _, err := table.get("broken", "", "", func() (*int, error) { return nil, failing }); !errors.Is(err, failing) {
		t.Fatalf("err = %v", err)
	}
	if _, built, err := table.get("broken", "", "", build); err != nil || !built {
		t.Fatalf("a failed build was kept: %v", err)
	}
	if held, n := table.count(); held != 3 || n != 3 {
		t.Fatalf("held %d, built %d, want 3 and 3", held, n)
	}
	table.forget()
	if held, n := table.count(); held != 0 || n != 0 {
		t.Fatalf("after forget: held %d, built %d", held, n)
	}
}

// One trust directory is one set of keys in a process, however its path is
// spelled, read on one interval. Each ask reads the directory as it is, and
// is told when it has gone bad.
func TestNewTrustDir_OneForADirectory(t *testing.T) {
	isolateShared(t)
	cfg, _ := serviceHandlerFixture(t)
	base := t.TempDir()
	linked := filepath.Join(base, "linked")
	if err := os.Symlink(cfg.TrustDir, linked); err != nil {
		t.Fatal(err)
	}
	one, err := NewTrustDir(cfg.TrustDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(cfg.TrustDir))
	relative := filepath.Base(cfg.TrustDir)
	for _, spelling := range []string{cfg.TrustDir, relative, cfg.TrustDir + "/.", cfg.TrustDir + "//", "./" + relative + "/"} {
		again, err := NewTrustDir(spelling)
		if err != nil {
			t.Fatal(err)
		}
		if again != one {
			t.Errorf("%s is a second set of keys for the same directory", spelling)
		}
	}
	if got := one.reads.Load(); got != 6 {
		t.Fatalf("the directory was read %d times for six asks, want 6: each sees it as it is", got)
	}
	// Two verifiers of two roads, after the reload interval: one read.
	clock := time.Now()
	one.now = func() time.Time { return clock }
	clock = clock.Add(trustReloadInterval + time.Second)
	other, err := NewTrustDir(relative) // the second road's
	if err != nil {
		t.Fatal(err)
	}
	before := other.reads.Load()
	clock = clock.Add(trustReloadInterval + time.Second)
	one.refreshIfDue()
	other.refreshIfDue()
	if got := other.reads.Load() - before; got != 1 {
		t.Fatalf("two roads read the directory %d times in one interval, want 1", got)
	}
	// A directory that has gone bad is refused to the next ask, as before,
	// and the set held keeps its keys.
	if err := os.WriteFile(filepath.Join(cfg.TrustDir, "oops.key"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewTrustDir(cfg.TrustDir); err == nil || !strings.Contains(err.Error(), "private key") {
		t.Fatalf("a trust directory with a private key in it was given out: %v", err)
	}
	one.mu.RLock()
	held := len(one.keys)
	one.mu.RUnlock()
	if held != 3 {
		t.Fatalf("the set held lost its keys to a refused read: %d", held)
	}
	if held, built := trustDirs.count(); held != 1 || built != 1 {
		t.Fatalf("the process holds %d trust directories, built %d", held, built)
	}
	_ = linked // another spelling is another reader: TestSharedReaders_ASpellingReadsItsOwnPath
}

// Sharing the keys widens nobody's trust: two verifiers over the one set
// keep their own allowlists and their own audiences.
func TestSharedTrustDir_EachVerifierKeepsItsAllowlist(t *testing.T) {
	isolateShared(t)
	cfg, bearer := serviceHandlerFixture(t)
	verifier := func(allow ...string) *EdDSAVerifier {
		td, err := NewTrustDir(cfg.TrustDir)
		if err != nil {
			t.Fatal(err)
		}
		v, err := NewEdDSAVerifier(EdDSAVerifierConfig{Trust: td, Issuer: EdDSAServiceIssuer, Audience: "svc", AllowCallers: allow})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	http1, grpc := verifier("caller"), verifier("other")
	if http1.trust != grpc.trust {
		t.Fatal("the two verifiers do not share the directory's keys")
	}
	for who, wants := range map[string][2]bool{"caller": {true, false}, "other": {false, true}, "svc": {false, false}} {
		for i, v := range []*EdDSAVerifier{http1, grpc} {
			r := httptest.NewRequest(http.MethodGet, "/x", nil)
			r.Header.Set("Authorization", bearer(who))
			_, err := v.Authenticate(context.Background(), r)
			if (err == nil) != wants[i] {
				t.Errorf("%s at verifier %d: err %v, want allowed=%v", who, i, err, wants[i])
			}
			if !wants[i] && !errors.Is(err, ErrForbidden) {
				t.Errorf("%s at verifier %d: %v, want forbidden by this verifier's own allowlist", who, i, err)
			}
		}
	}
}

// One canary file is one set in a process, rechecked once an interval for
// every guard; each ask reads the file as it is and refuses a malformed one.
func TestLoadCanaries_OneForAFile(t *testing.T) {
	isolateShared(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "canary.sha256")
	if err := os.WriteFile(path, []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	one, err := loadCanaries(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = linked // another spelling is another reader: TestSharedReaders_ASpellingReadsItsOwnPath
	two, err := loadCanaries(dir + "/./canary.sha256")
	if err != nil {
		t.Fatal(err)
	}
	if one != two {
		t.Fatal("two roads hold two sets for one canary file")
	}
	if len(one.hashes) != 1 || one.reads != 2 {
		t.Fatalf("%d hashes after %d reads, want 1 after 2", len(one.hashes), one.reads)
	}
	// Two guards, one interval gone by: the file is looked at once.
	one.mu.Lock()
	one.checked = time.Now().Add(-2 * canaryRecheck)
	one.mu.Unlock()
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	before := one.reads
	one.match(r)
	two.match(r)
	if got := one.reads - before; got != 1 {
		t.Fatalf("two guards looked at the file %d times in one interval, want 1", got)
	}
	// No file named: nothing shared, nothing read.
	a, _ := loadCanaries("")
	b, _ := loadCanaries("")
	if a == b || a.reads != 0 {
		t.Fatal("the empty set is shared, or read something")
	}
	// A file that has gone bad is refused to the next ask.
	if err := os.WriteFile(path, []byte("not a hash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCanaries(path); err == nil || !strings.Contains(err.Error(), "AUTH_CANARY_FILE") {
		t.Fatalf("a malformed canary file was taken: %v", err)
	}
	if len(one.hashes) != 1 {
		t.Fatal("the set held lost its hashes to a refused read")
	}
	if held, built := canarySets.count(); held != 1 || built != 1 {
		t.Fatalf("the process holds %d canary sets, built %d", held, built)
	}
}

// One API-key file is read once for a process: two stores of two roads share
// its records. A store's options stay its own.
func TestNewFileAPIKeyStore_OneReadOfAFile(t *testing.T) {
	isolateShared(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "apikeys.jsonl")
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	early, err := NewFileAPIKeyStore(path, WithAPIKeyClock(func() time.Time { return t0 }))
	if err != nil {
		t.Fatal(err)
	}
	_ = linked // another spelling is another reader: TestSharedReaders_ASpellingReadsItsOwnPath
	late, err := NewFileAPIKeyStore(dir+"//apikeys.jsonl", WithAPIKeyClock(func() time.Time { return t0.Add(2 * time.Hour) }))
	if err != nil {
		t.Fatal(err)
	}
	backend := early.(*apiKeyStore).b.(*fileAPIKeys)
	if late.(*apiKeyStore).b != apiKeyBackend(backend) {
		t.Fatal("two stores of one file do not share its records")
	}
	ctx := context.Background()
	key, _, err := early.Create(ctx, "someone", RoleObserver, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// Each store judges by its own clock.
	if _, err := early.Authenticate(ctx, key); err != nil {
		t.Fatalf("the key is refused by the store whose clock says it is good: %v", err)
	}
	if _, err := late.Authenticate(ctx, key); err == nil {
		t.Fatal("the store whose clock is past the key's end took the other store's clock")
	}
	// The file changed by another process: both stores look, one reads.
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	before := backend.reads
	backend.mu.Unlock()
	for i := 0; i < 5; i++ {
		_, _ = early.Authenticate(ctx, key)
		_, _ = late.Authenticate(ctx, key)
	}
	backend.mu.Lock()
	got := backend.reads - before
	backend.mu.Unlock()
	if got != 1 {
		t.Fatalf("a changed file was read %d times for two stores, want 1", got)
	}
	// A file that has gone bad is refused to the next ask.
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileAPIKeyStore(path); !errors.Is(err, ErrAPIKeyStorePermissions) {
		t.Fatalf("a world-writable store was opened: %v", err)
	}
	if held, built := fileKeyStores.count(); held != 1 || built != 1 {
		t.Fatalf("the process holds %d key files, built %d", held, built)
	}
}

// fakeWell is a database/sql driver that counts its connections and holds
// every query until it is let go: a Well no test has to dial.
type fakeWell struct {
	opened   atomic.Int32
	closed   atomic.Int32
	queries  atomic.Int32
	hold     chan struct{} // closed: queries return
	execFail atomic.Bool   // the table cannot be read
}

func (w *fakeWell) Connect(context.Context) (driver.Conn, error) {
	w.opened.Add(1)
	return &fakeWellConn{w}, nil
}
func (w *fakeWell) Driver() driver.Driver { return fakeWellDriver{} }

type fakeWellDriver struct{}

func (fakeWellDriver) Open(string) (driver.Conn, error) { return nil, errors.New("not used") }

type fakeWellConn struct{ w *fakeWell }

func (c *fakeWellConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (c *fakeWellConn) Close() error                        { c.w.closed.Add(1); return nil }
func (c *fakeWellConn) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }
func (c *fakeWellConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	if c.w.execFail.Load() {
		return nil, errors.New(`relation "api_keys" does not exist`)
	}
	return driver.RowsAffected(0), nil
}
func (c *fakeWellConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	c.w.queries.Add(1)
	select {
	case <-c.w.hold:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return fakeWellRows{}, nil
}

type fakeWellRows struct{}

func (fakeWellRows) Columns() []string {
	return []string{"id", "key_hash", "prefix", "owner", "role", "created_at", "expires_at", "revoked_at", "last_used_at"}
}
func (fakeWellRows) Close() error              { return nil }
func (fakeWellRows) Next([]driver.Value) error { return io.EOF }

// useFakeWell points the Well's API-key store at a fake for one test and
// returns it with the count of pools opened.
func useFakeWell(t *testing.T) (*fakeWell, *atomic.Int32) {
	t.Helper()
	w := &fakeWell{hold: make(chan struct{})}
	var pools atomic.Int32
	saved := connectWell
	connectWell = func(_ context.Context, cfg database.Config) (*sql.DB, error) {
		if cfg.Password == "" {
			return nil, database.ErrMissingCredentials
		}
		pools.Add(1)
		db := sql.OpenDB(w)
		t.Cleanup(func() { _ = db.Close() })
		return db, nil
	}
	t.Cleanup(func() { connectWell = saved })
	t.Setenv("WELL_HOST", "well.test.invalid")
	t.Setenv("AUTH_WELL_PASSWORD", "first-password-of-the-test")
	return w, &pools
}

// One pool to the Well as app_auth for a process, of two connections,
// however many roads look keys up and however hard: two roads used to open
// two pools and four connections. Other settings for the same login, host
// and database are refused, in a line that names no secret.
func TestWellAPIKeyStore_OnePoolAProcess(t *testing.T) {
	isolateShared(t)
	well, pools := useFakeWell(t)
	ctx := context.Background()
	one, err := OpenAPIKeyStore(ctx, "well")
	if err != nil {
		t.Fatal(err)
	}
	two, err := OpenAPIKeyStore(ctx, "well")
	if err != nil {
		t.Fatal(err)
	}
	if one.(*apiKeyStore).b != two.(*apiKeyStore).b {
		t.Fatal("two roads hold two stores on the Well")
	}
	if got := pools.Load(); got != 1 {
		t.Fatalf("%d pools opened to the Well for two roads, want 1", got)
	}
	// A burst of lookups down both roads, every one of them held by the Well.
	key, err := NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := one
			if i%2 == 1 {
				store = two
			}
			_, _ = store.Authenticate(ctx, key)
		}()
	}
	deadline := time.Now().Add(3 * time.Second)
	for well.queries.Load() < wellKeyStoreConns && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // a third connection would have been opened by now
	if got := well.opened.Load(); got != 2 {
		t.Fatalf("%d connections to the Well under a burst down two roads, want 2", got)
	}
	close(well.hold)
	wg.Wait()
	if got := well.opened.Load(); got != wellKeyStoreConns {
		t.Fatalf("%d connections to the Well after the burst, want %d", got, wellKeyStoreConns)
	}

	// The same login, host and database with another password.
	t.Setenv("AUTH_WELL_PASSWORD", "second-password-of-the-test")
	_, err = OpenAPIKeyStore(ctx, "well")
	if err == nil {
		t.Fatal("a second password for the same Well was given the first one's pool")
	}
	for _, want := range []string{"the Well's API-key store", "app_auth@well.test.invalid:5432/unheaded_app", "fault in the program"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not hold %q: %v", want, err)
		}
	}
	for _, secret := range []string{"first-password", "second-password"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the refusal holds a password: %v", err)
		}
	}
	if got := pools.Load(); got != 1 {
		t.Fatalf("a refused ask opened a pool: %d", got)
	}
	// Another database is another destination.
	t.Setenv("AUTH_WELL_DB", "another_db")
	if _, err := OpenAPIKeyStore(ctx, "well"); err != nil || pools.Load() != 2 {
		t.Fatalf("another database shares the pool, or fails: %v (%d pools)", err, pools.Load())
	}
	// With no password nothing is opened and nothing is kept.
	forgetShared()
	t.Setenv("AUTH_WELL_PASSWORD", "")
	if _, err := OpenAPIKeyStore(ctx, "well"); err == nil {
		t.Fatal("a store was opened with no password")
	}
	if held, _ := wellKeyStores.count(); held != 0 {
		t.Fatal("a pool that could not be opened was kept")
	}
}

// A Well whose api_keys cannot be read refuses the start, as before, and the
// pool that found that out is closed and not kept: the next ask, with the
// table there, opens one that works.
func TestWellAPIKeyStore_APoolThatCannotReadItsTableIsNotKept(t *testing.T) {
	isolateShared(t)
	well, pools := useFakeWell(t)
	close(well.hold)
	well.execFail.Store(true)
	if _, err := OpenAPIKeyStore(context.Background(), "well"); err == nil || !strings.Contains(err.Error(), "api_keys is not readable") {
		t.Fatalf("a store was opened on a Well with no api_keys: %v", err)
	}
	if held, _ := wellKeyStores.count(); held != 0 {
		t.Fatal("the pool that could not read its table was kept")
	}
	if well.opened.Load() != well.closed.Load() {
		t.Fatalf("%d connections opened and %d closed: the refused pool was left open", well.opened.Load(), well.closed.Load())
	}
	well.execFail.Store(false)
	if _, err := OpenAPIKeyStore(context.Background(), "well"); err != nil {
		t.Fatalf("the next ask, with the table there: %v", err)
	}
	if held, _ := wellKeyStores.count(); held != 1 || pools.Load() != 2 {
		t.Fatalf("held %d, %d pools opened, want 1 and 2", held, pools.Load())
	}
}

// One issuer's keys are fetched once for a process and a burst of unknown
// kids costs the issuer one refetch, down however many verifiers. The
// verifiers keep their own audience and their own cap on a token's life.
func TestJWKS_OneSourceAnIssuer(t *testing.T) {
	isolateShared(t)
	fi := newFakeIssuer(t)
	kid := fi.addKey(t, true)
	cuirass, err := NewJWKSVerifier(fi.srv.URL, "cuirass", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	sword, err := NewJWKSVerifier(fi.srv.URL+"/", "sword", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if cuirass.jwksSource != sword.jwksSource {
		t.Fatal("two verifiers of one issuer hold two sets of its keys")
	}
	ctx := context.Background()
	if _, err := cuirass.Authenticate(ctx, bearerReq(fi.token(t, kid, "cuirass"))); err != nil {
		t.Fatal(err)
	}
	if _, err := sword.Authenticate(ctx, bearerReq(fi.token(t, kid, "sword"))); err != nil {
		t.Fatal(err)
	}
	if got := fi.requests.Load(); got != 2 {
		t.Fatalf("%d requests at the issuer for two verifiers' first tokens, want 2 (one discovery, one key set)", got)
	}
	// Sharing the keys widens nothing: each verifier takes its own audience.
	if _, err := sword.Authenticate(ctx, bearerReq(fi.token(t, kid, "cuirass"))); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a token for cuirass at sword's verifier: %v, want forbidden", err)
	}
	if _, err := cuirass.Authenticate(ctx, bearerReq(fi.token(t, kid, "sword"))); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a token for sword at cuirass's verifier: %v, want forbidden", err)
	}
	// And its own cap on a token's lifetime.
	cuirass.SetMaxLifetime(time.Minute)
	if _, err := cuirass.Authenticate(ctx, bearerReq(fi.token(t, kid, "cuirass"))); err == nil {
		t.Fatal("a 15-minute token passed a one-minute cap")
	}
	if _, err := sword.Authenticate(ctx, bearerReq(fi.token(t, kid, "sword"))); err != nil {
		t.Fatalf("one verifier's cap reached the other: %v", err)
	}
	// A flood of kids the issuer never published, down both verifiers.
	ghost := fi.addKey(t, false)
	before := fi.requests.Load()
	for i := 0; i < 50; i++ {
		v, aud := cuirass, "cuirass"
		if i%2 == 1 {
			v, aud = sword, "sword"
		}
		if _, err := v.Authenticate(ctx, bearerReq(fi.token(t, ghost, aud))); !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("unpublished kid: %v", err)
		}
	}
	// Fewer when a refetch ran out of time on a loaded machine; never more.
	if got := fi.requests.Load() - before; got < 1 || got > 4 {
		t.Fatalf("50 unknown kids down two verifiers made %d requests at the issuer, want at most one refetch for each verifier (4)", got)
	}
	// Other settings for the same issuer and client: refused when asked for.
	if _, err := NewJWKSVerifier(fi.srv.URL, "tyrin", nil, time.Minute); err == nil {
		t.Fatal("another key lifetime for one issuer was given the first one's")
	} else {
		for _, want := range []string{"OIDC issuer", fi.srv.URL, "10m0s", "1m0s", "fault in the program"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal does not hold %q: %v", want, err)
			}
		}
	}
	// Whether plain http is allowed is a setting too.
	if _, err := NewJWKSVerifier("https://auth.example.com", "cuirass", nil, 0, WithPlainHTTPIssuer()); err != nil {
		t.Fatal(err)
	}
	if _, err := NewJWKSVerifier("https://auth.example.com", "sword", nil, 0); err == nil || !strings.Contains(err.Error(), "plain http to any host") {
		t.Fatalf("a caller that forbids plain http was given a source that allows it: %v", err)
	}
	// Another HTTP client is another way of trusting the issuer: its own keys.
	own, err := NewJWKSVerifier(fi.srv.URL, "cuirass", fi.srv.Client(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if own.jwksSource == cuirass.jwksSource {
		t.Fatal("keys fetched by one HTTP client were given to a verifier told to use another")
	}
	again, err := NewJWKSVerifier(fi.srv.URL, "sword", fi.srv.Client(), 0)
	if err != nil || again.jwksSource != own.jwksSource {
		t.Fatalf("the same client for the same issuer is a second source (%v)", err)
	}
	if held, built := jwksSources.count(); held != 3 || built != 3 {
		t.Fatalf("the process holds %d key sources, built %d, want 3 (two clients of one issuer, and the other issuer)", held, built)
	}
}

// One minter for a key file in a process: the key is read once and a
// target's token is signed once, whoever asks and however many at a time.
// A key replaced on disk is seen by the next load, and not by a minter
// already held, as before there was one for all.
func TestLoadServiceTokenMinter_OneForAKeyFile(t *testing.T) {
	isolateShared(t)
	keys := t.TempDir()
	if _, err := GenerateKeyPair(keys, "svc"); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(keys, "svc.key")
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(keys, linked); err != nil {
		t.Fatal(err)
	}
	reads := privateKeyReads.Load()
	one, err := LoadServiceTokenMinter("svc", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(keys)
	for _, spelling := range []string{keyFile, "svc.key", keys + "/./svc.key"} {
		for i := 0; i < 3; i++ {
			again, err := LoadServiceTokenMinter("svc", spelling)
			if err != nil {
				t.Fatal(err)
			}
			if again != one {
				t.Fatalf("%s gave a second minter for the same key", spelling)
			}
		}
	}
	if got := privateKeyReads.Load() - reads; got != 1 {
		t.Fatalf("the private key was read %d times for ten loads, want 1", got)
	}
	// One key is one identity.
	if _, err := LoadServiceTokenMinter("someone-else", keyFile); err == nil {
		t.Fatal("one key file mints under two names")
	} else {
		for _, want := range []string{keyFile, `"svc"`, `"someone-else"`, "fault in the program"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal does not hold %q: %v", want, err)
			}
		}
	}
	// Many at once for one target: one signature. For eight targets: eight.
	var wg sync.WaitGroup
	tokens := make([]string, 64)
	for i := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := LoadServiceTokenMinter("svc", keyFile)
			if err != nil {
				t.Error(err)
				return
			}
			tokens[i], err = m.Mint("wotan")
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for i := range tokens {
		if tokens[i] != tokens[0] || tokens[i] == "" {
			t.Fatalf("goroutine %d got another token for the same target", i)
		}
	}
	if one.signed != 1 {
		t.Fatalf("%d tokens signed for 64 asks for one target at once, want 1", one.signed)
	}
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := one.Mint(fmt.Sprintf("target-%d", i%8)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if one.signed != 9 {
		t.Fatalf("%d tokens signed for nine targets, want 9", one.signed)
	}

	// The key is replaced on disk (unheaded-keygen writes a new file over it).
	fresh := t.TempDir()
	if _, err := GenerateKeyPair(fresh, "svc"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(fresh, "svc.key"), keyFile); err != nil {
		t.Fatal(err)
	}
	reads = privateKeyReads.Load()
	rotated, err := LoadServiceTokenMinter("svc", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if rotated == one || rotated.kid == one.kid {
		t.Fatal("a load after the key was replaced gave the minter of the old key")
	}
	if again, err := LoadServiceTokenMinter("svc", "./svc.key"); err != nil || again != rotated {
		t.Fatalf("the next load is not the new key's minter (%v)", err)
	}
	_ = linked // another spelling is another reader: TestSharedReaders_ASpellingReadsItsOwnPath
	if got := privateKeyReads.Load() - reads; got != 1 {
		t.Fatalf("the replaced key was read %d times for two loads, want 1", got)
	}
	// A minter already held keeps the key it was made with, as it always did.
	tok, err := one.Mint("after-rotation")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(decodeJWTHeader(t, tok), one.kid) {
		t.Fatal("a held minter changed its key under its holder")
	}
	// A key file that has gone bad is refused, and the minter held stays.
	if err := os.Chmod(keyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadServiceTokenMinter("svc", keyFile); !errors.Is(err, ErrKeyPermissions) {
		t.Fatalf("a key others can read was loaded: %v", err)
	}
}

func decodeJWTHeader(t *testing.T, tok string) string {
	t.Helper()
	head, _, _ := strings.Cut(tok, ".")
	b, err := base64.RawURLEncoding.DecodeString(head)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every road a service builds its auth by, in one process against one
// configuration: the HTTP chain twice (NewServiceHandler, NewServiceChain),
// the gRPC path's authenticator, and SetupMiddleware. The process ends with
// one of each thing: one pool to the Well with two connections, one set of
// the trust directory's keys, one canary set, one source of the issuer's
// keys behind one HTTP client, one audit trail. A flood of unknown kids
// down every road costs the issuer what it costs down one.
func TestServiceRoads_OneOfEach(t *testing.T) {
	isolateShared(t)
	withAuditStderr(t)
	well, pools := useFakeWell(t)
	close(well.hold) // lookups return at once here
	fi := newFakeIssuer(t)
	ghost := fi.addKey(t, false)
	cfg, _ := serviceHandlerFixture(t)
	dir := t.TempDir()
	cfg.OIDCIssuerURL = fi.srv.URL
	cfg.APIKeyStore = "well"
	cfg.CanaryFile = filepath.Join(dir, "canary.sha256")
	cfg.AuditLog = filepath.Join(dir, "auth-audit.log")
	if err := os.WriteFile(cfg.CanaryFile, []byte(strings.Repeat("cd", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	goroutines := runtime.NumGoroutine()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	var roads []func(*http.Request)
	handler, err := NewServiceHandler(ok, cfg, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	roads = append(roads, func(r *http.Request) { handler.ServeHTTP(httptest.NewRecorder(), r) })
	chain, err := NewServiceChain(cfg, ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	chained := chain(ok)
	roads = append(roads, func(r *http.Request) { chained.ServeHTTP(httptest.NewRecorder(), r) })
	authn, err := NewServiceAuthenticator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	roads = append(roads, func(r *http.Request) { _, _ = authn.Authenticate(r.Context(), r) })
	setup := SetupMiddleware(cfg)
	if setup == nil {
		t.Fatal("SetupMiddleware gave nothing")
	}
	wrapped := setup(ok)
	roads = append(roads, func(r *http.Request) { wrapped.ServeHTTP(httptest.NewRecorder(), r) })

	for what, count := range map[string]func() (int, int){
		"pools to the Well": wellKeyStores.count, "trust directories": trustDirs.count, "canary sets": canarySets.count,
		"sources of the issuer's keys": jwksSources.count, "HTTP clients for the issuer": oidcClients.count,
	} {
		if held, built := count(); held != 1 || built != 1 {
			t.Errorf("%d roads: the process holds %d %s and built %d, want 1 and 1", len(roads), held, what, built)
		}
	}
	if got := pools.Load(); got != 1 {
		t.Errorf("%d pools opened to the Well for %d roads, want 1", got, len(roads))
	}
	serviceTrails.Lock()
	trails := map[*AuditLogger]bool{}
	for _, l := range serviceTrails.byName {
		trails[l] = true
	}
	serviceTrails.Unlock()
	if len(trails) != 1 {
		t.Errorf("%d audit trails for %d roads, want 1", len(trails), len(roads))
	}
	// What building the roads started and left running: the one pool's
	// opener. Four pools used to leave four.
	if started := runtime.NumGoroutine() - goroutines; started > 1 {
		t.Errorf("building %d roads left %d goroutines running, want at most the one pool's", len(roads), started)
	}

	// A flood of tokens with a kid the issuer never published, and of API
	// keys the Well does not hold, down every road in turn.
	key, err := NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
		if (i/len(roads))%2 == 0 { // every road gets both kinds
			r.Header.Set("Authorization", "Bearer "+fi.token(t, ghost, cfg.ServiceName))
		} else {
			r.Header.Set("X-API-Key", key)
		}
		roads[i%len(roads)](r)
	}
	if got := fi.requests.Load(); got != 10 {
		t.Errorf("100 unknown kids down %d roads made %d requests at the issuer, want 10 (the first fetch, and one refetch for each road)", len(roads), got)
	}
	if got := well.opened.Load(); got > wellKeyStoreConns {
		t.Errorf("%d connections to the Well for %d roads, want at most %d", got, len(roads), wellKeyStoreConns)
	}
	if well.queries.Load() == 0 {
		t.Error("no road looked a key up in the Well: the test does not reach the store")
	}
	_, builtDirs := trustDirs.count()
	_, builtCanaries := canarySets.count()
	t.Logf("NUMBERS %d roads: %d pools and %d connections to the Well, %d requests at the issuer, %d sets of the trust directory's keys, %d canary sets, %d audit trails, %d goroutines more than before the roads were built (after the traffic)",
		len(roads), pools.Load(), well.opened.Load(), fi.requests.Load(), builtDirs, builtCanaries, len(trails), runtime.NumGoroutine()-goroutines)
}

// TestNobodyElseBuildsWhatAProcessHasOneOf: outside pkg/auth nothing builds
// one of the things a process has one of by a road of its own. The
// constructors that share (NewTrustDir, NewJWKSVerifier, OpenAPIKeyStore,
// NewFileAPIKeyStore, LoadServiceTokenMinter) are free to call: the table is
// inside them. What fails a non-test Go file is a way round them:
//
//   - NewServiceTokenMinter: a minter made by hand around a key read by
//     hand, with a token cache of its own;
//   - NewWellAPIKeyStore: a store on a pool the caller opened;
//   - AppAuthConfig, the login of the Well's API-key store, named anywhere
//     but in pkg/database (which defines it) and in the session admin's own
//     connection (pkg/bff/sessions, a command-line tool's login);
//   - a TrustDir, JWKSVerifier or ServiceTokenMinter made as a literal or
//     with new: an empty one that no table knows;
//   - authtest.Isolate, which empties the tables: a test's, never a
//     program's.
func TestNobodyElseBuildsWhatAProcessHasOneOf(t *testing.T) {
	root := filepath.Join("..", "..")
	own, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			if abs, _ := filepath.Abs(path); abs == own {
				return filepath.SkipDir
			}
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata", "target":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil // the build judges it
		}
		files++
		rel, _ := filepath.Rel(root, path)
		for _, fault := range secondConstructorFaults(fset, f, filepath.ToSlash(rel)) {
			t.Errorf("%s", fault)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 900 {
		t.Fatalf("parsed only %d files from the repository's root: the walk is broken", files)
	}
}

// appAuthConfigAllowed is where the Well's app_auth login may be named.
var appAuthConfigAllowed = map[string]string{
	"pkg/database/config.go":   "defines it",
	"pkg/bff/sessions/well.go": "OpenWellAdmin: the session admin tool's own connection, one for its run",
}

// secondConstructorFaults is where f, at rel in the repository, builds by a
// road of its own what a process has one of.
func secondConstructorFaults(fset *token.FileSet, f *ast.File, rel string) []string {
	var out []string
	single := map[string]bool{"TrustDir": true, "JWKSVerifier": true, "ServiceTokenMinter": true}
	typeName := func(e ast.Expr) string {
		switch v := e.(type) {
		case *ast.Ident:
			return v.Name
		case *ast.SelectorExpr:
			return v.Sel.Name
		}
		return ""
	}
	authtestName := "" // what this file calls pkg/auth/authtest, if it imports it
	for _, imp := range f.Imports {
		if strings.Trim(imp.Path.Value, `"`) == "unheaded/pkg/auth/authtest" {
			authtestName = "authtest"
			if imp.Name != nil {
				authtestName = imp.Name.Name
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Ident:
			switch v.Name {
			case "Isolate":
				if authtestName != "" {
					out = append(out, fmt.Sprintf("%s: authtest.Isolate is named outside a test: it empties what the process holds one of", fset.Position(v.Pos())))
				}
			case "NewServiceTokenMinter":
				out = append(out, fmt.Sprintf("%s: NewServiceTokenMinter is named: a service's minter comes from auth.LoadServiceTokenMinter, one for its key in the process", fset.Position(v.Pos())))
			case "NewWellAPIKeyStore":
				out = append(out, fmt.Sprintf("%s: NewWellAPIKeyStore is named: the Well's API-key store comes from auth.OpenAPIKeyStore, one pool for the process", fset.Position(v.Pos())))
			case "AppAuthConfig":
				if _, ok := appAuthConfigAllowed[rel]; !ok {
					out = append(out, fmt.Sprintf("%s: AppAuthConfig is named: a second connection to the Well as app_auth; the API-key store's pool is auth.OpenAPIKeyStore's", fset.Position(v.Pos())))
				}
			}
		case *ast.CompositeLit:
			if name := typeName(v.Type); single[name] {
				out = append(out, fmt.Sprintf("%s: a %s is made as a literal: no table knows it; use its constructor", fset.Position(v.Pos()), name))
			}
		case *ast.CallExpr:
			if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "new" && len(v.Args) == 1 {
				if name := typeName(v.Args[0]); single[name] {
					out = append(out, fmt.Sprintf("%s: a %s is made with new: no table knows it; use its constructor", fset.Position(v.Pos()), name))
				}
			}
		}
		return true
	})
	return out
}

// The rule sees each way round a constructor, under any import name, and
// nothing in a file that uses the constructors that share.
func TestNobodyElseBuildsWhatAProcessHasOneOf_SeesEachFault(t *testing.T) {
	faulty := map[string]string{
		"a minter by hand": `package x
import "unheaded/pkg/auth"
func f(k string) { priv, kid, _ := auth.LoadPrivateKey(k); m, _ := auth.NewServiceTokenMinter("x", priv, kid, nil); _ = m }`,
		"a minter by hand, as a value under another import name": `package x
import a "unheaded/pkg/auth"
var mk = a.NewServiceTokenMinter`,
		"a store on a pool of one's own": `package x
import (
	"context"
	"database/sql"
	"unheaded/pkg/auth"
)
func f(db *sql.DB) { s, _ := auth.NewWellAPIKeyStore(context.Background(), db); _ = s }`,
		"a second connection as app_auth": `package x
import (
	"context"
	"unheaded/pkg/database"
)
func f() { db, _ := database.Connect(context.Background(), database.AppAuthConfig()); _ = db }`,
		"the login taken as a value": `package x
import db "unheaded/pkg/database"
var cfg = db.AppAuthConfig`,
		"an empty trust directory": `package x
import "unheaded/pkg/auth"
func f() *auth.TrustDir { return &auth.TrustDir{} }`,
		"an empty verifier, dot-imported": `package x
import . "unheaded/pkg/auth"
func f() *JWKSVerifier { return &JWKSVerifier{} }`,
		"an empty minter with new": `package x
import "unheaded/pkg/auth"
func f() *auth.ServiceTokenMinter { return new(auth.ServiceTokenMinter) }`,
		"the tables emptied by a program": `package x
import (
	"testing"
	"unheaded/pkg/auth/authtest"
)
func f() { authtest.Isolate(new(testing.T)) }`,
		"the tables emptied by a program, under another import name, as a value": `package x
import at "unheaded/pkg/auth/authtest"
var forget = at.Isolate`,
	}
	for how, src := range faulty {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", src, 0)
		if err != nil {
			t.Fatalf("%s: %v", how, err)
		}
		if got := secondConstructorFaults(fset, f, "cmd/x/x.go"); len(got) == 0 {
			t.Errorf("not seen: %s\n%s", how, src)
		}
	}
	clean := `package x
import (
	"context"
	"unheaded/pkg/auth"
)
type holder struct {
	trust  *auth.TrustDir
	minter *auth.ServiceTokenMinter
	users  *auth.JWKSVerifier
}
func f(dir, key, issuer string) (*holder, error) {
	td, err := auth.NewTrustDir(dir)
	if err != nil { return nil, err }
	m, err := auth.LoadServiceTokenMinter("x", key)
	if err != nil { return nil, err }
	v, err := auth.NewJWKSVerifier(issuer, "x", nil, 0)
	if err != nil { return nil, err }
	if _, err := auth.OpenAPIKeyStore(context.Background(), "well"); err != nil { return nil, err }
	return &holder{trust: td, minter: m, users: v}, nil
}`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", clean, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := secondConstructorFaults(fset, f, "cmd/x/x.go"); len(got) != 0 {
		t.Errorf("a file that uses the sharing constructors is faulted: %v", got)
	}
	// The two places that may name the login.
	login := `package sessions
import "unheaded/pkg/database"
var cfg = database.AppAuthConfig()`
	f, err = parser.ParseFile(fset, "well.go", login, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := secondConstructorFaults(fset, f, "pkg/bff/sessions/well.go"); len(got) != 0 {
		t.Errorf("the session admin's own login is faulted: %v", got)
	}
	if got := secondConstructorFaults(fset, f, "pkg/bff/sessions/other.go"); len(got) != 1 {
		t.Errorf("the login named in another file of that package is not faulted: %v", got)
	}
}

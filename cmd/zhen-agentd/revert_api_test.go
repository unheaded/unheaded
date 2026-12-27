// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/pkg/champion"
)

// S-KEY-GATE Step 143: the API revert, with a fake issuer.

// SnapshotsOfAction over the executor rig's rows.
func (s *execSnaps) SnapshotsOfAction(_ context.Context, actionID int64) ([]champion.SnapshotRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []champion.SnapshotRecord
	for _, r := range s.recs {
		if r.ActionID == actionID {
			out = append(out, r)
		}
	}
	return out, nil
}

// fakeKeys passes the assertion "good" over the challenge it was begun with.
type fakeKeys struct {
	mu       sync.Mutex
	begun    map[string][]byte // user -> last challenge
	authTime int64             // the last Begin's
	verifies int
}

func (k *fakeKeys) Begin(_ context.Context, user string, authTime int64, chal []byte) (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.begun == nil {
		k.begun = map[string][]byte{}
	}
	k.begun[user], k.authTime = chal, authTime
	return json.RawMessage(`{"challenge":"` + base64.RawURLEncoding.EncodeToString(chal) + `"}`), nil
}

func (k *fakeKeys) Verify(_ context.Context, user string, chal []byte, a json.RawMessage) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.verifies++
	if string(a) != `"good"` || !bytes.Equal(k.begun[user], chal) {
		return "", errors.New("mfa_failed")
	}
	return "yubikey-5", nil
}

// asIdentity authenticates every request as id.
type asIdentity struct{ id *auth.Identity }

func (a asIdentity) Authenticate(context.Context, *http.Request) (*auth.Identity, error) {
	if a.id == nil {
		return nil, auth.ErrUnauthenticated
	}
	return a.id, nil
}

type revertRig struct {
	*execRig
	api  *revertAPI
	keys *fakeKeys
	file string
	act  int64
}

func newRevertRig(t *testing.T) *revertRig {
	t.Helper()
	r := newExecRig(t)
	f := filepath.Join(r.root, "a.txt")
	if err := os.WriteFile(f, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.queue(idA, f, "new", r.sign, nil)
	r.x.tick(context.Background())
	if r.store.rows[idA].Status != "executed" {
		t.Fatalf("write: %s\n%s", r.store.rows[idA].Status, r.log)
	}
	act := r.specFor(f, "new").ActionID
	k := &fakeKeys{}
	api := &revertAPI{root: r.root, fronts: []string{"dashboard-backend"}, snaps: &r.snaps, newChampion: r.x.newChampion,
		keys: k, audit: &r.audit, now: time.Now}
	return &revertRig{execRig: r, api: api, keys: k, file: f, act: act}
}

func admin() *auth.Identity {
	return &auth.Identity{Subject: "dashboard-backend", Roles: []string{auth.RoleService},
		Extra: map[string]string{"auth_method": "eddsa", "act": "stevie", "act_roles": "admin", "act_amr": "pwd,hwk", "act_auth_time": "1800000000"}}
}

func (rr *revertRig) do(id *auth.Identity, method, path, body string) (int, map[string]any) {
	rr.t.Helper()
	mux := http.NewServeMux()
	rr.api.register(mux, func(_ string, h http.Handler) http.Handler { return h })
	h := auth.Middleware(asIdentity{id})(mux)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (rr *revertRig) challenge(id *auth.Identity, act int64) (int, map[string]any) {
	return rr.do(id, http.MethodGet, revertCallPrefix+itoa(act)+"/revert-challenge", "")
}

func (rr *revertRig) revert(id *auth.Identity, act int64, nonce, assertion string) (int, map[string]any) {
	b, _ := json.Marshal(map[string]any{"nonce": nonce, "assertion": json.RawMessage(assertion)})
	return rr.do(id, http.MethodPost, revertCallPrefix+itoa(act)+"/revert", string(b))
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestRevertAPI(t *testing.T) {
	rr := newRevertRig(t)
	code, out := rr.challenge(admin(), rr.act)
	if code != 200 {
		t.Fatalf("challenge: %d %v", code, out)
	}
	spec := rr.specFor(rr.file, "new")
	if out["path"] != "a.txt" || out["expect_sha256"] != spec.ExpectSHA {
		t.Fatalf("challenge body %v", out)
	}
	// The challenge binds the whole spec and the nonce.
	nonce := out["nonce"].(string)
	chal, _ := base64.RawURLEncoding.DecodeString(out["challenge"].(string))
	if !bytes.Equal(chal, rr.keys.begun["stevie"]) || len(chal) != 32 {
		t.Fatal("the issuer was not asked for this challenge")
	}
	code, out = rr.revert(admin(), rr.act, nonce, `"good"`)
	if code != 200 || out["credential"] != "yubikey-5" {
		t.Fatalf("revert: %d %v", code, out)
	}
	if b, _ := os.ReadFile(rr.file); string(b) != "old" {
		t.Fatalf("file after the revert: %q", b)
	}
	if a := rr.audit.actions(); !strings.HasSuffix(a, "api_revert_executed") {
		t.Fatalf("audit %s", a)
	}
	last := rr.audit.recs[len(rr.audit.recs)-1]
	if last.DecidedBy != "stevie" || last.DeviceKey != "yubikey-5" {
		t.Fatalf("the audit row does not name the person and key: %+v", last)
	}
	// The nonce is spent.
	if code, _ := rr.revert(admin(), rr.act, nonce, `"good"`); code != 401 {
		t.Fatalf("a used nonce: %d", code)
	}
}

func TestRevertAPIRefuses(t *testing.T) {
	rr := newRevertRig(t)
	with := func(mod func(*auth.Identity)) *auth.Identity { id := admin(); mod(id); return id }
	for name, tc := range map[string]struct {
		id   *auth.Identity
		want int
	}{
		"no identity":                    {nil, 401},
		"a plain service token (no act)": {with(func(i *auth.Identity) { delete(i.Extra, "act") }), 403},
		"a front not named":              {with(func(i *auth.Identity) { i.Subject = "kanban-app" }), 403},
		"a person who is not an admin":   {with(func(i *auth.Identity) { i.Extra["act_roles"] = "operator" }), 403},
		"a session without hwk":          {with(func(i *auth.Identity) { i.Extra["act_amr"] = "pwd" }), 403},
		"a user, not a service":          {with(func(i *auth.Identity) { i.Roles = []string{auth.RoleAdmin} }), 403},
	} {
		if code, _ := rr.challenge(tc.id, rr.act); code != tc.want {
			t.Errorf("challenge, %s: %d, want %d", name, code, tc.want)
		}
		if code, _ := rr.revert(tc.id, rr.act, "x", `"good"`); code != tc.want {
			t.Errorf("revert, %s: %d, want %d", name, code, tc.want)
		}
	}
	// A nonce of another action; an expired nonce; an assertion the issuer
	// rejects; a file changed since the challenge.
	_, out := rr.challenge(admin(), rr.act)
	if code, _ := rr.revert(admin(), rr.act+1000, out["nonce"].(string), `"good"`); code != 401 {
		t.Errorf("a nonce of another action: %d", code)
	}
	_, out = rr.challenge(admin(), rr.act)
	rr.api.now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	if code, _ := rr.revert(admin(), rr.act, out["nonce"].(string), `"good"`); code != 401 {
		t.Errorf("an expired nonce: %d", code)
	}
	rr.api.now = time.Now
	_, out = rr.challenge(admin(), rr.act)
	if code, _ := rr.revert(admin(), rr.act, out["nonce"].(string), `"bad"`); code != 401 {
		t.Errorf("an assertion the issuer rejects: %d", code)
	}
	_, out = rr.challenge(admin(), rr.act)
	if err := os.WriteFile(rr.file, []byte("by hand"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := rr.revert(admin(), rr.act, out["nonce"].(string), `"good"`); code != 409 {
		t.Errorf("a file changed since: %d", code)
	}
	if b, _ := os.ReadFile(rr.file); string(b) != "by hand" {
		t.Errorf("a stale revert wrote: %q", b)
	}
	// Another person cannot spend a nonce begun for stevie.
	_, out = rr.challenge(admin(), rr.act)
	other := with(func(i *auth.Identity) { i.Extra["act"] = "mallory" })
	asked := rr.keys.verifies
	if code, _ := rr.revert(other, rr.act, out["nonce"].(string), `"good"`); code != 401 || rr.keys.verifies != asked {
		t.Errorf("another person's nonce: %d", code)
	}
	// An action the executor never wrote: 404.
	if code, _ := rr.challenge(admin(), rr.act+1000); code != 404 {
		t.Errorf("an unknown action: %d", code)
	}
	// The executor off: 503.
	rr.api.newChampion = nil
	if code, _ := rr.challenge(admin(), rr.act); code != 503 {
		t.Errorf("executor off: %d", code)
	}
	if !strings.Contains(rr.audit.actions(), "api_revert_refused") {
		t.Error("refusals were not audited")
	}
}

// The challenge changes with every field of the signed revert and with the
// nonce, so a touch is for this revert alone (Step 143).
func TestRevertChallengeBindsTheSpec(t *testing.T) {
	base := champion.RevertSpec{ActionID: 7, SnapshotID: 3, Path: "/r/a.txt", BeforeSHA: strings.Repeat("a", 64), Existed: true, ExpectSHA: strings.Repeat("b", 64)}
	nonce := bytes.Repeat([]byte{1}, 32)
	want, err := revertChallenge(base, nonce)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{string(want): "base"}
	for name, mod := range map[string]func(*champion.RevertSpec){
		"action":   func(s *champion.RevertSpec) { s.ActionID = 8 },
		"snapshot": func(s *champion.RevertSpec) { s.SnapshotID = 4 },
		"path":     func(s *champion.RevertSpec) { s.Path = "/r/b.txt" },
		"before":   func(s *champion.RevertSpec) { s.BeforeSHA = strings.Repeat("c", 64) },
		"existed":  func(s *champion.RevertSpec) { s.Existed = false },
		"expect":   func(s *champion.RevertSpec) { s.ExpectSHA = strings.Repeat("d", 64) },
		"absent":   func(s *champion.RevertSpec) { s.ExpectSHA = ""; s.Absent = true },
	} {
		s := base
		mod(&s)
		c, err := revertChallenge(s, nonce)
		if err != nil {
			t.Fatal(err)
		}
		if prev, dup := seen[string(c)]; dup {
			t.Errorf("%s gives the same challenge as %s", name, prev)
		}
		seen[string(c)] = name
	}
	if c, _ := revertChallenge(base, bytes.Repeat([]byte{2}, 32)); bytes.Equal(c, want) {
		t.Error("the nonce does not change the challenge")
	}
}

// The issuer is told when the person logged in, as the front signed it, and
// nothing when the front did not say: the issuer then refuses.
func TestRevertTellsTheIssuerWhenThePersonLoggedIn(t *testing.T) {
	rr := newRevertRig(t)
	for said, want := range map[string]int64{"1800000000": 1_800_000_000, "": 0, "soon": 0} {
		id := admin()
		id.Extra["act_auth_time"] = said
		if code, out := rr.challenge(id, rr.act); code != http.StatusOK {
			t.Fatalf("%q: %d %v", said, code, out)
		}
		if rr.keys.authTime != want {
			t.Errorf("%q: the issuer is told %d, want %d", said, rr.keys.authTime, want)
		}
	}
	var got map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"public_key":{}}`))
	}))
	defer ts.Close()
	f := authtest.New(t, "zhen-agentd")
	if _, err := (issuerKeys{url: ts.URL, client: ts.Client(), minter: f.Minter("zhen-agentd")}).Begin(context.Background(), "stevie", 1_800_000_000, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if got["auth_time"] != float64(1_800_000_000) || got["user"] != "stevie" {
		t.Errorf("the issuer got %v", got)
	}
}

// A nonce is spent by the front that asked for it, not by another named one.
func TestRevertAPIAnotherFrontsNonce(t *testing.T) {
	rr := newRevertRig(t)
	rr.api.fronts = append(rr.api.fronts, "zhen-ui-front")
	_, out := rr.challenge(admin(), rr.act)
	other := admin()
	other.Subject = "zhen-ui-front"
	if code, _ := rr.revert(other, rr.act, out["nonce"].(string), `"good"`); code != 401 {
		t.Fatalf("another front's nonce: %d, want 401", code)
	}
	if rr.keys.verifies != 0 {
		t.Fatal("the issuer was asked about it")
	}
}

// A body that is not exactly {nonce, assertion} spends nothing.
func TestRevertAPIBodyShape(t *testing.T) {
	rr := newRevertRig(t)
	_, out := rr.challenge(admin(), rr.act)
	nonce := out["nonce"].(string)
	path := revertCallPrefix + itoa(rr.act) + "/revert"
	good := `{"nonce":"` + nonce + `","assertion":"good"`
	for name, body := range map[string]string{
		"unknown field": good + `,"path":"/etc/passwd"}`,
		"trailing data": good + `}{}`,
		"no assertion":  `{"nonce":"` + nonce + `"}`,
		"no nonce":      `{"assertion":"good"}`,
		"too large":     good + strings.Repeat(" ", maxRevertBody) + `}`,
		"not json":      `nonce`,
	} {
		if code, _ := rr.do(admin(), http.MethodPost, path, body); code != 400 {
			t.Errorf("%s: %d, want 400", name, code)
		}
	}
	if code, out := rr.revert(admin(), rr.act, nonce, `"good"`); code != 200 {
		t.Fatalf("the nonce was spent by a refused body: %d %v", code, out)
	}
}

// What the snapshot rows say is checked before a person is asked for a touch.
func TestRevertAPISnapshotRows(t *testing.T) {
	rr := newRevertRig(t)
	rr.api.root = filepath.Join(rr.root, "sub")
	if code, _ := rr.challenge(admin(), rr.act); code != 409 {
		t.Errorf("a change outside the root: %d, want 409", code)
	}
	rr.api.root = rr.root
	rr.snaps.mu.Lock()
	for _, rec := range rr.snaps.recs {
		if rec.ActionID == rr.act {
			rr.snaps.next++
			rec.ID = rr.snaps.next
			rr.snaps.recs[rec.ID] = rec
			break
		}
	}
	rr.snaps.mu.Unlock()
	if code, _ := rr.challenge(admin(), rr.act); code != 404 {
		t.Errorf("two rows of one action: %d, want 404", code)
	}
	if len(rr.keys.begun) != 0 {
		t.Error("the issuer was asked for a touch")
	}
}

// failingKeys is an issuer that cannot begin a check.
type failingKeys struct{ fakeKeys }

func (*failingKeys) Begin(context.Context, string, int64, []byte) (json.RawMessage, error) {
	return nil, errors.New("issuer down")
}

// Open reverts are bounded, an expired one makes room, and one the issuer
// would not begin is not kept.
func TestRevertAPIOpenRevertsAreBounded(t *testing.T) {
	rr := newRevertRig(t)
	rr.api.keys = &failingKeys{}
	if code, _ := rr.challenge(admin(), rr.act); code != 502 || len(rr.api.nonces) != 0 {
		t.Fatalf("issuer down: %d with %d open, want 502 with none", code, len(rr.api.nonces))
	}
	rr.api.keys = rr.keys
	for i := range maxRevertNonces {
		rr.api.nonces[itoa(int64(i))] = revertNonce{expires: time.Now().Add(time.Hour)}
	}
	if code, _ := rr.challenge(admin(), rr.act); code != 503 {
		t.Fatalf("at the bound: %d, want 503", code)
	}
	rr.api.nonces["0"] = revertNonce{expires: time.Now().Add(-time.Second)}
	if code, _ := rr.challenge(admin(), rr.act); code != 200 {
		t.Fatalf("with an expired one: %d, want 200", code)
	}
}

// The touch counts only when the issuer says 200 and names the key it was.
func TestRevertIssuerVerify(t *testing.T) {
	for name, tc := range map[string]struct {
		code int
		body string
		want string
	}{
		"verified":      {200, `{"credential":"yubikey-5"}`, "yubikey-5"},
		"refused":       {401, `{"credential":"yubikey-5"}`, ""},
		"no credential": {200, `{}`, ""},
		"not json":      {200, `ok`, ""},
	} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
			_, _ = w.Write([]byte(tc.body))
		}))
		k := issuerKeys{url: ts.URL, client: ts.Client(), minter: authtest.New(t, "zhen-agentd").Minter("zhen-agentd")}
		cred, err := k.Verify(context.Background(), "stevie", make([]byte, 32), json.RawMessage(`"good"`))
		ts.Close()
		if ok := tc.want != ""; (err == nil) != ok || (ok && cred != tc.want) {
			t.Errorf("%s: %q, %v", name, cred, err)
		}
	}
}

// noLister is a snapshot store that cannot say whose a row is.
type noLister struct{ champion.SnapshotStore }

// With no front named nobody is served; with one, the daemon does not start
// unless it can ask the issuer, over TLS and as itself.
func TestBuildRevertAPI(t *testing.T) {
	r := newExecRig(t)
	t.Setenv("AUTH_KEY_FILE", filepath.Join(t.TempDir(), "absent.key"))
	t.Setenv("AUTH_OIDC_ISSUER_URL", "")
	t.Setenv(envRevertFronts, "")
	a, err := buildRevertAPI(r.x, &r.snaps)
	if err != nil {
		t.Fatal(err)
	}
	rr := &revertRig{execRig: r, api: a}
	if code, _ := rr.challenge(admin(), 1); code != http.StatusForbidden {
		t.Errorf("no front named: %d, want 403", code)
	}
	if _, err := buildRevertAPI(r.x, noLister{}); err == nil {
		t.Error("a store that lists no rows is taken")
	}
	t.Setenv(envRevertFronts, "dashboard-backend")
	for issuer, why := range map[string]string{"": "https", "http://127.0.0.1:1": "https", "https://127.0.0.1:1": "its own key"} {
		t.Setenv("AUTH_OIDC_ISSUER_URL", issuer)
		if a, err := buildRevertAPI(r.x, &r.snaps); err == nil || a != nil || !strings.Contains(err.Error(), why) {
			t.Errorf("issuer %q: %v, want %q", issuer, err, why)
		}
	}
}

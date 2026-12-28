// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package verdict

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/signed"
	"unheaded/pkg/auth"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/gungnir"
)

func TestOriginClean(t *testing.T) {
	for _, c := range []struct {
		in            Origin
		method, roles string
	}{
		{Origin{}, "unknown", ""},
		{Origin{Method: "session", Roles: []string{"operator", "admin"}}, "session", "admin,operator"},
		{Origin{Method: "apikey"}, "apikey", ""},
		{Origin{Method: "Session"}, "unknown", ""},                                      // not a lowercase token
		{Origin{Method: "x'; DROP TABLE tyrin.verdict; --"}, "unknown", ""},             // nothing but a token is stored
		{Origin{Method: strings.Repeat("m", 33)}, "unknown", ""},                        // over the column
		{Origin{Method: strings.Repeat("m", 32)}, strings.Repeat("m", 32), ""},          // at the column
		{Origin{Method: "jwks", Roles: []string{"a,b", "", "ok", "x y"}}, "jwks", "ok"}, // a role with a separator is not one role
		{Origin{Method: "jwks", Roles: []string{"team:Ops.eu", "admin"}}, "jwks", "admin,team:Ops.eu"},
	} {
		m, r := c.in.Clean()
		if m != c.method || r != c.roles {
			t.Errorf("%+v: %q %q, want %q %q", c.in, m, r, c.method, c.roles)
		}
	}
	var many []string
	for i := 0; i < 100; i++ {
		many = append(many, "role-"+strconv.Itoa(1000+i))
	}
	if _, r := (Origin{Roles: many}).Clean(); len(r) != MaxRolesRunes {
		t.Fatalf("a long role list is %d characters, want it cut to %d", len(r), MaxRolesRunes)
	}
}

// spyStore records what the server hands the store, and serves audit rows.
type spyStore struct {
	*Store
	mu      sync.Mutex
	events  []Event
	origins []Origin
	rows    []AuditRow
	limit   int
	before  int64
	fail    error
	full    error // every write fails with it
}

func (s *spyStore) RecordAs(e Event, o Origin) (State, bool, error) {
	s.mu.Lock()
	s.events, s.origins = append(s.events, e), append(s.origins, o)
	s.mu.Unlock()
	if s.full != nil {
		return State{}, false, s.full
	}
	return s.Store.RecordAs(e, o)
}

func (s *spyStore) Audit(_ context.Context, limit int, before int64) ([]AuditRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit, s.before = limit, before
	return s.rows, s.fail
}

func (s *spyStore) Source() string { return "well" }

// serve is srv with a chosen store and config; the test authenticator also
// takes X-Test-Method (pkg/auth's auth_method).
func serve(t *testing.T, st VerdictStore, cfg Config) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	NewServer(mustCatalog(t), st, cfg).Register(mux)
	ts := httptest.NewServer(auth.Middleware(testAuth{})(mux))
	t.Cleanup(ts.Close)
	return ts
}

func body(t *testing.T, res *http.Response) []byte {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A verdict the store could not keep is an error to the one who gave it, and
// the store's own words stay in the service's log.
func TestAVerdictNotSavedIsNoSuccess(t *testing.T) {
	ts := serve(t, &spyStore{Store: mustOpen(t), full: errors.New("disk full on /srv")}, Config{})
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/verdicts/Rust_hex", strings.NewReader(`{"v":"cut"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range operator {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if b := string(body(t, res)); res.StatusCode != http.StatusInternalServerError || !strings.Contains(b, "could not save") || strings.Contains(b, "/srv") {
		t.Errorf("%d %s, want 500 could not save", res.StatusCode, b)
	}
}

// The audit row's who comes from the token, not from the request: the
// subject, how it was proved and the roles it carried.
func TestVerdictCarriesTheCallersLogin(t *testing.T) {
	spy := &spyStore{Store: mustOpen(t)}
	ts := serve(t, spy, Config{})
	u := ts.URL + "/api/v1/verdicts/Rust_hex"
	hdr := map[string]string{"X-Test-Sub": "stevie@example", "X-Test-Role": "operator", "X-Test-Method": "session"}
	// The body may not name an author.
	if r := post(t, u, "application/json", `{"v":"cut","by":"mallory"}`, hdr); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("a body that names an author: %d, want 400", r.StatusCode)
	}
	if r := post(t, u, "application/json", `{"v":"cut","note":"n"}`, hdr); r.StatusCode != 200 {
		t.Fatalf("post: %d", r.StatusCode)
	}
	key := map[string]string{"X-Test-Sub": "ci-key", "X-Test-Role": "admin", "X-Test-Method": "apikey"}
	if r := post(t, u, "application/json", `{"v":"keep"}`, key); r.StatusCode != 200 {
		t.Fatalf("post with a key: %d", r.StatusCode)
	}
	if len(spy.events) != 2 {
		t.Fatalf("the store saw %d writes, want 2", len(spy.events))
	}
	if e, o := spy.events[0], spy.origins[0]; e.By != "stevie@example" || o.Method != "session" || !reflect.DeepEqual(o.Roles, []string{"operator"}) {
		t.Fatalf("first write: by %q, origin %+v", e.By, o)
	}
	if e, o := spy.events[1], spy.origins[1]; e.By != "ci-key" || o.Method != "apikey" || !reflect.DeepEqual(o.Roles, []string{"admin"}) {
		t.Fatalf("second write: by %q, origin %+v", e.By, o)
	}
	// A refused write reaches no store.
	post(t, u, "application/json", `{"v":"cut"}`, map[string]string{"X-Test-Sub": "eve", "X-Test-Role": "observer"})
	if len(spy.events) != 2 {
		t.Fatal("a refused write reached the store")
	}
}

func mustOpen(t *testing.T) *Store {
	t.Helper()
	s, err := Open(mustCatalog(t), "")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAuditRoute(t *testing.T) {
	keep := VerdictKeep
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	spy := &spyStore{Store: mustOpen(t), rows: []AuditRow{
		{ID: 41, At: at, VerdictID: 41, Item: "Rust_hex", Old: &keep, New: VerdictCut, Actor: "stevie@example", Method: "session", Roles: "admin", DBRole: "tyrin_svc"},
		{ID: 40, At: at.Add(-time.Hour), VerdictID: 40, Item: "Rust_hex", New: VerdictKeep, NoteChanged: true, Actor: "muck", Method: "seed", DBRole: "tyrin_svc"},
	}}
	ts := serve(t, spy, Config{})
	u := ts.URL + "/api/v1/audit"
	admin := map[string]string{"X-Test-Sub": "stevie@example", "X-Test-Role": "admin", "X-Test-Method": "session"}

	// Who may read who did what: a person with admin or operator.
	for name, c := range map[string]struct {
		hdr  map[string]string
		want int
	}{
		"anonymous":   {nil, http.StatusUnauthorized},
		"observer":    {map[string]string{"X-Test-Sub": "eve", "X-Test-Role": "observer"}, http.StatusForbidden},
		"service":     {map[string]string{"X-Test-Sub": "dashboard-backend", "X-Test-Role": "service", "X-Test-Service": "1"}, http.StatusForbidden},
		"admin svc":   {map[string]string{"X-Test-Sub": "dashboard-backend", "X-Test-Role": "admin", "X-Test-Service": "1"}, http.StatusForbidden},
		"operator":    {operator, http.StatusOK},
		"admin":       {admin, http.StatusOK},
		"admin's key": {map[string]string{"X-Test-Sub": "k", "X-Test-Role": "admin", "X-Test-Method": "apikey"}, http.StatusOK},
	} {
		res := get(t, u, c.hdr)
		res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, res.StatusCode, c.want)
		}
	}

	res := get(t, u, admin)
	var got struct {
		Rows []AuditRow `json:"rows"`
		Next int64      `json:"next_before"`
	}
	if err := json.Unmarshal(body(t, res), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Rows, spy.rows) {
		t.Fatalf("rows = %+v", got.Rows)
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q: who did what is not cached", res.Header.Get("Cache-Control"))
	}
	if spy.limit != DefaultAuditPage || spy.before != 0 {
		t.Fatalf("default page: limit %d before %d", spy.limit, spy.before)
	}
	// A full page says where the next one starts; a short one does not.
	if got.Next != 0 {
		t.Fatalf("next_before = %d on a short page", got.Next)
	}
	get(t, u+"?limit=2&before=77", admin).Body.Close()
	if spy.limit != 2 || spy.before != 77 {
		t.Fatalf("limit=2&before=77 reached the store as %d, %d", spy.limit, spy.before)
	}
	res = get(t, u+"?limit=2", admin)
	if err := json.Unmarshal(body(t, res), &got); err != nil || got.Next != 40 {
		t.Fatalf("next_before on a full page = %d (%v), want 40", got.Next, err)
	}
	// Bounded: more than the maximum is the maximum, never more.
	get(t, u+"?limit=999999", admin).Body.Close()
	if spy.limit != MaxAuditPage {
		t.Fatalf("limit=999999 reached the store as %d, want %d", spy.limit, MaxAuditPage)
	}
	for _, q := range []string{"?limit=0", "?limit=-1", "?limit=x", "?before=-1", "?before=x", "?limit=1&limit=2"} {
		res := get(t, u+q, admin)
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, res.StatusCode)
		}
	}
	spy.fail = errors.New("the Well is away")
	res = get(t, u, admin)
	if b := body(t, res); res.StatusCode != http.StatusServiceUnavailable || bytes.Contains(b, []byte("away")) {
		t.Fatalf("store error: %d %s", res.StatusCode, b)
	}

	// A store with no audit table (the JSONL log) says so.
	jl := serve(t, mustOpen(t), Config{})
	res = get(t, jl.URL+"/api/v1/audit", admin)
	if b := body(t, res); res.StatusCode != http.StatusNotFound || !bytes.Contains(b, []byte("TYRIN_STORE")) {
		t.Fatalf("jsonl store: %d %s", res.StatusCode, b)
	}
}

func signer(t *testing.T) (*gungnir.Signer, *mlsig.PrivateKey) {
	t.Helper()
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	s, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s, priv
}

func TestBuildAndParseExport(t *testing.T) {
	c := mustCatalog(t)
	s := mustOpen(t)
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	if _, _, err := s.Record(Event{ID: "Rust_hex", V: VerdictCut, Note: "ten lines", By: "stevie@example", At: at}); err != nil {
		t.Fatal(err)
	}
	cleared := c.seed[0].ID
	if _, _, err := s.Record(Event{ID: cleared, V: VerdictNone, Note: "", By: "stevie@example", At: at}); err != nil {
		t.Fatal(err)
	}
	snap, seq := s.Snapshot()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	ex := BuildExport(c, snap, seq, "well", now)
	if ex.Format != ExportFormat || ex.Source != "well" || ex.Seq != seq || !ex.GeneratedAt.Equal(now) || ex.Items != len(c.Items) || ex.Snapshot != c.Snapshot || ex.Rubric != c.Rubric {
		t.Fatalf("header = %+v", ex)
	}
	want := 0
	for _, st := range snap {
		if st.V != VerdictNone {
			want++
		}
	}
	if len(ex.Verdicts) != want || want != 32 {
		t.Fatalf("%d verdicts, want %d (32: the seed's, one cleared, one added)", len(ex.Verdicts), want)
	}
	for i, v := range ex.Verdicts {
		if i > 0 && ex.Verdicts[i-1].ID >= v.ID {
			t.Fatalf("not sorted by id at %d: %q, %q", i, ex.Verdicts[i-1].ID, v.ID)
		}
		if v.ID == cleared {
			t.Fatalf("a cleared verdict (%s) is in the export", cleared)
		}
	}
	b, err := ex.JSON()
	if err != nil {
		t.Fatal(err)
	}
	// What the gate needs and no more: no author, no note.
	for _, s := range []string{"stevie@example", "ten lines", "muck"} {
		if bytes.Contains(b, []byte(s)) {
			t.Fatalf("the export holds %q", s)
		}
	}
	back, err := ParseExport(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, ex) {
		t.Fatalf("round trip: %+v != %+v", back, ex)
	}
	m := back.Map()
	if m["Rust_hex"] != "cut" || len(m) != want {
		t.Fatalf("Map: %d entries, Rust_hex=%q", len(m), m["Rust_hex"])
	}
	// The same state gives the same bytes.
	if b2, _ := BuildExport(c, snap, seq, "well", now).JSON(); !bytes.Equal(b, b2) {
		t.Fatal("the export is not deterministic")
	}

	// Content is checked after the signature: a signed document is still
	// not trusted to be well-formed.
	edit := func(f func(m map[string]any)) []byte {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		f(m)
		out, _ := json.Marshal(m)
		return out
	}
	first := func(m map[string]any) map[string]any { return m["verdicts"].([]any)[0].(map[string]any) }
	for name, bad := range map[string][]byte{
		"empty":           nil,
		"not json":        []byte("verdicts"),
		"trailing data":   append(bytes.Clone(b), []byte(`{}`)...),
		"wrong format":    edit(func(m map[string]any) { m["format"] = "tyrin-verdicts/v0" }),
		"unknown field":   edit(func(m map[string]any) { m["enforce"] = true }),
		"unknown verdict": edit(func(m map[string]any) { first(m)["v"] = "nuke" }),
		"cleared verdict": edit(func(m map[string]any) { first(m)["v"] = "" }),
		"empty id":        edit(func(m map[string]any) { first(m)["id"] = "" }),
		"long id":         edit(func(m map[string]any) { first(m)["id"] = strings.Repeat("x", MaxIDBytes+1) }),
		"duplicate id": edit(func(m map[string]any) {
			vs := m["verdicts"].([]any)
			vs[1].(map[string]any)["id"] = vs[0].(map[string]any)["id"]
		}),
		"no time":   edit(func(m map[string]any) { m["generated_at"] = "0001-01-01T00:00:00Z" }),
		"no source": edit(func(m map[string]any) { m["source"] = "" }),
	} {
		if _, err := ParseExport(bad); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	many := edit(func(m map[string]any) {
		vs := make([]any, 0, MaxExportVerdicts+1)
		for i := 0; i <= MaxExportVerdicts; i++ {
			vs = append(vs, map[string]any{"id": "x" + strconv.Itoa(i), "v": "keep", "at": "2026-12-22T09:00:00Z"})
		}
		m["verdicts"] = vs
	})
	if _, err := ParseExport(many); err == nil {
		t.Errorf("%d verdicts: parsed", MaxExportVerdicts+1)
	}
}

func TestSignedExportRoute(t *testing.T) {
	sg, priv := signer(t)
	st := mustOpen(t)
	clock := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	old := now
	now = func() time.Time { return clock }
	t.Cleanup(func() { now = old })
	ts := serve(t, st, Config{Signer: sg})
	u := ts.URL + "/api/v1/export"
	observer := map[string]string{"X-Test-Sub": "eve", "X-Test-Role": "observer"}

	res := get(t, u, nil)
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d, want 401", res.StatusCode)
	}
	res = get(t, u, observer)
	env := body(t, res)
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("observer: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	// It verifies with the public key, and its content is the store's.
	payload, info, err := signed.Open(env, priv.Public(), signed.PurposeVerdicts)
	if err != nil {
		t.Fatalf("the export does not verify: %v", err)
	}
	if info.KeyID != gungnir.KeyID(priv.Public()) || info.Algorithm != "ml-dsa-87" {
		t.Fatalf("info = %+v", info)
	}
	ex, err := ParseExport(payload)
	if err != nil {
		t.Fatal(err)
	}
	snap, seq := st.Snapshot()
	if ex.Seq != seq || len(ex.Verdicts) != 32 || ex.Source != "memory" || !ex.GeneratedAt.Equal(clock) {
		t.Fatalf("export = seq %d, %d verdicts, source %q, at %s", ex.Seq, len(ex.Verdicts), ex.Source, ex.GeneratedAt)
	}
	for _, v := range ex.Verdicts {
		if snap[v.ID].V != v.V {
			t.Fatalf("%s: export says %q, the store %q", v.ID, v.V, snap[v.ID].V)
		}
	}
	// One byte changed and it no longer verifies.
	at := bytes.Index(env, []byte("Rust_"))
	if at < 0 {
		t.Fatal("no Rust_ item in the export")
	}
	mut := bytes.Clone(env)
	mut[at] ^= 0x01
	if _, _, err := signed.Open(mut, priv.Public(), signed.PurposeVerdicts); err == nil {
		t.Fatal("a changed export verifies")
	}
	// A reader gets the signature, never the key that makes it.
	for _, enc := range []string{base64.StdEncoding.EncodeToString(priv.Seed()), hex.EncodeToString(priv.Seed())} {
		if bytes.Contains(env, []byte(enc)) {
			t.Fatal("the export holds the private seed")
		}
	}
	for _, p := range []string{"/api/v1/export/key", "/api/v1/export.key", "/api/v1/key", "/api/v1/keys"} {
		res := get(t, ts.URL+p, map[string]string{"X-Test-Sub": "stevie", "X-Test-Role": "admin"})
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404: no route serves a key", p, res.StatusCode)
		}
	}

	// Unchanged verdicts: the same bytes again (signed once), and 304 on
	// the ETag, even as the clock moves.
	etag := res.Header.Get("ETag")
	clock = clock.Add(time.Hour)
	res2 := get(t, u, observer)
	if b := body(t, res2); !bytes.Equal(b, env) {
		t.Fatal("the same verdict set was signed twice")
	}
	if etag == "" || res2.Header.Get("ETag") != etag {
		t.Fatalf("ETag %q then %q", etag, res2.Header.Get("ETag"))
	}
	hdr := map[string]string{"If-None-Match": etag, "X-Test-Sub": "eve", "X-Test-Role": "observer"}
	if r := get(t, u, hdr); r.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match: %d", r.StatusCode)
	}

	// A new verdict: a new export that carries it.
	if r := post(t, ts.URL+"/api/v1/verdicts/Rust_hex", "application/json", `{"v":"cut"}`, operator); r.StatusCode != 200 {
		t.Fatalf("post: %d", r.StatusCode)
	}
	res3 := get(t, u, observer)
	env3 := body(t, res3)
	payload, _, err = signed.Open(env3, priv.Public(), signed.PurposeVerdicts)
	if err != nil {
		t.Fatal(err)
	}
	ex3, err := ParseExport(payload)
	if err != nil {
		t.Fatal(err)
	}
	if ex3.Map()["Rust_hex"] != "cut" || ex3.Seq == ex.Seq || !ex3.GeneratedAt.Equal(clock) || res3.Header.Get("ETag") == etag {
		t.Fatalf("after a verdict: Rust_hex=%q seq %d (was %d) at %s", ex3.Map()["Rust_hex"], ex3.Seq, ex.Seq, ex3.GeneratedAt)
	}

	// A host with no export key says so and serves the rest.
	bare := serve(t, mustOpen(t), Config{})
	res = get(t, bare.URL+"/api/v1/export", observer)
	if b := body(t, res); res.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(b, []byte("TYRIN_EXPORT_KEY_FILE")) {
		t.Fatalf("no key: %d %s", res.StatusCode, b)
	}
	if r := get(t, bare.URL+"/api/v1/state", observer); r.StatusCode != 200 {
		t.Fatalf("state without an export key: %d", r.StatusCode)
	}
}

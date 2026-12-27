// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package verdict

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/auth"
)

func mustCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCatalogSeed(t *testing.T) {
	c := mustCatalog(t)
	if len(c.Items) != 235 {
		t.Fatalf("items = %d, want 235 (artifact snapshot)", len(c.Items))
	}
	for _, it := range c.Items {
		if _, ok := c.Recs[it.ID]; !ok {
			t.Fatalf("no rec for %s", it.ID)
		}
	}
	var raw []map[string]any
	if err := json.Unmarshal(c.ItemsJSON(), &raw); err != nil {
		t.Fatal(err)
	}
	nullImp := 0
	for _, m := range raw {
		if v, ok := m["imp"]; ok && v == nil {
			nullImp++
		}
	}
	if nullImp == 0 {
		t.Fatal(`raw items lost "imp": null (page shows "no import found" from it)`)
	}
}

// The seed must reproduce the artifact's verdict store as of 2026-11-15.
func TestSeedVerdictsMirrorArtifact(t *testing.T) {
	c := mustCatalog(t)
	s, err := Open(c, "")
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := s.Snapshot()
	if len(snap) != 32 {
		t.Fatalf("verdicts = %d, want 32", len(snap))
	}
	want := map[string]Verdict{
		"Go_github.com-lib-pq":               VerdictKeep, // reassessed after a cut
		"Go_github.com-gorilla-websocket":    VerdictReplace,
		"Go_github.com-cloudflare-circl":     VerdictKeep,
		"Rust_anyhow":                        VerdictReplace,
		"Rust_clap":                          VerdictReplace,
		"Rust_crossbeam":                     VerdictCut,
		"Rust_tokio-stream":                  VerdictCut,
		"Go_github.com-unheaded-doomgeneric": VerdictCut,
	}
	for id, v := range want {
		if snap[id].V != v {
			t.Errorf("%s = %q, want %q", id, snap[id].V, v)
		}
	}
	if n := len(snap["Go_github.com-lib-pq"].History); n != 3 {
		t.Errorf("lib/pq history = %d events, want 3 (keep, cut, keep)", n)
	}
	if !strings.Contains(snap["Go_github.com-lib-pq"].Note, "unheaded-inquisitor") {
		t.Error("lib/pq note lost")
	}
}

func TestRecordValidatesAndIsIdempotent(t *testing.T) {
	c := mustCatalog(t)
	s, _ := Open(c, "")
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	cases := []Event{
		{ID: "nope", V: VerdictKeep, By: "t", At: at},
		{ID: "Rust_hex", V: "maybe", By: "t", At: at},
		{ID: "Rust_hex", V: VerdictCut, By: "", At: at},
		{ID: "Rust_hex", V: VerdictCut, By: "t"},
		{ID: "Rust_hex", V: VerdictCut, By: "t", At: at, Note: strings.Repeat("x", MaxNoteRunes+1)},
		{ID: "Rust_hex", V: VerdictCut, By: "t", At: at, Note: "a\x00b"},
		{ID: "Rust_hex", V: VerdictCut, By: "t", At: at, Note: string([]byte{0xff})},
	}
	for i, e := range cases {
		if _, _, err := s.Record(e); err == nil {
			t.Errorf("case %d: accepted invalid event", i)
		}
	}
	e := Event{ID: "Rust_hex", V: VerdictCut, Note: "ten lines", By: "t", At: at}
	if _, ch, err := s.Record(e); err != nil || !ch {
		t.Fatalf("first record: changed=%v err=%v", ch, err)
	}
	if _, ch, _ := s.Record(e); ch {
		t.Fatal("repeat should be a no-op")
	}
	if _, ch, _ := s.Record(Event{ID: "Rust_bincode", By: "t", At: at}); ch {
		t.Fatal("clearing an undecided item should be a no-op")
	}
}

func TestLogPersistsAndReplays(t *testing.T) {
	c := mustCatalog(t)
	p := filepath.Join(t.TempDir(), "log.jsonl")
	s, err := Open(c, p)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 16, 1, 0, 0, 0, time.UTC)
	if _, _, err := s.Record(Event{ID: "Rust_sled", V: VerdictReplace, Note: "move to the Well", By: "t", At: at}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("log perms = %v, want 0600", fi.Mode().Perm())
	}
	s2, err := Open(c, p)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	snap, _ := s2.Snapshot()
	if snap["Rust_sled"].V != VerdictReplace || len(snap["Rust_sled"].History) != 2 {
		t.Fatalf("replay: %+v", snap["Rust_sled"])
	}
	// a corrupt log must fail fast, not load half a ledger
	os.WriteFile(p, []byte("{not json\n"), 0o600)
	if _, err := Open(c, p); err == nil {
		t.Fatal("corrupt log accepted")
	}
}

// Fifty writers at once, one item each: every verdict is in the log a restart
// reads.
func TestConcurrentRecords(t *testing.T) {
	c := mustCatalog(t)
	if len(c.Items) < 50 {
		t.Fatalf("%d items in the catalog, want 50 or more", len(c.Items))
	}
	path := filepath.Join(t.TempDir(), "log.jsonl")
	s, err := Open(c, path)
	if err != nil {
		t.Fatal(err)
	}
	given := func(i int) Verdict { return []Verdict{VerdictKeep, VerdictReplace, VerdictCut}[i%3] }
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, _, err := s.Record(Event{ID: c.Items[i].ID, V: given(i), Note: "n", By: "writer", At: time.Now()}); err != nil {
				t.Error(err)
			}
			s.Snapshot()
		}(i)
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(c, path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	st, _ := again.Snapshot()
	for i := range 50 {
		if got := st[c.Items[i].ID]; got.V != given(i) || got.By != "writer" {
			t.Errorf("%s after a restart: %q by %q, want %q by writer", c.Items[i].ID, got.V, got.By, given(i))
		}
	}
}

// testAuth authenticates from test headers: X-Test-Sub, X-Test-Role,
// X-Test-Method (pkg/auth's auth_method) and X-Test-Service (a service
// token's identity). No header: unauthenticated.
type testAuth struct{}

func (testAuth) Authenticate(_ context.Context, r *http.Request) (*auth.Identity, error) {
	sub := r.Header.Get("X-Test-Sub")
	if sub == "" {
		return nil, auth.ErrUnauthenticated
	}
	id := &auth.Identity{Subject: sub, Roles: []string{r.Header.Get("X-Test-Role")}, Extra: map[string]string{}}
	if m := r.Header.Get("X-Test-Method"); m != "" {
		id.Extra["auth_method"] = m
	}
	if r.Header.Get("X-Test-Service") != "" {
		id.Extra["auth_method"] = "eddsa"
	}
	return id, nil
}

func srv(t *testing.T, cfg Config) (*httptest.Server, *Store) {
	t.Helper()
	c := mustCatalog(t)
	s, _ := Open(c, "")
	mux := http.NewServeMux()
	NewServer(c, s, cfg).Register(mux)
	// The page's files are open, as cmd/tyrin serves them; the rest needs
	// an identity, as pkg/auth enforces there.
	authed := auth.Middleware(testAuth{})(mux)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/app.js" || r.URL.Path == "/app.css" {
			mux.ServeHTTP(w, r)
			return
		}
		authed.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts, s
}

var operator = map[string]string{"X-Test-Sub": "muck", "X-Test-Role": "operator"}

func get(t *testing.T, url string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func post(t *testing.T, url, ct, body string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", ct)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res
}

func TestHTTP(t *testing.T) {
	ts, _ := srv(t, Config{})
	for _, p := range []string{"/", "/app.js", "/app.css"} {
		res := get(t, ts.URL+p, nil)
		if res.StatusCode != 200 {
			t.Fatalf("GET %s: %d", p, res.StatusCode)
		}
		res.Body.Close()
	}
	for _, p := range []string{"/api/v1/state", "/api/v1/export.md"} {
		if res := get(t, ts.URL+p, nil); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous GET %s: %d, want 401", p, res.StatusCode)
		}
	}
	res := get(t, ts.URL+"/api/v1/state", operator)
	var st stateResp
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if len(st.Verdicts) != 32 || !st.Writable {
		t.Fatalf("state: verdicts=%d writable=%v", len(st.Verdicts), st.Writable)
	}
	// ETag: unchanged state returns 304
	hdr := map[string]string{"If-None-Match": res.Header.Get("ETag")}
	for k, v := range operator {
		hdr[k] = v
	}
	if r2 := get(t, ts.URL+"/api/v1/state", hdr); r2.StatusCode != http.StatusNotModified {
		t.Fatalf("etag: %d", r2.StatusCode)
	}

	u := ts.URL + "/api/v1/verdicts/Rust_hex"
	if r := post(t, u, "application/json", `{"v":"cut","note":"10 lines"}`, operator); r.StatusCode != 200 {
		t.Fatalf("post: %d", r.StatusCode)
	}
	if r := post(t, u, "text/plain", `{"v":"cut"}`, operator); r.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain: %d", r.StatusCode)
	}
	cross := map[string]string{"Sec-Fetch-Site": "cross-site"}
	for k, v := range operator {
		cross[k] = v
	}
	if r := post(t, u, "application/json", `{"v":"cut"}`, cross); r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site: %d", r.StatusCode)
	}
	if r := post(t, u, "application/json", `{"v":"cut","extra":1}`, operator); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", r.StatusCode)
	}
	if r := post(t, u, "application/json", `{"v":"nuke"}`, operator); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad verdict: %d", r.StatusCode)
	}
	if r := post(t, ts.URL+"/api/v1/verdicts/nope", "application/json", `{"v":"cut"}`, operator); r.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown id: %d", r.StatusCode)
	}
	big := `{"v":"cut","note":"` + strings.Repeat("a", maxBody) + `"}`
	if r := post(t, u, "application/json", big, operator); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversize: %d", r.StatusCode)
	}
}

// A verdict is a person's: admin or operator. An observer, a service token
// and an anonymous caller are refused, and a read-only server refuses all.
func TestWhoMayRecord(t *testing.T) {
	ts, s := srv(t, Config{})
	u := ts.URL + "/api/v1/verdicts/Rust_hex"
	for name, c := range map[string]struct {
		hdr  map[string]string
		want int
	}{
		"anonymous": {nil, http.StatusUnauthorized},
		"observer":  {map[string]string{"X-Test-Sub": "eve", "X-Test-Role": "observer"}, http.StatusForbidden},
		"service":   {map[string]string{"X-Test-Sub": "zhen-agentd", "X-Test-Role": "service", "X-Test-Service": "1"}, http.StatusForbidden},
		"admin svc": {map[string]string{"X-Test-Sub": "zhen-agentd", "X-Test-Role": "admin", "X-Test-Service": "1"}, http.StatusForbidden},
	} {
		if r := post(t, u, "application/json", `{"v":"cut"}`, c.hdr); r.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, r.StatusCode, c.want)
		}
	}
	if snap, _ := s.Snapshot(); snap["Rust_hex"].V != "" {
		t.Fatalf("a refused write was recorded: %+v", snap["Rust_hex"])
	}
	admin := map[string]string{"X-Test-Sub": strings.Repeat("s", 200), "X-Test-Role": "admin"}
	if r := post(t, u, "application/json", `{"v":"cut"}`, admin); r.StatusCode != 200 {
		t.Fatalf("admin: %d", r.StatusCode)
	}
	if snap, _ := s.Snapshot(); snap["Rust_hex"].By != admin["X-Test-Sub"] {
		t.Fatalf("actor = %q, want the authenticated subject", snap["Rust_hex"].By)
	}
	ro, _ := srv(t, Config{ReadOnly: true})
	if r := post(t, ro.URL+"/api/v1/verdicts/Rust_hex", "application/json", `{"v":"cut"}`, operator); r.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only: %d", r.StatusCode)
	}
	res := get(t, ro.URL+"/api/v1/state", operator)
	var st stateResp
	_ = json.NewDecoder(res.Body).Decode(&st)
	res.Body.Close()
	if st.Writable {
		t.Fatal("read-only server says writable")
	}
}

func TestExportMarkdown(t *testing.T) {
	c := mustCatalog(t)
	s, _ := Open(c, "")
	snap, _ := s.Snapshot()
	var b bytes.Buffer
	if err := WriteMarkdown(&b, c, snap); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"Decided: 32 / 235", "## Verdict differs from recommendation", "`github.com/rs/zerolog`", "unheaded-inquisitor"} {
		if !strings.Contains(out, want) {
			t.Errorf("export missing %q", want)
		}
	}
}

func TestSeedEventsExported(t *testing.T) {
	ev, err := SeedEvents()
	if err != nil || len(ev) != 39 {
		t.Fatalf("SeedEvents: %d events, err %v (want 39)", len(ev), err)
	}
}

// Without history for a reader that does not show it (ADR-163): everything
// else is the same, and the page's own state keeps it.
func TestStateWithoutHistory(t *testing.T) {
	ts, _ := srv(t, Config{})
	read := func(path string) (stateResp, string) {
		t.Helper()
		res := get(t, ts.URL+path, operator)
		defer res.Body.Close()
		var st stateResp
		if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
			t.Fatal(err)
		}
		return st, res.Header.Get("ETag")
	}
	short, shortTag := read("/api/v1/state?history=none")
	whole, tag := read("/api/v1/state")
	if shortTag == tag || shortTag == "" {
		t.Errorf("one ETag for two answers: %s", tag)
	}
	events := 0
	for id, st := range whole.Verdicts {
		events += len(st.History)
		if s := short.Verdicts[id]; s.History != nil || s.V != st.V || s.Note != st.Note || s.By != st.By || !s.At.Equal(st.At) {
			t.Errorf("%s: %+v, want %+v without its history", id, s, st)
		}
	}
	if events == 0 || len(short.Verdicts) != len(whole.Verdicts) {
		t.Errorf("%d events, %d of %d verdicts", events, len(short.Verdicts), len(whole.Verdicts))
	}
}

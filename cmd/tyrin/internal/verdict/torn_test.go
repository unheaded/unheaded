// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package verdict

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/signed"
)

var errDisk = errors.New("no space left on device")

// failing is an open log whose next write stops after `half` bytes, whose
// next sync fails, or that cannot be cut.
type failing struct {
	logFile
	half              int // -1: writes are whole
	noSync, noCutting bool
}

func (f *failing) Write(b []byte) (int, error) {
	if f.half < 0 {
		return f.logFile.Write(b)
	}
	n, err := f.logFile.Write(b[:f.half])
	f.half = -1
	if err != nil {
		return n, err
	}
	return n, errDisk
}

func (f *failing) Sync() error {
	if f.noSync {
		f.noSync = false
		return errDisk
	}
	return f.logFile.Sync()
}

func (f *failing) Truncate(n int64) error {
	if f.noCutting {
		return errDisk
	}
	return f.logFile.Truncate(n)
}

func cutAt(id string) Event {
	return Event{ID: id, V: VerdictCut, By: "t", At: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)}
}

func openAt(t *testing.T, p string) *Store {
	t.Helper()
	s, err := Open(mustCatalog(t), p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func record(t *testing.T, s *Store, id string) {
	t.Helper()
	if _, changed, err := s.Record(cutAt(id)); err != nil || !changed {
		t.Fatalf("%s: changed=%v %v", id, changed, err)
	}
}

func holds(t *testing.T, s *Store, want map[string]Verdict) {
	t.Helper()
	snap, _ := s.Snapshot()
	for id, v := range want {
		if snap[id].V != v {
			t.Errorf("%s = %q, want %q", id, snap[id].V, v)
		}
	}
}

// The process died in the middle of a line. The next start cuts the part off,
// says how long it was, and writes on from there.
func TestAPartOfALineAtTheEndIsCutOff(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log.jsonl")
	s := openAt(t, p)
	record(t, s, "Rust_hex")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	part := `{"id":"Rust_serde","v":"cu`
	if err := os.WriteFile(p, append(whole, part...), 0o600); err != nil {
		t.Fatal(err)
	}

	// A command that only reads says the same and leaves the file: a running
	// service may be in the middle of that line.
	r, err := OpenRead(mustCatalog(t), p)
	if err != nil {
		t.Fatal(err)
	}
	holds(t, r, map[string]Verdict{"Rust_hex": VerdictCut})
	if _, _, err := r.Record(cutAt("Rust_serde")); err == nil || r.Tail().Bytes != int64(len(part)) {
		t.Errorf("a store open for reading: record %v, tail %+v", err, r.Tail())
	}
	if b, _ := os.ReadFile(p); len(b) != len(whole)+len(part) {
		t.Fatalf("a read changed the log: %d bytes", len(b))
	}

	s = openAt(t, p)
	if s.Tail() != (Tail{Bytes: int64(len(part))}) {
		t.Errorf("tail = %+v, want %d bytes cut", s.Tail(), len(part))
	}
	if b, _ := os.ReadFile(p); string(b) != string(whole) {
		t.Fatalf("log = %q, want %q", b, whole)
	}
	record(t, s, "Rust_tokio")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, p)
	holds(t, s, map[string]Verdict{"Rust_hex": VerdictCut, "Rust_tokio": VerdictCut})
	if s.Tail() != (Tail{}) {
		t.Errorf("tail = %+v after a clean stop", s.Tail())
	}
}

// Every length a write can stop at: what was acknowledged is there after the
// next start, before the failure and after it.
func TestAWriteThatStopsAnywhereLosesNothingAcknowledged(t *testing.T) {
	line := len(`{"id":"Rust_serde","v":"cut","note":"","by":"t","at":"2026-12-27T00:00:00Z"}`)
	for _, cannotCut := range []bool{false, true} {
		for _, half := range []int{0, 1, line / 2, line} {
			p := filepath.Join(t.TempDir(), "log.jsonl")
			s := openAt(t, p)
			record(t, s, "Rust_hex")
			f := &failing{logFile: s.logFile, half: half, noCutting: cannotCut}
			s.logFile = f
			_, _, err := s.Record(cutAt("Rust_serde"))
			if !errors.Is(err, errDisk) || errors.Is(err, ErrUnsure) != cannotCut {
				t.Fatalf("half %d, cannotCut %v: %v", half, cannotCut, err)
			}
			if cannotCut { // nothing is joined to the part that is there
				if _, _, err := s.Record(cutAt("Rust_tokio")); err == nil {
					t.Fatalf("half %d: a verdict was acknowledged behind part of a line", half)
				}
				f.noCutting = false
			}
			record(t, s, "Rust_tokio")
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openAt(t, p)
			holds(t, s, map[string]Verdict{"Rust_hex": VerdictCut, "Rust_tokio": VerdictCut})
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A whole event that lacks only its newline is kept: a file put there by hand
// may end so.
func TestAWholeLastLineWithoutNewlineIsKept(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log.jsonl")
	last := `{"id":"Rust_hex","v":"cut","by":"t","at":"2026-12-27T00:00:00Z"}`
	if err := os.WriteFile(p, []byte(last), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openAt(t, p)
	if s.Tail() != (Tail{Bytes: int64(len(last)), Kept: true}) {
		t.Errorf("tail = %+v", s.Tail())
	}
	s.logFile = &failing{logFile: s.logFile, half: 9}
	if _, _, err := s.Record(cutAt("Rust_serde")); err == nil {
		t.Fatal("half a write passed")
	}
	record(t, s, "Rust_tokio")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	holds(t, openAt(t, p), map[string]Verdict{"Rust_hex": VerdictCut, "Rust_tokio": VerdictCut})
}

// Only the unfinished end is cut. A line that ended with its newline was
// acknowledged: damaged, it needs a person.
func TestADamagedWholeLineIsRefused(t *testing.T) {
	good := `{"id":"Rust_hex","v":"cut","by":"t","at":"2026-12-27T00:00:00Z"}` + "\n"
	for name, body := range map[string]string{
		"first":                   `{"id":"Rust_h` + "\n" + good,
		"in the middle":           good + `{"id":"Rust_h{"id":"Rust_serde"}` + "\n" + good,
		"last, with its newline":  good + `{"id":"Rust_h` + "\n",
		"middle, and a torn end":  good + "x\n" + good + `{"id"`,
		"whole, and not an event": good + `{"id":"Rust_hex","v":"burn","by":"t","at":"2026-12-27T00:00:00Z"}`,
	} {
		p := filepath.Join(t.TempDir(), "log.jsonl")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := Open(mustCatalog(t), p); err == nil {
			_ = s.Close()
			t.Errorf("%s: the log opened", name)
		}
		if b, _ := os.ReadFile(p); string(b) != body {
			t.Errorf("%s: a refused log was changed", name)
		}
	}
}

// The line is in the file and the disk did not confirm it: neither "saved"
// nor "could not save" is true.
func TestAFailedSyncIsAnUnknownEnd(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log.jsonl")
	s := openAt(t, p)
	s.logFile = &failing{logFile: s.logFile, half: -1, noSync: true}
	ts := serve(t, s, Config{})
	give := func() (int, string) {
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
		return res.StatusCode, string(body(t, res))
	}
	if code, b := give(); code != http.StatusInternalServerError || !strings.Contains(b, "not known whether the verdict was kept") ||
		!strings.Contains(b, `"unsure":true`) || strings.Contains(b, "could not save") || strings.Contains(b, "no space") {
		t.Errorf("%d %s", code, b)
	}
	if code, b := give(); code != http.StatusOK || !strings.Contains(b, `"changed":true`) {
		t.Errorf("given again: %d %s", code, b)
	}
	record(t, s, "Rust_serde")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	holds(t, openAt(t, p), map[string]Verdict{"Rust_hex": VerdictCut, "Rust_serde": VerdictCut})
}

// agedStore is a store that has not reached its database since readAt.
type agedStore struct {
	*Store
	readAt time.Time
}

func (a *agedStore) SnapshotAged() (map[string]State, uint64, time.Time) {
	m, seq := a.Snapshot()
	return m, seq, a.readAt
}

func TestOldVerdictsSayHowOldTheyAre(t *testing.T) {
	was := now
	t.Cleanup(func() { now = was })
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return at }
	sg, priv := signer(t)
	st := &agedStore{Store: mustOpen(t)}
	ts := serve(t, st, Config{Signer: sg})

	res := get(t, ts.URL+"/api/v1/state", operator)
	etag := res.Header.Get("ETag")
	if b := string(body(t, res)); etag == "" || strings.Contains(b, `"stale":`) || strings.Contains(b, "age_seconds") || res.Header.Get(HeaderReadAt) != "" {
		t.Errorf("verdicts of now: ETag %q, header %q", etag, res.Header.Get(HeaderReadAt))
	}

	st.readAt = at.Add(-90 * time.Minute)
	for _, path := range []string{"/api/v1/state", "/api/v1/state?history=none", "/api/v1/export.md", "/api/v1/export"} {
		hdr := map[string]string{"If-None-Match": etag}
		for k, v := range operator {
			hdr[k] = v
		}
		res := get(t, ts.URL+path, hdr)
		b := string(body(t, res))
		if res.StatusCode != http.StatusOK || res.Header.Get(HeaderReadAt) != "2026-12-27T10:30:00Z" || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d, %s %q, Cache-Control %q", path, res.StatusCode, HeaderReadAt, res.Header.Get(HeaderReadAt), res.Header.Get("Cache-Control"))
		}
		switch path {
		case "/api/v1/export.md":
			if !strings.Contains(b, "read at 2026-12-27T10:30:00Z, 1h30m0s ago") {
				t.Errorf("%s does not say how old it is", path)
			}
		case "/api/v1/export":
			payload, _, err := signed.Open([]byte(b), priv.Public(), signed.PurposeVerdicts)
			if err != nil {
				t.Fatal(err)
			}
			if ex, err := ParseExport(payload); err != nil || !ex.GeneratedAt.Equal(st.readAt) {
				t.Errorf("%s: generated_at %s (%v), want the time its verdicts were read", path, ex.GeneratedAt, err)
			}
		default:
			if !strings.Contains(b, `"stale":true`) || !strings.Contains(b, `"verdicts_read_at":"2026-12-27T10:30:00Z"`) || !strings.Contains(b, `"age_seconds":5400`) {
				t.Errorf("%s does not say how old it is", path)
			}
		}
	}
}

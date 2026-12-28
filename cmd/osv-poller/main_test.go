// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dump(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, _ := w.Create("GO-2026-0001.json")
	_, _ = f.Write([]byte(`{"id":"GO-2026-0001","affected":[{"package":{"name":"example.test/m","ecosystem":"Go"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.2.0"}]}]}]}`))
	_ = w.Close()
	return b.Bytes()
}

// The bucket serves Go; any other ecosystem answers 404.
func bucket(t *testing.T) *httptest.Server {
	body := dump(t)
	stated := crc32c(body)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Go/all.zip" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Goog-Hash", "crc32c="+stated)
		w.Header().Set("ETag", `"1"`)
		_, _ = w.Write(body)
	}))
}

func line(t *testing.T, text, prefix string) string {
	t.Helper()
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	t.Fatalf("no %q in:\n%s", prefix, text)
	return ""
}

func TestPullAllAndTextfile(t *testing.T) {
	srv := bucket(t)
	defer srv.Close()
	state, tf := t.TempDir(), t.TempDir()
	t1 := time.Unix(1_800_000_000, 0)
	var out, errb bytes.Buffer
	cfg := config{baseURL: srv.URL, ecosystems: []string{"Go"}, stateDir: state, textfile: tf, timeout: time.Minute}
	if code := pullAll(cfg, &out, &errb, func() time.Time { return t1 }, true); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	text, _ := os.ReadFile(filepath.Join(tf, "osv_poller.prom"))
	if l := line(t, string(text), "unheaded_schedule_last_success_timestamp_seconds"); !strings.HasSuffix(l, " 1800000000") {
		t.Fatalf("success %q", l)
	}
	if l := line(t, string(text), `unheaded_osv_records{ecosystem="Go"}`); !strings.HasSuffix(l, " 1") {
		t.Fatalf("records %q", l)
	}

	// A failed run keeps the last success time and says which ecosystem failed.
	t2 := t1.Add(24 * time.Hour)
	cfg.ecosystems = []string{"Go", "PyPI"}
	if code := pullAll(cfg, &out, &errb, func() time.Time { return t2 }, true); code != 1 {
		t.Fatalf("code %d with PyPI missing", code)
	}
	text, _ = os.ReadFile(filepath.Join(tf, "osv_poller.prom"))
	if l := line(t, string(text), "unheaded_schedule_last_success_timestamp_seconds"); !strings.HasSuffix(l, " 1800000000") {
		t.Fatalf("success after a failure %q", l)
	}
	if l := line(t, string(text), "unheaded_schedule_last_exit_code"); !strings.HasSuffix(l, " 1") {
		t.Fatalf("exit code %q", l)
	}
	if l := line(t, string(text), `unheaded_osv_pull_ok{ecosystem="PyPI"}`); !strings.HasSuffix(l, " 0") {
		t.Fatalf("PyPI %q", l)
	}
	if l := line(t, string(text), `unheaded_osv_records{ecosystem="Go"}`); !strings.HasSuffix(l, " 1") {
		t.Fatalf("Go records after the failed run %q", l)
	}
}

func TestRunUsage(t *testing.T) {
	var out, errb bytes.Buffer
	for _, args := range [][]string{
		{"--ecosystems", " , "},
		{"--timeout", "1s"},
		{"--timeout", "2h"},
		{"--state-dir", ""},
		{"extra"},
	} {
		if code := run(args, &out, &errb, time.Now); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
	// http is refused outside tests.
	if code := run([]string{"--base-url", "http://example.invalid", "--state-dir", t.TempDir()}, &out, &errb, time.Now); code != 2 {
		t.Errorf("http base URL: %d", code)
	}
}

// crc32c is the bucket's x-goog-hash crc32c value for body.
func crc32c(body []byte) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	return base64.StdEncoding.EncodeToString(b[:])
}

// A run that left no metrics is a failed run, and node_exporter, another user,
// can read what it left. An ecosystem that fails keeps its last count.
func TestPullAllTextfile(t *testing.T) {
	srv := bucket(t)
	state, tf := t.TempDir(), t.TempDir()
	var out, errb bytes.Buffer
	cfg := config{baseURL: srv.URL, ecosystems: []string{"Go"}, stateDir: state, textfile: tf, timeout: time.Minute}
	if code := pullAll(cfg, &out, &errb, time.Now, true); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	name := filepath.Join(tf, "osv_poller.prom")
	if st, err := os.Stat(name); err != nil || st.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, %v", st, err)
	}
	srv.Close()
	if code := pullAll(cfg, &out, &errb, time.Now, true); code != 1 {
		t.Errorf("code %d with nobody there", code)
	}
	text, _ := os.ReadFile(name)
	if l := line(t, string(text), `unheaded_osv_records{ecosystem="Go"}`); !strings.HasSuffix(l, " 1") {
		t.Errorf("the count of the copy in place is %q", l)
	}
	srv = bucket(t)
	defer srv.Close()
	cfg.baseURL, cfg.textfile = srv.URL, filepath.Join(tf, "none")
	if code := pullAll(cfg, &out, &errb, time.Now, true); code != 1 {
		t.Errorf("code %d without a textfile", code)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func dump(t *testing.T, n int) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i := range n {
		id := fmt.Sprintf("GO-2026-%04d", i+1)
		f, _ := w.Create(id + ".json")
		_, _ = f.Write([]byte(`{"id":"` + id + `","affected":[{"package":{"name":"example.test/m","ecosystem":"Go"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.2.0"}]}]}]}`))
	}
	_ = w.Close()
	return b.Bytes()
}

// The bucket serves n records of Go; any other ecosystem answers 404.
func bucket(t *testing.T, n int) *httptest.Server {
	body := dump(t, n)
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
	srv := bucket(t, 1)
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

// A dump that shrank past the bound fails the run, is named in the log and in
// a series of its own, and the setting decides the bound.
func TestADumpThatShrankIsShown(t *testing.T) {
	state, tf := t.TempDir(), t.TempDir()
	var out, errb bytes.Buffer
	one := func(n int, args ...string) (int, string) {
		srv := bucket(t, n)
		defer srv.Close()
		cfg, err := parseFlags(append([]string{"--ecosystems", "Go", "--state-dir", state, "--textfile-dir", tf}, args...), &out, &errb)
		if err != nil {
			t.Fatal(err)
		}
		cfg.baseURL = srv.URL
		code := pullAll(cfg, &out, &errb, time.Now, true)
		text, _ := os.ReadFile(filepath.Join(tf, "osv_poller.prom"))
		return code, string(text)
	}
	const refused, records = `unheaded_osv_shrunk_refused{ecosystem="Go"}`, `unheaded_osv_records{ecosystem="Go"}`
	if code, text := one(10); code != 0 || line(t, text, refused) != refused+" 0" {
		t.Fatalf("the first: exit %d\n%s", code, text)
	}
	code, text := one(5)
	if code != 1 || line(t, text, refused) != refused+" 1" || line(t, text, records) != records+" 10" {
		t.Errorf("half as many: exit %d\n%s", code, text)
	}
	if !strings.Contains(errb.String(), "5, held 10") {
		t.Errorf("the log says %q", errb.String())
	}
	t.Setenv("OSV_MAX_SHRINK_PERCENT", "50")
	if code, text := one(5); code != 0 || line(t, text, refused) != refused+" 0" || line(t, text, records) != records+" 5" {
		t.Errorf("with the bound at 50: exit %d\n%s", code, text)
	}
}

func TestRunUsage(t *testing.T) {
	var out, errb bytes.Buffer
	for _, args := range [][]string{
		{"--ecosystems", " , "},
		{"--timeout", "1s"},
		{"--timeout", "2h"},
		{"--state-dir", ""},
		{"--max-shrink-percent", "0"},
		{"--max-shrink-percent", "101"},
		{"--max-shrink-percent", "ten"},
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
	srv := bucket(t, 1)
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
	// Others write in that directory: a pipe there must not hold the run.
	if err := errors.Join(os.Remove(name), syscall.Mkfifo(name, 0o644)); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- pullAll(cfg, &out, &errb, time.Now, true) }()
	select {
	case code := <-done:
		if st, err := os.Lstat(name); code != 1 || err != nil || !st.Mode().IsRegular() {
			t.Errorf("a pipe in the textfile's place: code %d, %v, %v", code, st, err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a pipe in the textfile's place holds the run")
	}
	srv = bucket(t, 1)
	defer srv.Close()
	cfg.baseURL, cfg.textfile = srv.URL, filepath.Join(tf, "none")
	if code := pullAll(cfg, &out, &errb, time.Now, true); code != 1 {
		t.Errorf("code %d without a textfile", code)
	}
}

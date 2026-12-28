// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package osvfeed

import (
	"archive/zip"
	"bytes"
	"context"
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
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/threatfeed/osv"
)

func record(id string) []byte {
	return []byte(fmt.Sprintf(`{"id":%q,"summary":"test","affected":[{"package":{"name":"example.test/m","ecosystem":"Go"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.2.0"}]}]}]}`, id))
}

type member struct {
	name string
	data []byte
}

func zipOf(t *testing.T, ms ...member) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, m := range ms {
		f, err := w.Create(m.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func goodRecords(n int) []member {
	var ms []member
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("GO-2026-%04d", i)
		ms = append(ms, member{id + ".json", record(id)})
	}
	return ms
}

// bucket serves one zip as <eco>/all.zip with an ETag, honouring
// If-None-Match, and states a CRC32C unless sum is set to override it.
type bucket struct {
	body  []byte
	etag  string
	sum   string // "" states the true CRC32C; "-" states none
	gets  atomic.Int64
	notMo atomic.Int64
}

func (b *bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/Go/all.zip" {
		http.NotFound(w, r)
		return
	}
	b.gets.Add(1)
	if r.Header.Get("If-None-Match") == b.etag {
		b.notMo.Add(1)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	stated := crc32c(b.body)
	switch b.sum {
	case "-":
		stated = ""
	case "":
	default:
		stated = b.sum
	}
	w.Header().Add("X-Goog-Hash", "md5=AAAAAAAAAAAAAAAAAAAAAA==")
	if stated != "" {
		w.Header().Add("X-Goog-Hash", "crc32c="+stated)
	}
	w.Header().Set("ETag", b.etag)
	_, _ = w.Write(b.body)
}

func pull(t *testing.T, dir string, b *bucket, o Options) (Result, error) {
	t.Helper()
	srv := httptest.NewServer(b)
	defer srv.Close()
	o.BaseURL, o.Client = srv.URL, srv.Client()
	return Pull(context.Background(), dir, "Go", o)
}

func TestPullThenNotModified(t *testing.T) {
	dir := t.TempDir()
	b := &bucket{body: zipOf(t, goodRecords(3)...), etag: `"v1"`}
	res, err := pull(t, dir, b, Options{})
	if err != nil || !res.Changed || res.State.Records != 3 || res.State.Rejected != 0 {
		t.Fatalf("first pull: %+v %v", res, err)
	}
	vulns, err := osv.LoadDir(Current(dir, "Go"))
	if err != nil || len(vulns) != 3 {
		t.Fatalf("LoadDir: %d %v", len(vulns), err)
	}
	if fi, err := os.Stat(Current(dir, "Go")); err != nil || fi.Mode().Perm()&0o050 != 0o050 {
		t.Fatalf("records directory mode %v %v: the group cannot read it", fi.Mode(), err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "Go", "state.json")); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("state.json %v %v: the group cannot read it", fi.Mode(), err)
	}
	res, err = pull(t, dir, b, Options{Now: func() time.Time { return time.Now().Add(time.Hour) }})
	if err != nil || res.Changed || b.notMo.Load() != 1 {
		t.Fatalf("second pull: %+v %v (304s %d)", res, err, b.notMo.Load())
	}
	st, _ := ReadState(dir, "Go")
	if !st.CheckedAt.After(st.FetchedAt) || st.Records != 3 {
		t.Fatalf("state after 304: %+v", st)
	}
}

// A refused dump leaves the copy in place.
func TestRefusalsKeepTheCurrentCopy(t *testing.T) {
	for _, c := range []struct {
		name string
		b    *bucket
		o    Options
	}{
		{"crc32c mismatch", &bucket{body: zipOf(t, goodRecords(5)...), etag: `"x"`, sum: base64.StdEncoding.EncodeToString(make([]byte, 4))}, Options{}},
		{"no crc32c", &bucket{body: zipOf(t, goodRecords(5)...), etag: `"x"`, sum: "-"}, Options{}},
		{"too large", &bucket{body: zipOf(t, goodRecords(5)...), etag: `"x"`}, Options{MaxZipBytes: 100}},
		{"unpacks too large", &bucket{body: zipOf(t, goodRecords(5)...), etag: `"x"`}, Options{MaxTotalBytes: 300}},
		{"too many files", &bucket{body: zipOf(t, goodRecords(5)...), etag: `"x"`}, Options{MaxRecords: 4}},
		{"too many invalid", &bucket{body: zipOf(t, append(goodRecords(2), member{"BAD-1.json", []byte("{")}, member{"BAD-2.json", []byte("{")})...), etag: `"x"`}, Options{MaxRejected: 1}},
		{"too many invalid by default", &bucket{body: zipOf(t, append(goodRecords(20), member{"BAD-1.json", []byte("{")}, member{"BAD-2.json", []byte("{")})...), etag: `"x"`}, Options{}},
		{"not a zip", &bucket{body: []byte("not a zip"), etag: `"x"`}, Options{}},
		{"no valid record", &bucket{body: zipOf(t, member{"BAD.json", []byte("[]")}), etag: `"x"`}, Options{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := pull(t, dir, &bucket{body: zipOf(t, goodRecords(2)...), etag: `"v1"`}, Options{}); err != nil {
				t.Fatal(err)
			}
			before, _ := os.Readlink(filepath.Join(dir, "Go", "current"))
			_, err := pull(t, dir, c.b, c.o)
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("err %v, want ErrRefused", err)
			}
			after, _ := os.Readlink(filepath.Join(dir, "Go", "current"))
			vulns, lerr := osv.LoadDir(Current(dir, "Go"))
			if after != before || lerr != nil || len(vulns) != 2 {
				t.Fatalf("current %q -> %q, %d records, %v", before, after, len(vulns), lerr)
			}
			entries, _ := os.ReadDir(filepath.Join(dir, "Go"))
			for _, e := range entries {
				if e.IsDir() && e.Name() != before {
					t.Errorf("left behind: %s", e.Name())
				}
			}
		})
	}
}

// Members that are not records are counted, never written; nothing lands
// outside the records directory.
func TestHostileMembers(t *testing.T) {
	dir := t.TempDir()
	ms := append(goodRecords(300),
		member{"../escape.json", record("GO-2026-9001")},
		member{"sub/dir.json", record("GO-2026-9002")},
		member{"GO-2026-0000.json", record("GO-2026-0000")}, // a second copy of an ID
		member{"README.md", []byte("hello")},
	)
	res, err := pull(t, dir, &bucket{body: zipOf(t, ms...), etag: `"v1"`}, Options{})
	if err != nil || res.State.Records != 300 || res.State.Rejected != 4 {
		t.Fatalf("%+v %v", res.State, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.json")); err == nil {
		t.Fatal("a member escaped the records directory")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "Go", "records-*", "*.json"))
	if len(matches) != 300 {
		t.Fatalf("%d record files", len(matches))
	}
}

// Three pulls keep the newest records directory and the one before it.
func TestPruneKeepsOnePrevious(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		ts := at.Add(time.Duration(i) * time.Hour)
		if _, err := pull(t, dir, &bucket{body: zipOf(t, goodRecords(1+i)...), etag: fmt.Sprintf(`"v%d"`, i)}, Options{Now: func() time.Time { return ts }}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := filepath.Glob(filepath.Join(dir, "Go", "records-*"))
	if len(got) != 2 || !strings.HasPrefix(filepath.Base(got[0]), "records-20261207T010000Z-") || !strings.HasPrefix(filepath.Base(got[1]), "records-20261207T020000Z-") {
		t.Fatalf("records dirs %v", got)
	}
}

func TestBadEcosystemAndStatus(t *testing.T) {
	if _, err := Pull(context.Background(), t.TempDir(), "../etc", Options{}); err == nil {
		t.Fatal("a path as an ecosystem was taken")
	}
	dir := t.TempDir()
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := Pull(context.Background(), dir, "Go", Options{BaseURL: srv.URL, Client: srv.Client()}); err == nil {
		t.Fatal("a 404 was taken")
	}
}

// crc32c is the bucket's x-goog-hash crc32c value for body.
func crc32c(body []byte) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	return base64.StdEncoding.EncodeToString(b[:])
}

// "Not modified" says nothing to a host that has no records: it was taken for
// a good pull of none.
func TestNotModifiedWithoutACopyIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) }))
	defer srv.Close()
	dir := t.TempDir()
	if res, err := Pull(context.Background(), dir, "Go", Options{BaseURL: srv.URL, Client: srv.Client()}); err == nil {
		t.Fatalf("taken: %+v", res)
	}
	if _, err := ReadState(dir, "Go"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a state was written: %v", err)
	}
}

// A dump with far fewer records than are held is refused and the copy stays;
// one a little smaller is taken, and so is any first one.
func TestADumpThatShrankIsRefused(t *testing.T) {
	for _, c := range []struct {
		held, got, percent int
		refused            bool
	}{
		{10, 8, 0, false}, // the default: 20 percent
		{10, 7, 0, true},
		{10, 9, 5, true},
		{10, 1, 100, false},
		{0, 1, 0, false},
	} {
		t.Run(fmt.Sprintf("%d to %d at %d", c.held, c.got, c.percent), func(t *testing.T) {
			dir, want := t.TempDir(), c.got
			if c.held > 0 {
				if _, err := pull(t, dir, &bucket{body: zipOf(t, goodRecords(c.held)...), etag: `"v1"`}, Options{}); err != nil {
					t.Fatal(err)
				}
			}
			_, err := pull(t, dir, &bucket{body: zipOf(t, goodRecords(c.got)...), etag: `"v2"`}, Options{MaxShrinkPercent: c.percent})
			if c.refused {
				want = c.held
				if !errors.Is(err, ErrShrunk) || !errors.Is(err, ErrRefused) {
					t.Errorf("err %v, want ErrShrunk", err)
				}
			} else if err != nil {
				t.Error(err)
			}
			vulns, err := osv.LoadDir(Current(dir, "Go"))
			st, serr := ReadState(dir, "Go")
			if err != nil || serr != nil || len(vulns) != want || st.Records != want {
				t.Errorf("%d records held, state says %d, want %d: %v %v", len(vulns), st.Records, want, err, serr)
			}
			if dirs, _ := filepath.Glob(filepath.Join(dir, "Go", "records-*")); c.refused && len(dirs) != 1 {
				t.Errorf("the refused records are still there: %v", dirs)
			}
		})
	}
}

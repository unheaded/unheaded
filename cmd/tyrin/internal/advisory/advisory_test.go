// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package advisory

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"unheaded/pkg/threatfeed/osvfeed"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// osvCopy lays out osv-poller's state for one ecosystem.
func osvCopy(t *testing.T, root, eco string, fetched time.Time, records map[string]string) {
	t.Helper()
	b, _ := json.Marshal(osvfeed.State{Ecosystem: eco, FetchedAt: fetched, Current: "current"})
	write(t, filepath.Join(root, eco, "state.json"), string(b))
	for id, rec := range records {
		write(t, filepath.Join(root, eco, "current", id+".json"), rec)
	}
}

func TestBuild(t *testing.T) {
	tree := t.TempDir()
	write(t, filepath.Join(tree, "go.mod"), "module m\n\nrequire (\n\texample.test/alpha v1.2.3\n\texample.test/clean v9.9.9\n)\n")
	write(t, filepath.Join(tree, "raft", "requirements.txt"), "Flask==3.0.0\n")
	osvRoot := t.TempDir()
	fetched := time.Date(2026, 12, 7, 18, 8, 0, 0, time.UTC)
	osvCopy(t, osvRoot, "Go", fetched, map[string]string{
		"GO-1": `{"id":"GO-1","aliases":["CVE-2099-10001"],"summary":"alpha","affected":[{"package":{"name":"example.test/alpha","ecosystem":"Go"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.3.0"}]}]}]}`,
	})
	osvCopy(t, osvRoot, "PyPI", fetched, map[string]string{
		"PY-1": `{"id":"PY-1","affected":[{"package":{"name":"flask","ecosystem":"PyPI"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"3.1.0"}]}]}]}`,
	})
	kev := filepath.Join(t.TempDir(), "latest.json")
	write(t, kev, `{"title":"t","catalogVersion":"1","dateReleased":"2026-12-01T00:00:00.000Z","count":1,"vulnerabilities":[{"cveID":"CVE-2099-10001","vendorProject":"v","product":"p","vulnerabilityName":"n","dateAdded":"2026-12-01","shortDescription":"s","requiredAction":"a","dueDate":"2026-12-21"}]}`)

	items := []string{"Go_example.test-alpha", "Python_Flask_raft-requirements.txt"}
	now := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	r, err := Build(tree, osvRoot, kev, "abc123", items, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.Commit != "abc123" || !r.ScannedAt.Equal(now) || r.Components != 3 || len(r.OSV) != 2 || !r.OSV["Go"].Equal(fetched) {
		t.Fatalf("report %+v", r)
	}
	if len(r.Findings) != 2 {
		t.Fatalf("findings %+v", r.Findings)
	}
	byID := map[string]Finding{}
	for _, f := range r.Findings {
		byID[f.ID] = f
	}
	if f := byID["GO-1"]; f.Item != "Go_example.test-alpha" || !f.KEV || f.FixedIn != "1.3.0" {
		t.Errorf("GO-1: %+v", f)
	}
	if f := byID["PY-1"]; f.Item != "Python_Flask_raft-requirements.txt" || f.KEV {
		t.Errorf("PY-1 (name case differs from the catalog's): %+v", f)
	}

	// Round trip.
	out := filepath.Join(t.TempDir(), "advisories.json")
	if err := Write(out, r); err != nil {
		t.Fatal(err)
	}
	back, err := Load(out)
	if err != nil || len(back.Findings) != 2 || back.Findings[0].Item == "" || back.Commit != "abc123" {
		t.Fatalf("load: %+v %v", back, err)
	}
	var raw []map[string]any
	b, _ := os.ReadFile(out)
	var top map[string]json.RawMessage
	_ = json.Unmarshal(b, &top)
	_ = json.Unmarshal(top["findings"], &raw)
	if raw[0]["id"] == nil || raw[0]["item"] == nil || raw[0]["Finding"] != nil {
		t.Fatalf("finding fields are not flat in the file: %v", raw[0])
	}
}

// A tree with nothing in it is a wrong -root, not a clean bill.
func TestBuildEmptyTree(t *testing.T) {
	osvRoot := t.TempDir()
	osvCopy(t, osvRoot, "Go", time.Unix(1, 0), map[string]string{
		"GO-1": `{"id":"GO-1","affected":[{"package":{"name":"x","ecosystem":"Go"}}]}`,
	})
	if r, err := Build(t.TempDir(), osvRoot, "", "c", nil, time.Now()); err == nil {
		t.Fatalf("report %+v, want an error", r)
	}
}

func TestBuildWithoutOSV(t *testing.T) {
	tree := t.TempDir()
	write(t, filepath.Join(tree, "go.mod"), "module m\n")
	if _, err := Build(tree, t.TempDir(), "", "", nil, time.Now()); err == nil {
		t.Fatal("no OSV copy, and no error")
	}
}

func TestLoad(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "none.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	write(t, bad, "{")
	if _, err := Load(bad); err == nil {
		t.Fatal("bad JSON loaded")
	}
}

func TestItemID(t *testing.T) {
	for _, c := range []struct{ eco, name, src, want string }{
		{"Go", "github.com/rs/zerolog", "go.mod", "Go_github.com-rs-zerolog"},
		{"crates.io", "tokio", "crates/zhend/Cargo.lock", "Rust_tokio"},
		{"PyPI", "flask", "raft/requirements.txt", "Python_flask_raft-requirements.txt"},
		{"npm", "x", "", ""},
	} {
		if got := ItemID(c.eco, c.name, c.src); got != c.want {
			t.Errorf("%v: %q", c, got)
		}
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/threatfeed/match"
)

const (
	recordsDir = "../../pkg/threatfeed/osv/testdata/records"
	kevFixture = "../../pkg/threatfeed/osv/testdata/kev.json"
)

// tree writes a small tree with one affected component per ecosystem.
func tree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod":           "module m\n\nrequire (\n\texample.test/alpha v1.2.3\n\texample.test/clean v9.9.9\n)\n",
		"requirements.txt": "chroma-fixture==1.5.9\nranged>=1\n",
		"Cargo.lock":       "[[package]]\nname = \"serde-fixture\"\nversion = \"1.0.230\"\nsource = \"registry+x\"\n",
	}
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(root, n), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRunFindsAndOrders(t *testing.T) {
	var out, errb bytes.Buffer
	cfg := config{root: tree(t), osvDir: recordsDir, kevFile: kevFixture, jsonOut: true}
	code, err := run(cfg, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("run = %d, %v", code, err)
	}
	var got []match.Finding
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d findings: %+v", len(got), got)
	}
	if !got[0].KEV || got[0].ID != "FIXTURE-PY-0001" || got[0].FixedIn != "" {
		t.Errorf("first finding %+v, want the KEV one with no fix", got[0])
	}
	if got[1].ID != "FIXTURE-GO-0001" || got[1].KEV || got[1].FixedIn != "1.3.0" {
		t.Errorf("second finding %+v", got[1])
	}
	if got[2].ID != "FIXTURE-RS-0001" {
		t.Errorf("third finding %+v", got[2])
	}
	log := errb.String()
	if !strings.Contains(log, "not checked, not an exact pin: requirements.txt: ranged>=1") {
		t.Errorf("stderr lacks the unpinned line: %q", log)
	}
	if !strings.Contains(log, "4 components, 4 records, 3 findings (1 in KEV), 1 not an exact pin") {
		t.Errorf("stderr lacks the summary: %q", log)
	}
}

func TestFailOnFindings(t *testing.T) {
	var out, errb bytes.Buffer
	cfg := config{root: tree(t), osvDir: recordsDir, failOnFindings: true}
	code, err := run(cfg, &out, &errb)
	if err != nil || code != 1 {
		t.Fatalf("run = %d, %v, want 1", code, err)
	}
	if !strings.Contains(out.String(), "FIXTURE-GO-0001") || strings.Contains(out.String(), "FIXTURE-WD-0001") {
		t.Errorf("table: %q", out.String())
	}
}

func TestNoDataIsAnError(t *testing.T) {
	var out, errb bytes.Buffer
	if _, err := run(config{root: tree(t)}, &out, &errb); err == nil ||
		!strings.Contains(err.Error(), "--osv-dir is required") {
		t.Errorf("err = %v", err)
	}
}

// A record whose range holds a version PEP 440 does not allow (OSV's
// PYSEC-2025-189 for torch, "2.6.0-cu124") is reported as not compared; the
// other records of the ecosystem are still matched.
func TestRangeItCannotCompare(t *testing.T) {
	dir := t.TempDir()
	good, err := os.ReadFile(filepath.Join(recordsDir, "FIXTURE-PY-0001.json"))
	if err != nil {
		t.Fatal(err)
	}
	bad := `{"id":"BAD-PY-0001","affected":[{"package":{"name":"chroma-fixture","ecosystem":"PyPI"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"2.6.0-cu124"}]}]}]}`
	for n, b := range map[string][]byte{"FIXTURE-PY-0001.json": good, "BAD-PY-0001.json": []byte(bad)} {
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errb bytes.Buffer
	code, err := run(config{root: tree(t), osvDir: dir, jsonOut: true}, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("run = %d, %v: %s", code, err, errb.String())
	}
	var got []match.Finding
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "FIXTURE-PY-0001" {
		t.Fatalf("findings %+v", got)
	}
	if !strings.Contains(errb.String(), "not checked, a range it cannot compare: BAD-PY-0001 against chroma-fixture 1.5.9") ||
		!strings.Contains(errb.String(), "1 ranges not compared") {
		t.Fatalf("stderr %q", errb.String())
	}
}

// The table marks a KEV finding and shows a dash where nothing is known; a
// scan that finds nothing passes -fail-on-findings.
func TestTableAndExitRule(t *testing.T) {
	var out, errb bytes.Buffer
	cfg := config{root: tree(t), osvDir: recordsDir, kevFile: kevFixture, failOnFindings: true}
	if code, err := run(cfg, &out, &errb); err != nil || code != 1 {
		t.Fatalf("run = %d, %v", code, err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("table: %q", out.String())
	}
	for i, want := range []string{
		"KEV ID ECOSYSTEM PACKAGE VERSION FIXED SOURCE",
		"KEV FIXTURE-PY-0001 PyPI chroma-fixture 1.5.9 - requirements.txt",
		"- FIXTURE-GO-0001 Go example.test/alpha 1.2.3 1.3.0 go.mod",
	} {
		if got := strings.Join(strings.Fields(lines[i]), " "); got != want {
			t.Errorf("line %d: %q, want %q", i, got, want)
		}
	}

	cfg.root = t.TempDir()
	if code, err := run(cfg, &out, &errb); err != nil || code != 0 {
		t.Errorf("nothing found: run = %d, %v, want 0", code, err)
	}
}

// Data that cannot be read ends the scan: "no findings" would be a lie.
func TestSBOMAndUnreadableData(t *testing.T) {
	bom := filepath.Join(t.TempDir(), "bom.json")
	if err := os.WriteFile(bom, []byte(`{"packages":[{"module":"example.test/alpha","version":"v1.2.3"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	good := config{root: t.TempDir(), osvDir: recordsDir, kevFile: kevFixture, sbomFile: bom}
	if _, err := run(good, &out, &errb); err != nil || !strings.Contains(out.String(), "FIXTURE-GO-0001") {
		t.Errorf("the SBOM's module was not matched: %v, %q", err, out.String())
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func(*config){
		"no root":     func(c *config) { c.root = filepath.Join(c.root, "gone") },
		"no records":  func(c *config) { c.osvDir = filepath.Join(c.root, "gone") },
		"broken KEV":  func(c *config) { c.kevFile = bad },
		"no SBOM":     func(c *config) { c.sbomFile = filepath.Join(c.root, "gone") },
		"broken SBOM": func(c *config) { c.sbomFile = bad },
	} {
		cfg := good
		spoil(&cfg)
		if _, err := run(cfg, &out, &errb); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

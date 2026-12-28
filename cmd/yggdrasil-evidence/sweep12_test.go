// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestGates_WaiverLoggedForAnotherCVE(t *testing.T) {
	w := Waiver{CVEID: "CVE-2026-1234", Reason: "r", Approver: "a", ExpiresDate: farFuture()}
	entry := CustodyEntry{TimestampUTC: "2026-10-23T12:20:00Z", Actor: "a@b", Action: "waiver CVE-2026-12345 approved"}
	fx := buildFixturePack(t, packOpts{vulns: []vuln{{ID: w.CVEID, Severity: "HIGH"}}, waivers: []Waiver{w}, custody: []CustodyEntry{entry}})
	var out, errb bytes.Buffer
	if rc := run([]string{"verify-gates", fx.tampered("same", func(map[string][]byte) {})}, &out, &errb); rc != exitFail || !strings.Contains(errb.String(), "not logged") {
		t.Fatalf("rc=%d %s", rc, errb.String())
	}
	for text, want := range map[string]bool{
		"waiver CVE-2026-1234.": true, "CVE-2026-12345 and CVE-2026-1234": true, "XCVE-2026-1234": false, "": false,
	} {
		if namesID(text, w.CVEID) != want {
			t.Errorf("namesID(%q) = %v", text, !want)
		}
	}
}

// A file that is no Trivy report is not "no findings".
func TestCheckCVEScan_NotATrivyReport(t *testing.T) {
	fx := buildFixturePack(t, packOpts{})
	for _, body := range []string{`{}`, `{"matches":[{"vulnerability":{"id":"CVE-2026-1","severity":"Critical"}}]}`} {
		pack := fx.tampered("scan", func(f map[string][]byte) { f["cve-scan.json"] = []byte(body) })
		var out, errb bytes.Buffer
		if rc := run([]string{"verify-gates", pack}, &out, &errb); rc != exitFail || !strings.Contains(errb.String(), "not a Trivy") {
			t.Errorf("%s: rc=%d %s", body, rc, errb.String())
		}
	}
}

func TestCleanWriter(t *testing.T) {
	var b bytes.Buffer
	in := "actor \x1b[2J\u202e\tok\n"
	if n, err := (cleanWriter{&b}).Write([]byte(in)); n != len(in) || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if strings.ContainsAny(b.String(), "\x1b\u202e") || !strings.HasSuffix(b.String(), "\tok\n") {
		t.Errorf("%q", b.String())
	}
}

// What the manifest names and the pack does not hold, and a finding of a
// severity nobody counts, are no pass.
func TestGates_WhatNobodyLookedAt(t *testing.T) {
	fx := buildFixturePack(t, packOpts{})
	for name, tc := range map[string]struct {
		edit func(map[string][]byte)
		want string
	}{
		"no CycloneDX SBOM":   {func(f map[string][]byte) { delete(f, "sbom.cyclonedx.json") }, "sbom.cyclonedx.json missing"},
		"an empty one":        {func(f map[string][]byte) { f["sbom.cyclonedx.json"] = []byte("{}") }, "not a CycloneDX"},
		"no SPDX packages":    {func(f map[string][]byte) { f["sbom.spdx.json"] = []byte("{}") }, "no packages"},
		"no CIS score":        {func(f map[string][]byte) { f["cis-benchmark.json"] = []byte("{}") }, "no score_percent"},
		"no doctor exit code": {func(f map[string][]byte) { f["upc-doctor.json"] = []byte("{}") }, "no exit_code"},
		"text after a report": {func(f map[string][]byte) { f["upc-doctor.json"] = []byte(`{"exit_code":0}{"exit_code":1}`) }, "trailing data"},
		"an odd severity": {func(f map[string][]byte) {
			f["cve-scan.json"] = bytes.Replace(f["cve-scan.json"], []byte(`"Results":[`), []byte(`"Results":[{"Vulnerabilities":[{"VulnerabilityID":"CVE-2026-9","Severity":"CRITICAL "}]},`), 1)
		}, "CVE-2026-9 has severity"},
	} {
		var out, errb bytes.Buffer
		if rc := run([]string{"verify-gates", fx.tampered("x", tc.edit)}, &out, &errb); rc != exitFail || !strings.Contains(errb.String(), tc.want) {
			t.Errorf("%s: rc=%d %s", name, rc, errb.String())
		}
	}
	if errs := checkCustody(nil, nil, true); len(errs) == 0 {
		t.Error("an empty chain of custody passed")
	}
}

// Each gate is held by this check itself, with its own words, and not only by
// the schema's bounds: they are two files, and one can be loosened alone.
func TestGates_EachThreshold(t *testing.T) {
	fx := buildFixturePack(t, packOpts{})
	errsOf := func(edit func(map[string][]byte), now time.Time) string {
		t.Helper()
		var errb bytes.Buffer
		p, _ := loadPack("verify-gates", fx.tampered("x", edit), &errb)
		if p == nil {
			t.Fatal(errb.String())
		}
		return fmt.Sprint(checkGates(p, now))
	}
	if got := errsOf(func(map[string][]byte) {}, time.Now()); got != "[]" {
		t.Fatal(got)
	}
	for field, bad := range map[string]string{
		"critical": "1", "high": "1", "score_percent": "94.9", "lynis_hardening_score": "89",
		"exit_code": "1", "patch_count": "51", "total_loc_delta": "5001",
	} {
		line := regexp.MustCompile(`(?m)^(  ` + field + `:) .*$`)
		got := errsOf(func(f map[string][]byte) {
			if !line.Match(f["manifest.yaml"]) {
				t.Fatalf("no %s in the manifest", field)
			}
			f["manifest.yaml"] = line.ReplaceAll(f["manifest.yaml"], []byte("${1} "+bad))
		}, time.Now())
		if !strings.Contains(got, "."+field+" = "+bad+", gate requires") {
			t.Errorf("%s %s: %s", field, bad, got)
		}
		if field == "patch_count" && !strings.Contains(got, "overlay.patches lists 0") {
			t.Errorf("51 patches counted and none listed: %s", got)
		}
	}
}

// A waiver holds through the day it names, by UTC, and not into the next.
func TestGates_AWaiversLastDay(t *testing.T) {
	const id = "CVE-2026-1234"
	fx := buildFixturePack(t, packOpts{
		vulns:   []vuln{{ID: id, Severity: "HIGH"}},
		waivers: []Waiver{{CVEID: id, Reason: "r", Approver: "a", ExpiresDate: "2026-12-01"}},
		custody: []CustodyEntry{{TimestampUTC: "2026-10-23T12:20:00Z", Actor: "a@b", Action: "waiver " + id + " approved"}},
	})
	p, _ := loadPack("verify-gates", fx.pack, io.Discard)
	if p == nil {
		t.Fatal("the pack was not read")
	}
	if errs := checkGates(p, time.Date(2026, 12, 1, 23, 59, 59, 0, time.UTC)); len(errs) != 0 {
		t.Errorf("on its last day: %v", errs)
	}
	if errs := checkGates(p, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)); !strings.Contains(fmt.Sprint(errs), "waiver expired 2026-12-01") {
		t.Errorf("the day after: %v", errs)
	}
}

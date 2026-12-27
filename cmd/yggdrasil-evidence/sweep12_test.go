// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"bytes"
	"strings"
	"testing"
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

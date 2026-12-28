// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"os"
	"strings"
	"testing"

	"unheaded/cmd/lich-security/campaigns"
)

// The program's own example names a report without a directory.
func TestWriteReportBareName(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, p := range []string{"report.json", "a/b/report.md"} {
		if err := writeReport(p, "x"); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); string(b) != "x" {
			t.Errorf("%s: %q", p, b)
		}
	}
}

func TestPrintSummaryErrorFails(t *testing.T) {
	var b strings.Builder
	if !printSummary(&b, []campaigns.CampaignResult{{Campaign: "d9", Error: "unknown campaign: d9"}}) {
		t.Error("a campaign that did not run is a success")
	}
	if !strings.Contains(b.String(), "[ERROR] d9") || strings.Contains(b.String(), "PASS") {
		t.Errorf("%s", b.String())
	}
	if printSummary(&b, []campaigns.CampaignResult{{Campaign: "d1", TestsRun: 1, TestsPassed: 1}}) {
		t.Error("a clean campaign failed")
	}
	b.Reset()
	if !printSummary(&b, []campaigns.CampaignResult{{Campaign: "d3", NotTested: []string{"hsts_header"}}}) || !strings.Contains(b.String(), "hsts_header") {
		t.Errorf("a campaign that looked at nothing is a success:\n%s", b.String())
	}
	if !printSummary(&b, []campaigns.CampaignResult{{Campaign: "d1", Findings: []campaigns.Finding{{}}}}) {
		t.Error("a finding is a success")
	}
}

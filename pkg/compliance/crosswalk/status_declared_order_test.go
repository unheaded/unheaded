// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package crosswalk

import (
	"testing"
	"time"
)

// The order worse() holds. No source in today's catalog is shared between a
// declared and a plain control, so nothing live exercises it: DECLARED sits
// just below PASS and above every status that says something is wrong.
func TestWorse_DeclaredSitsBelowPassAndAboveTheRest(t *testing.T) {
	order := []Status{StatusFail, StatusNotAssessed, StatusStale, StatusDeclared, StatusPass}
	for i, a := range order {
		for j, b := range order {
			if got, want := worse(a, b), i < j; got != want {
				t.Errorf("worse(%s, %s) = %v, want %v", a, b, got, want)
			}
		}
	}
}

// A source two controls map is as good as under the stricter one, whichever
// comes first in the catalog.
func TestSummarize_SharedSourceTakesTheWorseStatus(t *testing.T) {
	const strict, loose = "{id: UH-A-01, title: A, statement: a, freshness_days: 7, evidence: [{kind: gate-script, ref: a.sh, maps: {fw: [R1]}}]}",
		"{id: UH-B-01, title: B, statement: b, freshness_days: 90, evidence: [{kind: gate-script, ref: a.sh, maps: {fw: [R1]}}]}"
	for _, controls := range []string{strict + ", " + loose, loose + ", " + strict} {
		c, err := Load([]byte("frameworks: [{id: fw, name: FW, requirements: [{id: R1}]}]"), []byte("controls: ["+controls+"]"))
		if err != nil {
			t.Fatal(err)
		}
		recs := []Record{rec(Source{Kind: KindGateScript, Ref: "a.sh"}, VerdictPass, 8*24*time.Hour)}
		if got := Summarize(c, recs, now).Frameworks[0].Requirements[0].Status; got != ReqIncomplete {
			t.Errorf("R1 = %s, want %s: its evidence is stale for one control", got, ReqIncomplete)
		}
	}
}

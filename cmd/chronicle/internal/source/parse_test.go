// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package source

import (
	"slices"
	"strings"
	"testing"
)

func TestADRIndex(t *testing.T) {
	rows, header, probs := ADRIndex([]byte("**Total:** 3 entries\n| [001](ADR-001-a.md) | A | **Accepted** | 2026-01-26 |\n| [002](ADR-002-b.md) | B | **Superseded** by ADR-001 (x)| 2026-02-01 |\n| [003](../../etc/passwd) | C | Accepted | 2026-02-02 |\n| [004](ADR-004-d.md) | D | Accepted | someday |\n"))
	if header != 3 || len(rows) != 2 || len(probs) != 2 {
		t.Fatalf("header %d, rows %v, problems %v", header, rows, probs)
	}
	if rows[1].Status != "Superseded by ADR-001 (x)" || rows[1].Date != "2026-02-01" {
		t.Errorf("a status that touches its bar was misread: %+v", rows[1])
	}
}

func TestADRClassKnowsItsWords(t *testing.T) {
	for s, want := range map[string]string{"Accepted + CI Gate": "force", "PIPE DREAM": "someday", "In Progress (x)": "planned", "Proposed, re-scoped": "proposed", "Partially implemented": "force", "Withdrawn": "retired"} {
		if got, err := ADRClass(s); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", s, got, err, want)
		}
	}
	for _, s := range []string{"Rejected", "", "  "} {
		if got, err := ADRClass(s); err == nil {
			t.Errorf("%q was accepted as %q; a new status must be noticed", s, got)
		}
	}
}

func TestReadPlan(t *testing.T) {
	p := ReadPlan([]byte("| 1 | Q1 | a | **Answered 2026: yes** |\n| 1 | Q2 | b | yes. **Not picked** |\n| 1 | Q3 | c | **Taken on it** |\n## PHASE 1: X\n- [x] a\n- [ ] b\n## Notes\n- [ ] c\n## PHASE 2: Y\n  - [X] d\n"))
	if p.Done != 2 || p.Open != 2 || !slices.Equal(p.Asks, []string{"Q2"}) {
		t.Fatalf("%+v", p)
	}
	if p.Phases[1] != (Boxes{1, 1}) || p.Phases[2] != (Boxes{1, 0}) || len(p.Phases) != 2 {
		t.Errorf("phases %v", p.Phases)
	}
}

const reg = `# comment
findings:
  # --- step 1
  - id: FND-1
    title: >-
      a title
      on two lines
    severity: high
    resolved:
      on: 2026-12-22
      evidence: Ubuntu 26.04
  - source: "host:x"
    severity: low
    accepted: {reason: "until: soon", until: 2027-03-22}
  - source: "host:y"
    severity: medium
`

func TestFindings(t *testing.T) {
	fs, probs := Findings([]byte(reg))
	if len(probs) != 0 || len(fs) != 3 {
		t.Fatalf("%v %v", fs, probs)
	}
	if fs[0].State() != "resolved" || fs[0].Fields["title"] != ">- a title on two lines" || !strings.Contains(fs[0].Fields["resolved"], "26.04") {
		t.Errorf("%+v", fs[0])
	}
	if fs[1].Key != "host:x" || fs[1].State() != "accepted" || fs[1].Until() != "2027-03-22" || fs[2].State() != "open" {
		t.Errorf("%+v %+v", fs[1], fs[2])
	}
}

func TestFindingsReportsWhatItCannotRead(t *testing.T) {
	for name, s := range map[string]string{
		"a changed indent": strings.Replace(reg, "    severity: low", "   severity: low", 1),
		"no severity":      strings.Replace(reg, "    severity: medium\n", "", 1),
		"a new severity":   strings.Replace(reg, "severity: medium", "severity: urgent", 1),
		"a key twice":      strings.Replace(reg, "    severity: low", "    severity: low\n    severity: high", 1),
		"no list":          "entries:\n",
		"empty":            "",
	} {
		if _, probs := Findings([]byte(s)); len(probs) == 0 {
			t.Errorf("%s: read without a word", name)
		}
	}
}

func TestRefs(t *testing.T) {
	for _, bad := range []string{"", "-x", "--output=/tmp/x", "a..b", "a b", "HEAD;id", "HEAD\n", "HEAD:x"} {
		if checkRef(bad) == nil {
			t.Errorf("%q passed", bad)
		}
	}
	for _, ok := range []string{"HEAD", "origin/main", "945afc375", "v0.1.0-alpha"} {
		if err := checkRef(ok); err != nil {
			t.Error(err)
		}
	}
}

func FuzzParsers(f *testing.F) {
	f.Add([]byte(reg))
	f.Add([]byte("| [1](a.md) | b | Accepted | 2026-01-01 |\n- [x] y\n## PHASE 99999999999999999999\n"))
	f.Add([]byte("### Age 3: x\n**Progress:** ~70%"))
	f.Fuzz(func(t *testing.T, b []byte) {
		ADRIndex(b)
		ADRTitle(b)
		_, _ = ADRClass(string(b))
		ReadPlan(b)
		_, _ = ReadTimeline(b, 3)
		AgeProgress(b, 3)
		fs, _ := Findings(b)
		for _, x := range fs {
			_ = x.State() + x.Until()
		}
	})
}

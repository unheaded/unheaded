// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package mirror

import (
	"testing"

	"unheaded/cmd/chronicle/internal/source"
)

func find(key, sev string, more ...string) source.Finding {
	f := source.Finding{Key: key, Fields: map[string]string{"severity": sev}}
	for i := 0; i+1 < len(more); i += 2 {
		f.Fields[more[i]] = more[i+1]
	}
	return f
}

// agree is a record that agrees with itself.
func agree() Input {
	return Input{ADRHeader: 5, ADRRows: 5, AgeMD: "~86%", Overall: "86%", TimelineMD: "v0x01 (13 IANA registries", Roadmap: "(13 IANA registries",
		Bench: "p99 < 50 ms | west | pending", West: source.Boxes{Done: 1, Open: 3}, Series: "| 4 | S-WEST-GROUND | x merged to develop |",
		Findings: []source.Finding{find("host-probe:west:os-supported", "high", "exposure", "Ubuntu 26.04"), find("FND-9", "high", "resolved", "Ubuntu 26.04")}}
}

func TestAnAgreeingRecordGivesNoRows(t *testing.T) {
	if r := Rows(agree()); len(r) != 0 {
		t.Fatalf("%+v", r)
	}
}

// Each rule must be able to go red, alone.
func TestEveryRuleCanGoRed(t *testing.T) {
	for subject, plant := range map[string]func(*Input){
		"Host OS": func(i *Input) { i.Findings[0].Fields["exposure"] = "Ubuntu 25.10" },
		"gate-script:x.sh": func(i *Input) {
			i.Findings = append(i.Findings, find("gate-script:x.sh", "high"))
			i.Evidence = &source.Evidence{Last: map[string]source.Seen{"gate-script:x.sh": {Verdict: "pass", At: "2026-12-24T00:00:00Z"}}}
		},
		"ADR count":       func(i *Input) { i.ADRHeader = 4 },
		"ADR status":      func(i *Input) { i.BuiltProposed = []string{"113"} },
		"Progress":        func(i *Input) { i.AgeMD = "~70%" },
		"Latency gate":    func(i *Input) { i.Bench += " The 50ms target is exceeded" },
		"S-WEST-GROUND":   func(i *Input) { i.West.Done = 0 },
		"IANA registries": func(i *Input) { i.TimelineMD = "(12 IANA registries" },
	} {
		in := agree()
		plant(&in)
		r := Rows(in)
		if len(r) != 1 || r[0].Subject != subject {
			t.Errorf("%s: got %+v", subject, r)
		}
	}
}

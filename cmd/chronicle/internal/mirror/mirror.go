// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package mirror finds where the record disagrees with itself. Pleroma is what
// is declared, Kenoma is what is found. A rule that no longer finds a
// difference gives no row, so a fixed record empties the page by itself.
package mirror

import (
	"fmt"
	"regexp"
	"strings"

	"unheaded/cmd/chronicle/internal/source"
)

// Row is one disagreement. Hand marks one that rests on a person's reading and
// not only on a comparison.
type Row struct {
	Subject  string   `json:"subject"`
	Declared string   `json:"declared"`
	Found    string   `json:"found"`
	Hand     bool     `json:"hand,omitempty"`
	Findings []string `json:"findings,omitempty"` // register entries this makes doubtful
}

// Input is what the rules compare.
type Input struct {
	ADRHeader, ADRRows         int
	AgeMD, Overall             string
	Findings                   []source.Finding
	TimelineMD, Roadmap, Bench string
	West                       source.Boxes
	Series                     string
	BuiltProposed              []string
	Evidence                   *source.Evidence // nil: not read
}

var (
	ubuntu = regexp.MustCompile(`Ubuntu (\d\d\.\d\d)`)
	iana   = regexp.MustCompile(`\((\d+) IANA registries`)
)

func first(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// Rows runs every rule.
func Rows(in Input) (out []Row) {
	add := func(r Row) { out = append(out, r) }

	// Host OS: what the open entries say, against what a closed one proved.
	var said string
	var keys []string
	var proved string
	for _, f := range in.Findings {
		if v := first(ubuntu, f.Fields["exposure"]); strings.HasSuffix(f.Key, ":os-supported") && f.State() == "open" && v != "" {
			said = v
			keys = append(keys, f.Key)
		}
		if v := first(ubuntu, f.Fields["resolved"]); v != "" {
			proved = v
		}
	}
	if said != "" && proved != "" && said != proved {
		add(Row{Subject: "Host OS", Declared: "Ubuntu " + said + " (open high findings)", Found: "Ubuntu " + proved + " (a closed finding's evidence)", Findings: keys})
	}

	// Open in the register, and passing the last time it was checked.
	if in.Evidence != nil {
		for _, f := range in.Findings {
			if o, ok := in.Evidence.Last[f.Key]; ok && f.State() == "open" && o.Verdict == "pass" {
				add(Row{Subject: f.Key, Declared: "Open, " + f.Severity() + " (findings register)", Found: "Passed on " + o.At[:min(10, len(o.At))] + " (evidence)", Findings: []string{f.Key}})
			}
		}
	}

	if in.ADRHeader >= 0 && in.ADRHeader != in.ADRRows {
		add(Row{Subject: "ADR count", Declared: fmt.Sprintf("%d (index header)", in.ADRHeader), Found: fmt.Sprintf("%d (rows in the index)", in.ADRRows)})
	}
	if n := len(in.BuiltProposed); n > 0 {
		add(Row{Subject: "ADR status", Declared: fmt.Sprintf("%d say Proposed", n), Found: "Built, in part or whole", Hand: true})
	}
	if in.AgeMD != "" && in.Overall != "" && strings.Trim(in.AgeMD, "~ ") != in.Overall {
		add(Row{Subject: "Progress", Declared: "Current Age at " + in.AgeMD + " (timeline.md)", Found: in.Overall + " overall (timeline.json). Neither is counted from closed gates"})
	}
	if strings.Contains(in.Bench, "50ms target is exceeded") && strings.Contains(in.Bench, "p99 < 50 ms | west | pending") {
		add(Row{Subject: "Latency gate", Declared: "Target beaten (BENCHMARKS.md)", Found: "That was health endpoints. The end-to-end run is pending"})
	}
	if in.West.Done == 0 && in.West.Open > 0 && regexp.MustCompile(`(?m)^\| 4 \| S-WEST-GROUND .*merged to develop`).MatchString(in.Series) {
		add(Row{Subject: "S-WEST-GROUND", Declared: fmt.Sprintf("0 of %d steps ticked (plan file)", in.West.Open), Found: "Code merged (series file)"})
	}
	if a, b := first(iana, in.TimelineMD), first(iana, in.Roadmap); a != "" && b != "" && a != b {
		add(Row{Subject: "IANA registries", Declared: a + " (timeline.md)", Found: b + " (wiki Roadmap)"})
	}
	return out
}

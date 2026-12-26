// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The promtool test of a generated rule file, generated beside it.
//
// What each kind of rule does is tested by hand on the fixtures under
// testdata/rules. This file makes the test that goes with the repository's
// own rule files, over every row at once, so that a row added to the registry
// needs no hand in a test file:
//
//   - every row's series is there and fresh: no alert of any name fires;
//   - no row's series is there, while the hosts ship and the federation
//     works: the absent twin of every row fires, and nothing else. A rule on
//     too much of something (form over) stays quiet: a counter that has
//     never counted has no series.
//
// The series of the first case are made from each row's own selector, not
// from the rule's expression: a twin that asks for a series its row does not
// name fires there.

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"unheaded/pkg/expectations"
)

// ruleSample is one input series of a test: a series with its labels, and its
// values in promtool's notation.
type ruleSample struct{ Series, Values string }

// A test runs for an hour at a sample a minute: longer than the longest hold
// and the log sources' own.
const (
	testSamples   = 70
	testAt        = "1h"
	valuesOne     = "1x70"
	valuesCount   = "0+10x70"     // a counter that counts
	valuesClock   = "0+60x70"     // a Unix time that follows the test's clock
	valuesLongAgo = "-1000000x70" // a boot long before the test began
)

// ruleTestFile is the test of a rule file: tests/<name>_test.yml beside it,
// where scripts/check-prometheus-rules.sh looks.
func ruleTestFile(ruleFile string) string {
	base := strings.TrimSuffix(path.Base(ruleFile), ".yml")
	return path.Join(path.Dir(ruleFile), "tests", base+"_test.yml")
}

var (
	seriesLiteral = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*(\{(\s*[a-zA-Z_][a-zA-Z0-9_]*="(?:[^"\\]|\\.)*"\s*,?)*\})?$`)
	labelPair     = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"`)
	absentOf      = regexp.MustCompile(`absent_over_time\(([a-zA-Z_:][a-zA-Z0-9_:]*(?:\{(?:[^{}"]|"(?:[^"\\]|\\.)*")*\})?)\[`)
)

// isThere notes a series that exists while the row's signal is present.
func (b *builder) isThere(r expectations.Row, selector, values string) {
	b.note(b.there, r, selector, values)
}

// isAlways notes a series that exists whatever becomes of the rows' own:
// a host that ships, a federation that works.
func (b *builder) isAlways(r expectations.Row, selector, values string) {
	b.note(b.there, r, selector, values)
	b.note(b.always, r, selector, values)
}

func (b *builder) note(to map[string][]ruleSample, r expectations.Row, selector, values string) {
	if !seriesLiteral.MatchString(selector) {
		b.bad(r, "its test cannot be written: %s holds a matcher that is not label=\"value\", so no series can be made from it", selector)
		return
	}
	file := fileOf(r)
	if !slices.ContainsFunc(to[file], func(s ruleSample) bool { return s.Series == selector }) {
		to[file] = append(to[file], ruleSample{selector, values})
	}
}

// labelsOf returns the name of a series or selector and its label=value pairs.
func labelsOf(s string) (string, map[string]string) {
	name, rest, _ := strings.Cut(s, "{")
	out := map[string]string{}
	for _, m := range labelPair.FindAllStringSubmatch(rest, -1) {
		v, err := strconv.Unquote(`"` + m[2] + `"`)
		if err != nil {
			v = m[2]
		}
		out[m[1]] = v
	}
	return name, out
}

// selects reports whether a selector of equality matchers selects a series.
func selects(selector, series string) bool {
	n, want := labelsOf(selector)
	m, have := labelsOf(series)
	if n != m {
		return false
	}
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

// renderTest writes the test of one rule file.
func renderTest(ruleFile string, rules []rule, there, always []ruleSample, registry string) ([]byte, error) {
	var names []string
	for _, r := range rules {
		if !slices.Contains(names, r.Alert) {
			names = append(names, r.Alert)
		}
	}
	sort.Strings(names)
	var b bytes.Buffer
	fmt.Fprintf(&b, `# SPDX-License-Identifier: GPL-3.0-or-later
# generated from %s; do not edit.
# Regenerate: go run ./cmd/warden rules. promtool test rules %s (from this directory)
#
# Two cases over every row of ../%s at once. What each kind of rule does is
# tested by hand on fixtures: cmd/warden/testdata/rules/tests.
rule_files:
  - ../%s
evaluation_interval: 1m
tests:
`, registry, path.Base(ruleTestFile(ruleFile)), path.Base(ruleFile), path.Base(ruleFile))
	input := func(samples []ruleSample) {
		samples = slices.Clone(samples)
		sort.Slice(samples, func(i, j int) bool { return samples[i].Series < samples[j].Series })
		if len(samples) == 0 {
			b.WriteString("    input_series: []\n")
			return
		}
		b.WriteString("    input_series:\n")
		for _, s := range samples {
			fmt.Fprintf(&b, "      - series: %s\n        values: %s\n", yamlString(s.Series), yamlString(s.Values))
		}
	}
	b.WriteString("  # Every row's series is there and fresh: nothing fires.\n  - interval: 1m\n")
	input(there)
	b.WriteString("    alert_rule_test:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "      - eval_time: %s\n        alertname: %s\n        exp_alerts: []\n", testAt, n)
	}
	b.WriteString("\n  # No row's series is there; the hosts ship and the federation works. The\n  # twin of every row says so, and a rule on too much of something is quiet.\n  - interval: 1m\n")
	input(always)
	b.WriteString("    alert_rule_test:\n")
	for _, n := range names {
		var fire []rule
		for _, r := range rules {
			if r.Alert != n || r.Finding != "absent" {
				continue
			}
			m := absentOf.FindStringSubmatch(r.Expr)
			if m == nil {
				return nil, fmt.Errorf("%s: the twin of %s (%s) does not ask absent_over_time of one selector: its test cannot be written", r.Signal, r.Alert, r.Finding)
			}
			if !slices.ContainsFunc(always, func(s ruleSample) bool { return selects(m[1], s.Series) }) {
				fire = append(fire, r)
			}
		}
		if len(fire) == 0 {
			fmt.Fprintf(&b, "      - eval_time: %s\n        alertname: %s\n        exp_alerts: []\n", testAt, n)
			continue
		}
		fmt.Fprintf(&b, "      - eval_time: %s\n        alertname: %s\n        exp_alerts:\n", testAt, n)
		for _, r := range fire {
			// An absent twin carries the labels its selector names; the
			// rule's own win.
			_, labels := labelsOf(absentOf.FindStringSubmatch(r.Expr)[1])
			for k, v := range map[string]string{"severity": "warning", "urgency": r.Urgency, "signal": r.Signal, "kind": r.Kind, "host": r.Host, "finding": r.Finding} {
				labels[k] = v
			}
			b.WriteString("          - exp_labels:\n")
			for _, k := range sortedPaths(labels) {
				if labels[k] != "" {
					fmt.Fprintf(&b, "              %s: %s\n", k, yamlString(labels[k]))
				}
			}
			fmt.Fprintf(&b, "            exp_annotations:\n              summary: %s\n              description: %s\n              runbook_url: %s\n",
				yamlString(r.Summary), yamlString(r.Description), yamlString(r.Runbook))
		}
	}
	return b.Bytes(), nil
}

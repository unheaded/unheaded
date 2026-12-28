// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/expectations"
)

var update = flag.Bool("update", false, "rewrite the golden files under testdata/rules from what the generator writes now")

const fixtures = "testdata/rules"

// fixtureTree is what the generator knows of the tree beside the registry,
// for the fixtures: one federated job, one workflow, every series named.
func fixtureTree() tree {
	return tree{
		Federated: map[string]bool{"kanban-app": true},
		Named:     func(string) bool { return true },
	}
}

// fixtureKinds are the registries under testdata/rules, one a kind. The file
// each one gives is <name>.yml there, a module's <name>.<module>.yml: real
// rule files, which scripts/check-prometheus-rules.sh loads and tests.
var fixtureKinds = []string{"scrape", "series", "file", "ready", "log-source", "volume", "job", "workflow", "delivery", "warden", "boot"}

func loadFixture(t *testing.T, name string) *expectations.File {
	t.Helper()
	sources := filepath.Join(fixtures, "none.sources.yaml")
	if own := filepath.Join(fixtures, name+".sources.yaml"); exists(own) {
		sources = own
	}
	f, err := expectations.Load(filepath.Join(fixtures, name+".registry.yaml"), expectations.Options{LogSources: sources})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// generate returns the rules of a fixture, by output file.
func generate(t *testing.T, name string) map[string][]rule {
	t.Helper()
	out, errs := buildRules(loadFixture(t, name), fixtureTree(), defaultOptions())
	if len(errs) > 0 {
		t.Fatalf("%s: %v", name, errs)
	}
	return out
}

func all(files map[string][]rule) (out []rule) {
	for _, p := range sortedPaths(files) {
		out = append(out, files[p]...)
	}
	return out
}

// goldenName is the fixture file a generated path stands for.
func goldenName(fixture, path string) string {
	if m := regexp.MustCompile(`^modules/([^/]+)/`).FindStringSubmatch(path); m != nil {
		return fixture + "." + m[1] + ".yml"
	}
	return fixture + ".yml"
}

// One registry fixture a kind gives exactly the rule text expected.
func TestGolden(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range fixtureKinds {
		files := generate(t, name)
		for _, p := range sortedPaths(files) {
			golden := filepath.Join(fixtures, goldenName(name, p))
			seen[filepath.Base(golden)] = true
			got := render(files[p], "config/monitoring/expectations.yaml")
			if *update {
				if err := os.WriteFile(golden, got, 0o600); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Errorf("%s: %v (go test ./cmd/warden -run TestGolden -update writes it; read the diff)", name, err)
				continue
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s: %s is not what the generator writes now (-update rewrites it; read the diff):\n%s", name, golden, firstDiff(string(want), string(got)))
			}
		}
	}
	// A golden file no fixture makes any more would still be loaded and tested.
	have, _ := filepath.Glob(filepath.Join(fixtures, "*.yml"))
	for _, h := range have {
		if !seen[filepath.Base(h)] {
			t.Errorf("%s: no fixture gives this file", h)
		}
	}
}

func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range min(len(w), len(g)) {
		if w[i] != g[i] {
			return "line " + strconv.Itoa(i+1) + "\n  file: " + w[i] + "\n  now:  " + g[i]
		}
	}
	return "one is longer: " + strconv.Itoa(len(w)) + " lines in the file, " + strconv.Itoa(len(g)) + " now"
}

// Every alert says which row it speaks for, in labels a registry field
// vouches for, starts at urgency none, and leads to the row's runbook with a
// summary made of the row's own words.
func TestEveryRuleCarriesItsRow(t *testing.T) {
	for _, name := range fixtureKinds {
		f := loadFixture(t, name)
		rules := all(generate(t, name))
		if len(rules) == 0 {
			t.Errorf("%s: no rule at all", name)
		}
		for _, r := range rules {
			where := name + ": " + r.Alert + " " + r.Signal + " " + r.Finding
			if r.Urgency != "none" {
				t.Errorf("%s: urgency %q; a generated rule starts at none (D8)", where, r.Urgency)
			}
			if !expectations.ValidSignal(r.Signal) || r.Kind == "" || r.Host == "" || r.Finding == "" || r.For == "" {
				t.Errorf("%s: signal, kind, host, finding or for is missing: %+v", where, r)
			}
			if _, ok := f.Hosts[r.Host]; !ok {
				t.Errorf("%s: host %q is not the registry's", where, r.Host)
			}
			row, ok := f.Row(r.Signal)
			if r.Alert == alertNotEvaluated {
				if ok || r.Runbook == "" || r.Summary == "" {
					t.Errorf("%s: the warden's own alert stands for no row and needs its own words: %+v", where, r)
				}
				continue
			}
			if !ok {
				t.Errorf("%s: no such row", where)
				continue
			}
			if r.Runbook != row.Runbook || r.Runbook == "" {
				t.Errorf("%s: runbook_url %q, the row says %q", where, r.Runbook, row.Runbook)
			}
			if !strings.Contains(r.Summary, row.Absence) {
				t.Errorf("%s: the summary does not hold the row's absence:\n%s", where, r.Summary)
			}
			if r.Kind != row.Kind || r.Host != row.Host {
				t.Errorf("%s: kind %s host %s, the row says %s %s", where, r.Kind, r.Host, row.Kind, row.Host)
			}
			if !row.Owed() || row.RuleHeld != "" {
				t.Errorf("%s: a rule for a row that is %s, held %q", where, row.Status, row.RuleHeld)
			}
		}
	}
}

// What the rendered file holds is what the rule says: the labels and the
// annotations are read back from the YAML, not from the struct.
func TestRenderedFileSaysTheSame(t *testing.T) {
	for _, name := range fixtureKinds {
		for p, rules := range generate(t, name) {
			var doc ruleDoc
			if err := yaml.Unmarshal(render(rules, "x.yaml"), &doc); err != nil {
				t.Fatalf("%s %s: %v", name, p, err)
			}
			var got []rule
			for _, g := range doc.Groups {
				if g.Interval == "" || !strings.HasPrefix(g.Name, "expectations-") {
					t.Errorf("%s: group %q interval %q", name, g.Name, g.Interval)
				}
				for _, r := range g.Rules {
					if r.Labels["urgency"] != "none" || r.Labels["severity"] == "" || r.Annotations["runbook_url"] == "" {
						t.Errorf("%s: %s %v: urgency, severity or runbook_url", name, r.Alert, r.Labels)
					}
					got = append(got, r.rule(g.Name))
				}
			}
			if len(got) != len(rules) {
				t.Fatalf("%s: %d rules in the file, %d made", name, len(got), len(rules))
			}
			for i := range rules {
				if d := rules[i].differs(got[i]); d != "" {
					t.Errorf("%s: %s %s: the file's %s differs", name, rules[i].Alert, rules[i].Signal, d)
				}
			}
		}
	}
}

// No data is never quiet: every rule that reads a series has a twin that
// fires when the series is not there. A rule on too much of something has
// none: a counter that has never counted has no series.
func TestEveryRuleHasItsAbsentTwin(t *testing.T) {
	twin := map[string][]string{
		alertScrape: {"down", "absent"}, alertAbsent: {"absent"}, alertStale: {"stale", "absent"},
		alertReady: {"not-ready", "no-gauge"}, alertLog: {"silent", "absent"}, alertVolume: {"drop", "absent"},
		alertJob: {"late", "absent"}, alertRun: {"late", "absent"}, alertOver: {"over"},
		alertMissing: {"missing"}, alertNotEvaluated: {"fewer", "absent"}, alertDelivery: {"stale", "absent"},
	}
	seenAlerts := map[string]bool{}
	for _, name := range fixtureKinds {
		by := map[string][]string{}
		for _, r := range all(generate(t, name)) {
			by[r.Alert+" "+r.Signal] = append(by[r.Alert+" "+r.Signal], r.Finding)
			seenAlerts[r.Alert] = true
			if r.Finding == "absent" && !strings.Contains(r.Expr, "absent") {
				t.Errorf("%s: %s %s: the absent twin does not ask whether the series is there:\n%s", name, r.Alert, r.Signal, r.Expr)
			}
			if r.Alert == alertOver && strings.Contains(r.Expr, "absent") {
				t.Errorf("%s: %s: a rule on too much fires when nothing ever counted:\n%s", name, r.Signal, r.Expr)
			}
		}
		for k, got := range by {
			slices.Sort(got)
			want := slices.Clone(twin[strings.Fields(k)[0]])
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s: %s has findings %v, want %v", name, k, got, want)
			}
		}
	}
	for a := range twin {
		if !seenAlerts[a] {
			t.Errorf("no fixture makes %s: its rule text is held by nothing", a)
		}
	}
	if len(twin) != len(generated) {
		t.Errorf("%d alert names with a twin here, %d generated", len(twin), len(generated))
	}
}

func signals(rules []rule, alert string) (out []string) {
	for _, r := range rules {
		if r.Alert == alert && !slices.Contains(out, r.Signal) {
			out = append(out, r.Signal)
		}
	}
	return out
}

// D9: a host whose warden is planned gets no rule that reads a warden's
// series; a live one gets one for each row its warden answers for.
func TestOnlyALiveWardenIsRead(t *testing.T) {
	rules := all(generate(t, "warden"))
	want := []string{"pihole/log-source/journal", "west/container/dns", "west/file/textfile-night", "west/page/web", "west/ready/asked", "west/unit/app", "west/unit/byhand"}
	got := signals(rules, alertMissing)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("ExpectationMissing for %v, want %v: west is live and watches the Pi-hole, east is planned", got, want)
	}
	if got := signals(rules, alertNotEvaluated); !slices.Equal(got, []string{"west/warden/signals"}) {
		t.Errorf("ExpectationsNotEvaluated for %v, want west only", got)
	}
	for _, r := range rules {
		if r.Alert == alertNotEvaluated && r.Finding == "fewer" && !strings.Contains(r.Expr, "< 7") {
			t.Errorf("the warden of west answers for 7 rows:\n%s", r.Expr)
		}
	}
	for _, name := range fixtureKinds {
		if name == "warden" {
			continue
		}
		for _, r := range all(generate(t, name)) {
			if strings.Contains(r.Expr, "unheaded_expectation_missing") || strings.Contains(r.Expr, "unheaded_warden_") {
				t.Errorf("%s: %s reads a warden's series and no warden is live", name, r.Signal)
			}
		}
	}
}

// A row that is planned, waived, a known gap or held back gets no rule, and
// neither does a row no rule can judge.
func TestNoRuleForWhatIsNotOwed(t *testing.T) {
	for name, quiet := range map[string][]string{
		"scrape":     {"east/scrape/trace"},
		"series":     {"west/series/planned", "west/series/held"},
		"ready":      {"west/ready/asked", "west/ready/old"},
		"log-source": {"pihole/log-source/dns", "west/log-source/quiet", "west/log-source/audit-log"},
		"job":        {"west/job/any"},
		"workflow":   {"west/workflow/weekly"},
		"file":       {"west/file/latest", "west/file/textfile-night"},
		"warden":     {"east/unit/app", "west/unit/planned", "west/unit/waived"},
	} {
		f := loadFixture(t, name)
		rules := all(generate(t, name))
		for _, s := range quiet {
			if _, ok := f.Row(s); !ok {
				t.Fatalf("%s: the fixture has no row %s", name, s)
			}
			for _, r := range rules {
				if r.Signal == s {
					t.Errorf("%s: a rule %s for %s", name, r.Alert, s)
				}
			}
		}
	}
}

// The output is sorted and the same on every run, whatever the order of rows.
func TestSortedAndTheSameOnEveryRun(t *testing.T) {
	for _, name := range fixtureKinds {
		f := loadFixture(t, name)
		first := all(generate(t, name))
		slices.Reverse(f.Rows)
		out, errs := buildRules(f, fixtureTree(), defaultOptions())
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		second := all(out)
		if len(first) != len(second) {
			t.Fatalf("%s: %d rules, then %d", name, len(first), len(second))
		}
		for i := range first {
			if first[i] != second[i] {
				t.Fatalf("%s: rule %d is %s %s, and with the rows turned round %s %s", name, i, first[i].Alert, first[i].Signal, second[i].Alert, second[i].Signal)
			}
		}
		for p, rules := range out {
			if !slices.IsSortedFunc(rules, compareRules) {
				t.Errorf("%s: %s is not sorted", name, p)
			}
		}
	}
}

func findRule(t *testing.T, rules []rule, signal, finding string) rule {
	t.Helper()
	for _, r := range rules {
		if r.Signal == signal && r.Finding == finding {
			return r
		}
	}
	t.Fatalf("no rule %s %s", signal, finding)
	return rule{}
}

// The windows are the row's own, and a long one stands in the expression,
// never in for: Prometheus forgets a pending alert when its host is off for
// the night, so a day's hold would never end on west.
func TestWindowsAreTheRows(t *testing.T) {
	series := all(generate(t, "series"))
	if r := findRule(t, series, "west/series/board-change", "stale"); !strings.Contains(r.Expr, "[14d]") || !strings.Contains(r.Expr, "> 1209600") {
		t.Errorf("board-change: 14d in the expression:\n%s", r.Expr)
	}
	if r := findRule(t, series, "west/series/mail-refused", "over"); r.For != "1m" || !strings.Contains(r.Expr, `outcome="failed"`) {
		t.Errorf("over: the row's expression, held for its max_silence:\n%s\nfor %s", r.Expr, r.For)
	}
	for _, name := range fixtureKinds {
		for _, r := range all(generate(t, name)) {
			d, err := expectations.ParseWindow(r.For)
			if err != nil || d > maxHold {
				t.Errorf("%s: %s %s: for %s; over %s it would never end on a host that is off at night", name, r.Signal, r.Finding, r.For, maxHold)
			}
			// Nothing but a rule on too much, and the warden's own count,
			// waits in for: for longer than two evaluations.
			if r.Alert != alertOver && r.Finding != "fewer" && r.For != "2m" && r.For != "10m" {
				t.Errorf("%s: %s %s: for %s: a hold is no grace; the grace stands in the expression", name, r.Signal, r.Finding, r.For)
			}
		}
	}
}

// No rule may fire on a normal boot. What was due while the host was off has
// the stack's own first hours to catch up: a rule by the wall clock is quiet
// until the monitoring stack has run for the producer's period, the boot's
// grace at least. A hold in for: is no such grace for a producer that runs
// every four hours, and the kernel's boot is not the stack's start.
func TestGraceCountsFromTheStacksStart(t *testing.T) {
	since := func(seconds string) string {
		return `unless on () (time() - process_start_time_seconds{job="prometheus"} < ` + seconds + `)`
	}
	for _, c := range []struct{ fixture, signal, finding, grace, why string }{
		{"series", "west/series/feed", "stale", "14400", "its period, 4h, is longer than the boot's grace"},
		{"series", "west/series/feed", "absent", "14400", "the twin has the same grace"},
		{"series", "west/series/board-change", "stale", "604800", "its period, 7d"},
		{"series", "west/series/host-state", "stale", "1800", "the boot's grace, 30m, is longer than its period"},
		{"series", "west/series/boot", "absent", "1800", "a present row has no period: the boot's grace, or its window"},
		{"file", "west/file/textfile-host-state", "stale", "1800", "a textfile's timer"},
		{"job", "west/job/sweep", "late", "86400", "a daily job"},
		{"workflow", "west/workflow/nightly", "absent", "86400", "a daily workflow"},
		{"volume", "west/volume/log-lines", "absent", "3600", "gone for its window, 1h"},
		// R8: "has answered no scrape for 5m" is true only of a stack that
		// has run for 5m.
		{"scrape", "west/scrape/node", "down", "300", "its own window"},
		{"scrape", "west/scrape/relay", "absent", "600", "its own window"},
		{"scrape", "west/scrape/board", "absent", "300", "its own window, beside the federation's"},
		{"ready", "west/ready/dashboard-backend", "not-ready", "300", "its own window"},
		{"ready", "west/ready/dashboard-backend", "no-gauge", "300", "its own window"},
		// R7: a host's whole log, from the stack's start, not the kernel's.
		{"log-source", "west/log-source/any", "silent", "1800", "the boot's grace"},
		{"log-source", "pihole/log-source/any", "absent", "1800", "the boot's grace"},
		{"warden", "west/warden/signals", "absent", "1800", "the warden starts with the host"},
	} {
		r := findRule(t, all(generate(t, c.fixture)), c.signal, c.finding)
		if !strings.HasSuffix(strings.TrimSpace(r.Expr), since(c.grace)) {
			t.Errorf("%s %s: no grace of %s s from the stack's start (%s):\n%s", c.signal, c.finding, c.grace, c.why, r.Expr)
		}
	}
	for _, name := range fixtureKinds {
		for _, r := range all(generate(t, name)) {
			if strings.Contains(r.Expr, "time() - node_boot_time_seconds") {
				t.Errorf("%s: %s %s counts a grace from the kernel's boot:\n%s", name, r.Signal, r.Finding, r.Expr)
			}
		}
	}
	o := defaultOptions()
	o.StackJob = "prom"
	out, errs := buildRules(loadFixture(t, "scrape"), fixtureTree(), o)
	if len(errs) > 0 || !strings.Contains(findRule(t, all(out), "west/scrape/node", "down").Expr, `process_start_time_seconds{job="prom"}`) {
		t.Errorf("--stack-job is not the job asked for its start: %v", errs)
	}
}

// A window of hours up is judged by the warden, who keeps the hours. Such a
// row has no rule of its own that reads a time by the wall clock; where the
// host's warden is live its rule reads the warden's verdict (D9).
func TestHoursUpAreTheWardens(t *testing.T) {
	for _, r := range all(generate(t, "file")) {
		if r.Signal == "west/file/textfile-night" {
			t.Errorf("a planned warden, and a rule %s (%s) for a file that counts hours up:\n%s", r.Alert, r.Finding, r.Expr)
		}
	}
	var got []string
	for _, r := range all(generate(t, "warden")) {
		if r.Signal == "west/file/textfile-night" {
			got = append(got, r.Alert+" "+r.Finding)
			if strings.Contains(r.Expr, "time()") {
				t.Errorf("a live warden, and the rule still reads a time:\n%s", r.Expr)
			}
		}
	}
	if !slices.Equal(got, []string{alertMissing + " missing"}) {
		t.Errorf("a live warden: rules %v for the file that counts hours up, want the warden's verdict alone", got)
	}
}

// A job that only VictoriaMetrics scrapes reaches Prometheus by federation:
// while that is down its absence is the federation's finding, one alert a
// cause. A job Prometheus scrapes itself has no such guard.
func TestFederatedJobHangsOnTheFederation(t *testing.T) {
	rules := all(generate(t, "scrape"))
	if r := findRule(t, rules, "west/scrape/board", "absent"); !strings.Contains(r.Expr, `up{job="victoria-federate"}`) {
		t.Errorf("a federated job's absence does not ask for the federation:\n%s", r.Expr)
	}
	if r := findRule(t, rules, "west/scrape/node", "absent"); strings.Contains(r.Expr, "victoria-federate") {
		t.Errorf("a job of Prometheus' own asks for the federation:\n%s", r.Expr)
	}
	if r := findRule(t, rules, "west/scrape/node", "down"); !strings.Contains(r.Expr, `instance="[fd00::1]:9100"`) {
		t.Errorf("the row's instance is not in the selector:\n%s", r.Expr)
	}
}

// R8. "Down" says what was measured: the series, the window, and that every
// sample in it was 0 while the stack ran, so that nobody reads it as "the
// target was looked at once and did not answer".
func TestScrapeDownSaysWhatItMeasured(t *testing.T) {
	r := findRule(t, all(generate(t, "scrape")), "west/scrape/relay", "down")
	want := `west/scrape/relay: every sample of up{job="syslog-relay"} in 10m is 0, and the stack has run for longer than that`
	if r.Description != want {
		t.Errorf("description %q, want %q", r.Description, want)
	}
	if !strings.Contains(r.Summary, "has answered no scrape for 10m") {
		t.Errorf("summary %q", r.Summary)
	}
}

// A host's whole log: 30 minutes by the wall clock, the series gone as well,
// and quiet for boot_grace after the host that carries it boots.
func TestAnySourceHasAGrace(t *testing.T) {
	rules := all(generate(t, "log-source"))
	for _, host := range []string{"west", "pihole"} {
		for _, finding := range []string{"silent", "absent"} {
			r := findRule(t, rules, host+"/log-source/any", finding)
			if !strings.Contains(r.Expr, `host="`+host+`"`) || !strings.Contains(r.Expr, "[30m]") {
				t.Errorf("%s %s: its own host and window:\n%s", host, finding, r.Expr)
			}
		}
	}
	f := loadFixture(t, "log-source")
	f.Defaults.BootGrace = ""
	if _, errs := buildRules(f, fixtureTree(), defaultOptions()); len(errs) == 0 || !strings.Contains(errs[0].Error(), "boot_grace") {
		t.Errorf("no boot_grace, and: %v", errs)
	}
}

// A single source counts its host's hours up: a rule says only what it can
// know. No line while the host was up for the whole window inside one, two or
// four of them by the wall clock; and the hard end by the wall clock alone.
func TestHostUpSaysOnlyWhatARuleKnows(t *testing.T) {
	rules := all(generate(t, "log-source"))
	r := findRule(t, rules, "west/log-source/app", "silent")
	for _, w := range []string{"[6h:10m])) >= 36", "[12h:10m])) >= 36", "[1d:10m])) >= 36", "[14d]", `unit="app.service"`, `host="west"`} {
		if !strings.Contains(r.Expr, w) {
			t.Errorf("app: no %s in:\n%s", w, r.Expr)
		}
	}
	if strings.Contains(r.Expr, "[2d:10m]") {
		t.Errorf("app: more than three windows:\n%s", r.Expr)
	}
	// The hard end speaks of a count that was there 14 days ago, not of one
	// that is merely there: a young count says nothing of the time before it.
	if !strings.Contains(r.Expr, `count(present_over_time(unheaded_log_lines_total{host="west",unit="app.service"}[10m] offset 14d)) > 0`) {
		t.Errorf("app: the hard end does not ask for a count that is 14 days old:\n%s", r.Expr)
	}
	// Silent is said of a source that was seen inside the hard end; one that
	// never was is the twin's alone.
	if !strings.Contains(r.Expr, `and on () (count(present_over_time(unheaded_log_lines_total{host="west",unit="app.service"}[14d])) > 0)`) {
		t.Errorf("app: silent does not ask whether the source was ever seen:\n%s", r.Expr)
	}
	// While the host ships nothing at all, that is the any row's finding.
	if !strings.Contains(r.Expr, `sum(increase(unheaded_log_lines_total{host="west"}[30m])) > 0`) {
		t.Errorf("app: no guard on the host still shipping:\n%s", r.Expr)
	}
	// Zero lines ever is not quiet (case h): the twin looks back to the hard end.
	if a := findRule(t, rules, "west/log-source/app", "absent"); !strings.Contains(a.Expr, "absent_over_time") || !strings.Contains(a.Expr, "[14d]") {
		t.Errorf("app: the absent twin:\n%s", a.Expr)
	}
	// A device is read from the relay's own gauge (case e), 24h for this one.
	d := findRule(t, rules, "pihole/log-source/journal", "silent")
	if !strings.Contains(d.Expr, `syslog_relay_source_last_seen_timestamp_seconds{source="pihole/journal"}`) || !strings.Contains(d.Expr, "> 86400") {
		t.Errorf("journal: the relay's gauge and its own day:\n%s", d.Expr)
	}
	// Its day is a day in which the relay's host was up, and the hard end is
	// by the wall clock: a rule that read the gauge's age alone would blame
	// the device for a weekend in which nobody listened.
	if !strings.Contains(d.Expr, `max(count_over_time(node_boot_time_seconds{job="node_exporter",instance="[fd00::1]:9100"}[1d:10m])) >= 144`) || !strings.Contains(d.Expr, "> 1209600") {
		t.Errorf("journal: the hours its listener was up are not asked, or the hard end is gone:\n%s", d.Expr)
	}
	// A window of seven days ends at twice itself, which is the longer.
	w := findRule(t, rules, "west/log-source/compose-web", "silent")
	if !strings.Contains(w.Expr, "[14d]") || !strings.Contains(w.Expr, `unit="u-web"`) {
		t.Errorf("compose-web:\n%s", w.Expr)
	}
	// R11: a series is new, and so a line, only where Vector was seen without
	// it a step before, or where Vector itself has just started. After a gap
	// of Prometheus alone every counter looks new and none is.
	for _, want := range []string{`present_over_time(up{job="vector"}[10m] offset 10m)`, `vector_uptime_seconds{job="vector"} < 1200`} {
		if !strings.Contains(r.Expr, want) {
			t.Errorf("app: no %s in:\n%s", want, r.Expr)
		}
	}
	o := defaultOptions()
	o.LogJob = "shipper"
	out, errs := buildRules(loadFixture(t, "log-source"), fixtureTree(), o)
	if len(errs) > 0 || !strings.Contains(findRule(t, all(out), "west/log-source/app", "silent").Expr, `up{job="shipper"}`) {
		t.Errorf("--log-job is not the job asked: %v", errs)
	}
}

// A volume drop needs its history, a median worth judging, and a series that
// was already there when the window began: an hour that began with a boot is
// short, not low.
func TestVolumeDrop(t *testing.T) {
	rules := all(generate(t, "volume"))
	c := findRule(t, rules, "west/volume/log-lines", "drop")
	for _, w := range []string{"< 0.1 *", ">= 190", ">= 4", "offset 7d", "[1h]", `count(unheaded_log_lines_total{host="west"} offset 1h)`} {
		if !strings.Contains(c.Expr, w) {
			t.Errorf("log-lines: no %s in:\n%s", w, c.Expr)
		}
	}
	if strings.Contains(c.Expr, "offset 8d") {
		t.Errorf("log-lines: more days than the baseline's:\n%s", c.Expr)
	}
	g := findRule(t, rules, "west/volume/backup-size", "drop")
	if strings.Contains(g.Expr, "increase(") || !strings.Contains(g.Expr, "< 0.5 *") || !strings.Contains(g.Expr, ">= 2") || strings.Contains(g.Expr, "offset 4d") {
		t.Errorf("backup-size: a gauge, with the row's own baseline:\n%s", g.Expr)
	}
}

// A module's rows go to the module's own rules directory, loaded only while
// its switch is on.
func TestModuleRowsGoToTheModule(t *testing.T) {
	files := generate(t, "job")
	if got := sortedPaths(files); !slices.Equal(got, []string{"modules/zhen/prometheus/rules/expectations.yml", "monitoring/prometheus/rules/expectations.yml"}) {
		t.Fatalf("files %v", got)
	}
	if got := signals(files["modules/zhen/prometheus/rules/expectations.yml"], alertJob); !slices.Equal(got, []string{"west/job/weekly-report"}) {
		t.Errorf("the module's file has %v", got)
	}
	r := findRule(t, all(files), "west/job/weekly-report", "late")
	if !strings.Contains(r.Expr, `zhen_scheduler_job_last_success_timestamp_seconds{schedule="weekly-report"}`) || !strings.Contains(r.Expr, "> 1209600") {
		t.Errorf("weekly-report: the job's own series, twice its period:\n%s", r.Expr)
	}
}

// What a person wrote goes into a template: it must come out as written.
func TestTextIsEscaped(t *testing.T) {
	for in, want := range map[string]string{
		`plain words`:          `plain words`,
		`{{ $labels.x }} gone`: `{{ "{{" }} $labels.x }} gone`,
		`a "quoted" \ path`:    `a "quoted" \ path`,
	} {
		if got := templateText(in); got != want {
			t.Errorf("templateText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := yamlString(`a "b" \c`); got != `"a \"b\" \\c"` {
		t.Errorf("yamlString: %s", got)
	}
	// Whatever the string, YAML reads back the same one: the line breaks it
	// knows beside the newline, controls, a byte order mark, a lone quote.
	for _, in := range []string{
		`a "b" \c: {{ x }}`, "line\u2028--- two", "para\u2029graph", "next\u0085line", "bell\a tab\t nl\n cr\r", "\ufeffbom", "é ü 日本", `'`, "null", "~", "", " lead and trail ", "#no comment", "- no list",
	} {
		var back string
		if err := yaml.Unmarshal([]byte("v: "+yamlString(in)), &struct{ V *string }{&back}); err != nil || back != in {
			t.Errorf("yamlString(%q) = %s reads back %q, %v", in, yamlString(in), back, err)
		}
		if strings.ContainsAny(yamlString(in), "\n\r\u0085\u2028\u2029") {
			t.Errorf("yamlString(%q) holds a line break: %s", in, yamlString(in))
		}
	}
}

// A rule file parses whatever stands in its rules: every label and annotation
// is quoted, and an expression that a block cannot hold is quoted too. The
// registry refuses such strings when it loads; this holds without it.
func TestAHostileRuleStillParses(t *testing.T) {
	in := []rule{{
		Group: "expectations-series", Alert: alertOver, Signal: "null/series/x", Kind: "null", Host: "null", Finding: "~", Urgency: "none",
		Expr: "sum(x{a=\"b\u2028--- c\"}) > 0\nor vector(0) > 1", For: "1m",
		Summary: "gone\u2028--- and more: [x] {y} #z", Description: "tab\there \u0085 and 'quotes' \"both\"", Runbook: "wiki/Expectations.md#series",
	}, {
		Group: "expectations-series", Alert: alertStale, Signal: "true/series/y", Kind: "series", Host: "true", Finding: "stale", Urgency: "none",
		Expr: "time() - max(y) > 5", For: "2m", Summary: "plain", Description: "plain", Runbook: "wiki/Expectations.md#series",
	}}
	text := render(in, "x.yaml")
	var doc ruleDoc
	if err := yaml.Unmarshal(text, &doc); err != nil {
		t.Fatalf("the file does not parse: %v\n%s", err, text)
	}
	if len(doc.Groups) != 1 || len(doc.Groups[0].Rules) != 2 {
		t.Fatalf("groups and rules read back: %+v", doc)
	}
	for i, r := range doc.Groups[0].Rules {
		if d := in[i].differs(r.rule(doc.Groups[0].Name)); d != "" {
			t.Errorf("rule %d: the %s read back is not what was written:\n%+v", i, d, r)
		}
	}
	if err := readsBack(text, in); err != nil {
		t.Errorf("readsBack on a file that reads back: %v", err)
	}
	if err := readsBack(append([]byte("groups: [\n"), text...), in); err == nil {
		t.Error("readsBack passes a file that does not parse")
	}
	if err := readsBack(bytes.Replace(text, []byte("for: 1m"), []byte("for: 9m"), 1), in); err == nil {
		t.Error("readsBack passes a file that says something else")
	}
}

// A rule on too much of a counter sees the counter's first count. increase()
// does not: a series born at 1 is no rise to it, and the mailer makes each
// counter at its first mail. The row says increase(); the rule reads the last
// value of the window less the last value of the window before, where a
// missing past is nothing and a restart is not a negative burst; or
// increase(), series by series, where a counter that began again hides a rise
// from that.
func TestOverSeesAFirstCount(t *testing.T) {
	r := findRule(t, all(generate(t, "series")), "west/series/mail-refused", "over")
	x := `unheaded_alert_mailer_messages_total{outcome="failed"}`
	// counted is what a rule reads for increase(series[window]).
	counted := func(x, w string) string {
		rise := "((last_over_time(" + x + "[" + w + "]) - last_over_time(" + x + "[" + w + "] offset " + w + ") >= 0) or last_over_time(" + x + "[" + w + "]))"
		return "((increase(" + x + "[" + w + "]) > " + rise + ") or " + rise + ")"
	}
	want := "sum(" + counted(x, "1h") + ") > 0"
	if r.Expr != want {
		t.Errorf("mail-refused:\n%s\nwant\n%s", r.Expr, want)
	}
	if !strings.Contains(r.Description, `sum(increase(`+x+`[1h])) > 0`) {
		t.Errorf("the description does not show the row's own words: %s", r.Description)
	}
	for in, want := range map[string]string{
		`rate(a_total{x="1"}[5m]) > 0.1`:                `rate(a_total{x="1"}[5m]) > 0.1`,
		`max(a_bytes{job="v"}) / 5 > 0.8`:               `max(a_bytes{job="v"}) / 5 > 0.8`,
		`sum(increase(a_total[15m])) > 0`:               "sum(" + counted("a_total", "15m") + ") > 0",
		`sum( increase( a_total{x="a[1]"} [ 5m ] ) )>1`: "sum( " + counted(`a_total{x="a[1]"}`, "5m") + " )>1",
	} {
		if got, err := firstCount(in); err != nil || got != want {
			t.Errorf("firstCount(%s) = %s, %v\nwant %s", in, got, err, want)
		}
	}
	for _, in := range []string{
		`sum(increase(a_total[15m] offset 1h)) > 0`, `increase(a_total[1h:5m]) > 0`, `sum(increase(rate(a_total[5m])[1h:])) > 0`, `increase(a_total[15m] @ 5) > 0`,
		`sum(increase(a_total[15m])) + increase(a_total[15m] offset 5m) > 0`,
	} {
		if got, err := firstCount(in); err == nil {
			t.Errorf("firstCount(%s) = %s: an increase() it cannot read is left blind to a first count", in, got)
		}
	}
	f := loadFixture(t, "series")
	for i, row := range f.Rows {
		if row.Signal == "west/series/mail-refused" {
			f.Rows[i].Over = `sum(increase(unheaded_alert_mailer_messages_total{outcome="failed"}[1h] offset 5m)) > 0`
		}
	}
	if _, errs := buildRules(f, fixtureTree(), defaultOptions()); len(errs) != 1 || !strings.Contains(errs[0].Error(), "west/series/mail-refused") || !strings.Contains(errs[0].Error(), "first count") {
		t.Errorf("an increase() with an offset, and: %v", errs)
	}
}

// A window Prometheus does not keep cannot be judged: the row is named.
func TestWindowOverTheRetentionIsRefused(t *testing.T) {
	f := loadFixture(t, "series")
	o := defaultOptions()
	o.Retention = 10 * 24 * 3600e9
	_, errs := buildRules(f, fixtureTree(), o)
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "west/series/board-change") || !strings.Contains(errs[0].Error(), "10d") {
		t.Errorf("14d against 10d of retention, and: %v", errs)
	}
}

// A rule on a series that nothing in the tree makes could never fire for the
// right reason: the generator names the series and the row.
func TestSeriesNobodyMakesIsRefused(t *testing.T) {
	f := loadFixture(t, "series")
	tr := fixtureTree()
	tr.Named = func(s string) bool { return s != "unheaded_host_boot_timestamp_seconds" }
	_, errs := buildRules(f, tr, defaultOptions())
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "unheaded_host_boot_timestamp_seconds") || !strings.Contains(errs[0].Error(), "west/series/boot") {
		t.Errorf("a series named nowhere, and: %v", errs)
	}
	// Vector's and the node exporter's are other people's: the list names them.
	tr.Named = func(string) bool { return false }
	tr.External = map[string]bool{}
	for _, r := range all(generate(t, "series")) {
		for _, s := range seriesIn(r.Expr) {
			tr.External[s] = true
		}
	}
	if _, errs := buildRules(f, tr, defaultOptions()); len(errs) > 0 {
		t.Errorf("every series on the list, and: %v", errs)
	}
	tr.External["nobody_reads_this_total"] = true
	if _, errs := buildRules(f, tr, defaultOptions()); len(errs) != 1 || !strings.Contains(errs[0].Error(), "nobody_reads_this_total") {
		t.Errorf("a name on the list that no rule reads, and: %v", errs)
	}
}

func TestSeriesIn(t *testing.T) {
	got := seriesIn(`time() - max(max_over_time(a_seconds{job="b_total",x="1"}[14d])) > 5 or absent(up{job="c"}) and on (job) sum by (job) (rate(d_total[5m] offset 1d)) unless e:f:g > bool 1e3`)
	if want := []string{"a_seconds", "d_total", "up"}; !slices.Equal(got, want) {
		t.Errorf("seriesIn = %v, want %v", got, want)
	}
}

// A workflow's runs carry its file's name, as the registry does
// (scripts/monitoring/ci-status-textfile.sh): the row's match is the label.
func TestWorkflowIsReadByItsFile(t *testing.T) {
	rules := all(generate(t, "workflow"))
	if r := findRule(t, rules, "west/workflow/nightly", "late"); !strings.Contains(r.Expr, `unheaded_ci_run_finished_timestamp_seconds{workflow="nightly.yml"}`) || !strings.Contains(r.Expr, "> 172800") {
		t.Errorf("nightly: its file, twice its period:\n%s", r.Expr)
	}
}

// Readiness: cases (a) and (b), each dashboard by its own target. A target
// that is down is the scrape's finding, not this one's.
func TestReadiness(t *testing.T) {
	rules := all(generate(t, "ready"))
	for host, inst := range map[string]string{"west": "[fd00::1]:20000", "east": "[fd00::2]:20000"} {
		n := findRule(t, rules, host+"/ready/dashboard-backend", "not-ready")
		if !strings.Contains(n.Expr, `unheaded_service_ready{job="dashboard-backend",service="dashboard-backend",instance="`+inst+`"}`) || !strings.Contains(n.Expr, "== 0") {
			t.Errorf("%s not-ready:\n%s", host, n.Expr)
		}
		if !strings.Contains(n.Summary, "dashboard-backend on "+host) {
			t.Errorf("%s: the summary names neither service nor host: %s", host, n.Summary)
		}
		g := findRule(t, rules, host+"/ready/dashboard-backend", "no-gauge")
		if !strings.Contains(g.Expr, `up{job="dashboard-backend",instance="`+inst+`"}`) || !strings.Contains(g.Expr, "== 1") || !strings.Contains(g.Expr, "unless") {
			t.Errorf("%s no-gauge:\n%s", host, g.Expr)
		}
		if !strings.Contains(g.Summary, "reports no readiness") {
			t.Errorf("%s: %s", host, g.Summary)
		}
	}
}

// "Not ready for 5m" needs a gauge that was there when the 5m began: the look
// back is the window less one evaluation, whatever the row's window is, and a
// window of one evaluation is its own look back.
func TestNotReadyLooksBackItsWholeWindow(t *testing.T) {
	for window, want := range map[expectations.Window]string{"5m": "[1m] offset 4m)", "2h": "[1m] offset 119m)", "1m": "[1m])"} {
		f := loadFixture(t, "ready")
		for i := range f.Rows {
			f.Rows[i].MaxSilence = window
		}
		out, errs := buildRules(f, fixtureTree(), defaultOptions())
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		e := findRule(t, all(out), "west/ready/dashboard-backend", "not-ready").Expr
		if g := `present_over_time(unheaded_service_ready{job="dashboard-backend",service="dashboard-backend",instance="[fd00::1]:20000"}`; !strings.Contains(e, "\nand "+g+want+"\n") {
			t.Errorf("a window of %s:\n%s\nwants and %s%s", window, e, g, want)
		}
	}
}

// A mark for one container is a pattern that names that container alone, and a
// row whose producer is a unit, or a container nobody expects, has no mark.
func TestAMarkNamesItsContainerAlone(t *testing.T) {
	e := (&builder{f: &expectations.File{}}).unlessPlanned("x", "west", "a.b+c")
	if want := `scope=~"all|a\\.b\\+c"`; !strings.Contains(e, want) {
		t.Errorf("%s\nwants %s", e, want)
	}
	rules := all(generate(t, "boot"))
	for signal, want := range map[string]string{
		"west/series/findings": `scope=~"all|unheaded-dashboard"`, "west/series/boot": "",
		"west/volume/log-lines": `scope=~"all|unheaded-vector"`, "pihole/log-source/any": `host="west",scope=~"all|unheaded-vector"`,
	} {
		e := findRule(t, rules, signal, "absent").Expr
		if want == "" && strings.Contains(e, seriesPlanned) {
			t.Errorf("%s is excused by a mark, and a unit makes it:\n%s", signal, e)
		}
		if !strings.Contains(e, want) {
			t.Errorf("%s:\n%s\nwants %s", signal, e, want)
		}
	}
	f := loadFixture(t, "boot")
	for i, r := range f.Rows {
		if r.Kind == expectations.KindContainer {
			f.Rows[i].Status = "waived: it does not run here"
		}
	}
	out, errs := buildRules(f, fixtureTree(), defaultOptions())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if e := findRule(t, all(out), "west/volume/log-lines", "absent").Expr; strings.Contains(e, seriesPlanned) {
		t.Errorf("a container nobody expects ties a mark to the row:\n%s", e)
	}
}

// What a rule takes for the longest mark is what the script refuses to go
// over: a longer limit there would write marks no rule honours. Both read one
// key, each with a reader of its own.
func TestTheLongestMarkIsTheScripts(t *testing.T) {
	script := filepath.Join("..", "..", "scripts", "monitoring", "planned-stop.sh")
	scriptMax := func(file string) (string, error) {
		cmd := exec.Command("bash", script, "--max")
		cmd.Env = append(os.Environ(), "PLANNED_STOP_MAX=", "PLANNED_STOP_REGISTRY="+file)
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	same := func(t *testing.T, file string, opt expectations.Options, wantOK bool) *expectations.File {
		t.Helper()
		f, goErr := expectations.Load(file, opt)
		got, shErr := scriptMax(file)
		if (goErr == nil) != wantOK || (shErr == nil) != wantOK {
			t.Fatalf("readable: want %v; the registry's reader says %v, the script %v", wantOK, goErr, shErr)
		}
		if !wantOK {
			return nil
		}
		d, err := expectations.ParseWindow(got)
		if err != nil || d != f.Defaults.LongestPlannedStop() {
			t.Fatalf("the rules honour %s, the script writes %q", f.Defaults.LongestPlannedStop(), got)
		}
		return f
	}

	base := readFixture(t, filepath.Join(fixtures, "scrape.registry.yaml"))
	sources := expectations.Options{LogSources: filepath.Join(fixtures, "none.sources.yaml")}
	for _, c := range []struct {
		line, want string // the key's line; the seconds in the rules, "" when refused
	}{
		{"", "2592000"},
		{"  planned_stop_max: 30d # as before\n", "2592000"},
		{"  planned_stop_max: 45d\n", "3888000"},
		{"  planned_stop_max: '012h'\n", "43200"},
		{"  planned_stop_max: 90d\n", "7776000"},
		{"  planned_stop_max: 91d\n", ""},
		{"  planned_stop_max: 129601m\n", ""},
		{"  planned_stop_max: 0d\n", ""},
		{"  planned_stop_max: 30\n", ""},
		{"  planned_stop_max: 0000030d\n", ""},
	} {
		t.Run(strings.TrimSpace(c.line), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "expectations.yaml")
			if err := os.WriteFile(file, []byte(strings.Replace(base, "defaults:\n", "defaults:\n"+c.line, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			f := same(t, file, sources, c.want != "")
			if f == nil {
				return
			}
			out, errs := buildRules(f, fixtureTree(), defaultOptions())
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			marks := 0
			for _, r := range all(out) {
				if strings.Contains(r.Expr, seriesPlanned) {
					marks++
					if !strings.Contains(r.Expr, "<= time() + "+c.want+") > time()") {
						t.Errorf("%s:\n%s\nwants a mark of %s s at most", r.Signal, r.Expr, c.want)
					}
				}
			}
			if marks == 0 {
				t.Error("no rule reads a mark")
			}
		})
	}
	t.Run("the repository's", func(t *testing.T) {
		root := filepath.Join("..", "..")
		same(t, filepath.Join(root, "config", "monitoring", "expectations.yaml"), expectations.Options{Root: root}, true)
	})
}

func rulesIn(t *testing.T, root string, args ...string) (int, string, string) {
	t.Helper()
	return call(append([]string{"rules", "--root", root}, args...)...)
}

// smallTree is a repository with a registry of one scrape row and what the
// generator reads beside it.
func smallTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range map[string]string{
		"config/monitoring/expectations.yaml":   readFixture(t, filepath.Join(fixtures, "scrape.registry.yaml")),
		"sources.yaml":                          readFixture(t, filepath.Join(fixtures, "none.sources.yaml")),
		"wiki/Expectations.md":                  "# Expectations\n\n### scrape\n\ntext\n",
		"monitoring/prometheus/prometheus.yml":  "scrape_configs:\n  - job_name: node_exporter\n  - job_name: syslog-relay\n  - job_name: victoria-federate\n",
		"config/victoria/scrape.yml":            "scrape_configs:\n  - job_name: node_exporter\n  - job_name: kanban-app\n",
		"monitoring/prometheus/rules/.keep":     "",
		"config/monitoring/external-series.txt": "process_start_time_seconds  # Prometheus, about itself\nunheaded_planned_stop_until_timestamp_seconds  # planned-stop.sh\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func readFixture(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// rules writes the file; --check is 0 on a current one and 1 on a stale one,
// naming the row; neither writes when the registry does not hold.
func TestRulesWritesAndChecks(t *testing.T) {
	root := smallTree(t)
	out := filepath.Join(root, "monitoring/prometheus/rules/expectations.yml")
	if code, _, errout := rulesIn(t, root, "--check"); code != 1 || !strings.Contains(errout, "expectations.yml") {
		t.Fatalf("--check with no file: exit %d, %s", code, errout)
	}
	if exists(out) {
		t.Fatal("--check wrote the file")
	}
	if code, stdout, errout := rulesIn(t, root); code != 0 || !strings.Contains(stdout, "6 rules") {
		t.Fatalf("rules: exit %d, %q, %s", code, stdout, errout)
	}
	text := readFixture(t, out)
	test := readFixture(t, filepath.Join(root, "monitoring/prometheus/rules/tests/expectations_test.yml"))
	if !strings.Contains(test, "  - ../expectations.yml\n") {
		t.Errorf("the test does not name its rule file:\n%s", test)
	}
	if !strings.HasPrefix(text, "# SPDX-License-Identifier: GPL-3.0-or-later\n# generated from config/monitoring/expectations.yaml; do not edit") {
		t.Errorf("the file's head:\n%s", text[:min(len(text), 200)])
	}
	// The tree says which job is federated: the board's.
	if !strings.Contains(text, `up{job="victoria-federate"}`) {
		t.Error("the board's job is VictoriaMetrics' alone in this tree, and its rule does not know")
	}
	if code, _, errout := rulesIn(t, root, "--check"); code != 0 {
		t.Fatalf("--check on what was just written: exit %d, %s", code, errout)
	}
	// A hand in the file, a rule gone, a window changed in the registry: each is 1 and named.
	for name, c := range map[string]struct {
		edit func() // changes the tree
		want string
	}{
		"an expression edited": {func() { replaceIn(t, out, "== 0", "== 2") }, "west/scrape/board"},
		"a rule deleted": {func() {
			i := strings.Index(text, "      - alert: ExpectedScrapeDown")
			j := i + 1 + strings.Index(text[i+1:], "      - alert:")
			writeFile(t, out, text[:i]+text[j:])
		}, "west/scrape/board"},
		"a comment added": {func() { writeFile(t, out, text+"# by hand\n") }, "expectations.yml"},
		"the row's window": {func() {
			replaceIn(t, filepath.Join(root, "config/monitoring/expectations.yaml"), "    max_silence: 10m", "    max_silence: 20m")
		}, "west/scrape/relay"},
		"urgency by hand":   {func() { replaceIn(t, out, `urgency: "none"`, `urgency: "ticket"`) }, "west/scrape/board"},
		"the file is empty": {func() { writeFile(t, out, "") }, "expectations.yml"},
		"the test edited": {func() {
			replaceIn(t, filepath.Join(root, "monitoring/prometheus/rules/tests/expectations_test.yml"), "exp_alerts: []", "exp_alerts:")
		}, "tests/expectations_test.yml"},
		"the test deleted": {func() {
			if err := os.Remove(filepath.Join(root, "monitoring/prometheus/rules/tests/expectations_test.yml")); err != nil {
				t.Fatal(err)
			}
		}, "tests/expectations_test.yml"},
	} {
		writeFile(t, out, text)
		writeFile(t, filepath.Join(root, "monitoring/prometheus/rules/tests/expectations_test.yml"), test)
		writeFile(t, filepath.Join(root, "config/monitoring/expectations.yaml"), readFixture(t, filepath.Join(fixtures, "scrape.registry.yaml")))
		c.edit()
		if code, _, errout := rulesIn(t, root, "--check"); code != 1 || !strings.Contains(errout, c.want) {
			t.Errorf("%s: exit %d, want 1 naming %s:\n%s", name, code, c.want, errout)
		}
	}
	// A registry that does not hold: 1, and the file is left as it is.
	writeFile(t, out, text)
	writeFile(t, filepath.Join(root, "config/monitoring/expectations.yaml"), "schema: x\n")
	if code, _, errout := rulesIn(t, root); code != 1 || !strings.Contains(errout, "schema") {
		t.Errorf("a bad registry: exit %d, %s", code, errout)
	}
	if readFixture(t, out) != text {
		t.Error("a bad registry changed the file")
	}
}

func writeFile(t *testing.T, p, text string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func replaceIn(t *testing.T, p, old, new string) {
	t.Helper()
	text := readFixture(t, p)
	if !strings.Contains(text, old) {
		t.Fatalf("%s has no %q", p, old)
	}
	writeFile(t, p, strings.Replace(text, old, new, 1))
}

// What the generator writes is read back before it reaches the disk: a file
// that says something else than its rules is an error and is not written,
// and --check does not pass it either. Nothing the registry holds can make
// the writer garble today, so the test puts a writer that does in its place.
func TestWhatIsWrittenIsReadBack(t *testing.T) {
	root := smallTree(t)
	out := filepath.Join(root, "monitoring/prometheus/rules/expectations.yml")
	t.Cleanup(func() { renderFile = render })
	renderFile = func(rules []rule, registry string) []byte {
		return bytes.Replace(render(rules, registry), []byte(`finding: "down"`), []byte(`finding: "up"`), 1)
	}
	for _, args := range [][]string{nil, {"--check"}} {
		code, _, errout := rulesIn(t, root, args...)
		if code != 1 || !strings.Contains(errout, "monitoring/prometheus/rules/expectations.yml: ") || !strings.Contains(errout, "west/scrape/") {
			t.Errorf("rules %v with a writer that garbles: exit %d, %s", args, code, errout)
		}
		if exists(out) {
			t.Fatalf("rules %v wrote a file that does not say what its rules say", args)
		}
	}
	renderFile = func(rules []rule, registry string) []byte {
		return append(render(rules, registry), "  - name: [\n"...)
	}
	if code, _, errout := rulesIn(t, root); code != 1 || !strings.Contains(errout, "does not parse") || exists(out) {
		t.Errorf("a writer whose file does not parse: exit %d, %s", code, errout)
	}
}

// A module's file that no row asks for any more is stale too: it would still
// be loaded.
func TestALeftoverFileIsStale(t *testing.T) {
	root := smallTree(t)
	if code, _, errout := rulesIn(t, root); code != 0 {
		t.Fatal(errout)
	}
	left := filepath.Join(root, "modules/zhen/prometheus/rules/expectations.yml")
	if err := os.MkdirAll(filepath.Dir(left), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, left, "groups: []\n")
	if code, _, errout := rulesIn(t, root, "--check"); code != 1 || !strings.Contains(errout, "modules/zhen") {
		t.Errorf("--check: exit %d, %s", code, errout)
	}
	if code, _, errout := rulesIn(t, root); code != 0 || exists(left) {
		t.Errorf("rules left the file: exit %d, %s", code, errout)
	}
}

// --exprs prints one line a rule, the signal and the expression, for the
// reading of what would fire today.
func TestExprs(t *testing.T) {
	root := smallTree(t)
	code, out, errout := rulesIn(t, root, "--exprs")
	if code != 0 {
		t.Fatal(errout)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 6 {
		t.Fatalf("%d lines, want 6:\n%s", len(lines), out)
	}
	for _, l := range lines {
		f := strings.Split(l, "\t")
		if len(f) != 2 || !expectations.ValidSignal(f[0]) || strings.TrimSpace(f[1]) != f[1] || f[1] == "" {
			t.Errorf("not signal<TAB>expression on one line: %q", l)
		}
	}
	if exists(filepath.Join(root, "monitoring/prometheus/rules/expectations.yml")) {
		t.Error("--exprs wrote the file")
	}
	// What it prints is what the rule file holds, rule for rule: the reading
	// of what would fire today hangs on it.
	if code, _, errout := rulesIn(t, root); code != 0 {
		t.Fatal(errout)
	}
	var doc ruleDoc
	if err := yaml.Unmarshal([]byte(readFixture(t, filepath.Join(root, "monitoring/prometheus/rules/expectations.yml"))), &doc); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, g := range doc.Groups {
		for _, r := range g.Rules {
			want = append(want, r.Labels["signal"]+"\t"+strings.Join(strings.Fields(r.Expr), " "))
		}
	}
	slices.Sort(want)
	slices.Sort(lines)
	if !slices.Equal(lines, want) {
		t.Errorf("--exprs prints\n%s\nand the file holds\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestRulesCommandLine(t *testing.T) {
	for _, c := range []struct {
		args   []string
		code   int
		errout string
	}{
		{[]string{"rules", "--help"}, 0, ""},
		{[]string{"rules", "extra"}, 2, "extra"},
		{[]string{"rules", "--chek"}, 2, "chek"},
		{[]string{"rules", "--retention", "soon"}, 2, "retention"},
		{[]string{"rules", "--check", "--exprs"}, 2, "one of"},
	} {
		if code, _, errout := call(c.args...); code != c.code || !strings.Contains(errout, c.errout) {
			t.Errorf("warden %v: exit %d, want %d: %s", c.args, code, c.code, errout)
		}
	}
}

// The repository's own rule files are what its registry gives today.
func TestTheRepositorysRulesAreCurrent(t *testing.T) {
	if code, _, errout := call("rules", "--root", repo, "--check"); code != 0 {
		t.Errorf("exit %d (go run ./cmd/warden rules, then scripts/gen-prom-keep-list.py):\n%s", code, errout)
	}
}

// The producer check reads the tree: a series named in a program's source or
// a script is made here, one that only a test or a rule names is not.
func TestNamedInTheTree(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"cmd/a/main.go":                         "package main\nconst n = \"made_here_total\"\n",
		"cmd/a/main_test.go":                    "package main\nconst t = \"only_in_a_test_total\"\n",
		"cmd/warden/rules.go":                   "package main\nconst s = \"only_in_the_generator_seconds\"\n",
		"scripts/b.sh":                          "echo \"from_a_script_seconds $(date +%s)\"\n",
		"scripts/test-b.sh":                     "grep only_a_test_script_seconds\n",
		"monitoring/prometheus/rules/x.yml":     "expr: only_in_a_rule_total > 0\n",
		"config/monitoring/expectations.yaml":   "match: only_in_the_registry\n",
		"modules/z/prometheus/rules/r.yml":      "expr: only_in_a_module_rule > 0\n",
		"cmd/a/testdata/f.txt":                  "only_in_testdata\n",
		"config/grafana/dash.json":              "only_on_a_dashboard\n",
		"deploy/systemd/u.service":              "ExecStart=/bin/sh -c 'echo from_a_unit_total 1'\n",
		"config/monitoring/external-series.txt": "# other people's\nnode_thing_seconds  # the node exporter\n",
		"monitoring/prometheus/prometheus.yml":  "scrape_configs:\n  - job_name: a\n",
		"config/victoria/scrape.yml":            "scrape_configs:\n  - job_name: a\n  - job_name: b\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		writeFile(t, p, text)
	}
	tr, err := readTree(root)
	if err != nil {
		t.Fatal(err)
	}
	for s, want := range map[string]bool{
		"made_here_total": true, "from_a_script_seconds": true, "from_a_unit_total": true,
		"only_in_a_test_total": false, "only_in_the_generator_seconds": false, "only_a_test_script_seconds": false, "only_in_a_rule_total": false,
		"only_in_the_registry": false, "only_in_a_module_rule": false, "only_in_testdata": false, "only_on_a_dashboard": false,
		"node_thing_seconds": false,
	} {
		if got := tr.Named(s); got != want {
			t.Errorf("Named(%s) = %v, want %v", s, got, want)
		}
	}
	if !tr.External["node_thing_seconds"] || len(tr.External) != 1 {
		t.Errorf("external: %v", tr.External)
	}
	if !tr.Federated["b"] || tr.Federated["a"] {
		t.Errorf("federated %v", tr.Federated)
	}
	// Without Prometheus' own scrape file nobody knows which job is federated.
	if err := os.Remove(filepath.Join(root, "monitoring/prometheus/prometheus.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := readTree(root); err == nil {
		t.Error("no prometheus.yml, and no error")
	}
}

// testOf renders the generated test of a fixture's platform rule file.
func testOf(t *testing.T, name string) string {
	t.Helper()
	b, errs := build(loadFixture(t, name), fixtureTree(), defaultOptions())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	text, err := renderTest(rulesFile, b.out[rulesFile], b.there[rulesFile], b.always[rulesFile], "x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// The test that goes with a rule file has two cases over every row: all
// there and nothing fires; nothing there and every twin fires, a rule on
// too much stays quiet, and a host that still ships is not called silent.
func TestGeneratedTest(t *testing.T) {
	cases := func(text string) (there, gone string) {
		parts := strings.Split(text, "\n  - interval: 1m\n")
		if len(parts) != 3 {
			t.Fatalf("%d cases, want 2:\n%s", len(parts)-1, text)
		}
		return parts[1], parts[2]
	}
	there, gone := cases(testOf(t, "scrape"))
	for _, s := range []string{`up{job=\"kanban-app\"}`, `up{job=\"node_exporter\",instance=\"[fd00::1]:9100\"}`, `up{job=\"syslog-relay\"}`, `up{job=\"victoria-federate\"}`} {
		if !strings.Contains(there, "series: \""+s+"\"") {
			t.Errorf("scrape, all there: no input %s in:\n%s", s, there)
		}
	}
	if !strings.Contains(there, "alertname: ExpectedScrapeDown\n        exp_alerts: []") {
		t.Errorf("scrape, all there: something is expected to fire:\n%s", there)
	}
	// The federation works whatever becomes of the rows: it is the one input.
	if strings.Count(gone, "- series:") != 1 || !strings.Contains(gone, `up{job=\"victoria-federate\"}`) {
		t.Errorf("scrape, nothing there: the inputs are not the federation alone:\n%s", gone)
	}
	for _, s := range []string{"west/scrape/board", "west/scrape/node", "west/scrape/relay"} {
		if !strings.Contains(gone, "signal: \""+s+"\"") {
			t.Errorf("scrape, nothing there: %s is not expected to fire", s)
		}
	}
	if strings.Contains(gone, `finding: "down"`) || !strings.Contains(gone, `instance: "[fd00::1]:9100"`) || !strings.Contains(gone, `job: "kanban-app"`) {
		t.Errorf("scrape, nothing there: only the twins, with the labels their selectors name:\n%s", gone)
	}

	there, gone = cases(testOf(t, "series"))
	if strings.Contains(there, "unheaded_alert_mailer_messages_total") || strings.Contains(gone, "west/series/mail-refused") {
		t.Errorf("series: a rule on too much has no input and is expected quiet:\n%s\n%s", there, gone)
	}
	if !strings.Contains(gone, "alertname: ExpectedSeriesOver\n        exp_alerts: []") || !strings.Contains(gone, `signal: "west/series/boot"`) || !strings.Contains(gone, `signal: "west/series/board-change"`) {
		t.Errorf("series, nothing there:\n%s", gone)
	}

	_, gone = cases(testOf(t, "log-source"))
	for _, s := range []string{`unheaded_log_lines_total{host=\"west\",unit=\"expectations-test\"}`, `unheaded_log_lines_total{host=\"pihole\",unit=\"expectations-test\"}`} {
		if !strings.Contains(gone, s) {
			t.Errorf("log sources, nothing there: the hosts still ship, and no input %s", s)
		}
	}
	for s, want := range map[string]bool{"west/log-source/app": true, "west/log-source/compose-web": true, "pihole/log-source/journal": true, "west/log-source/any": false, "pihole/log-source/any": false} {
		if strings.Contains(gone, "signal: \""+s+"\"") != want {
			t.Errorf("log sources, nothing there: %s expected to fire is not %v", s, want)
		}
	}
}

func TestSelects(t *testing.T) {
	for _, c := range []struct {
		selector, series string
		want             bool
	}{
		{`up{job="a"}`, `up{job="a",instance="[fd00::1]:9100"}`, true},
		{`up{job="a",instance="x"}`, `up{job="a"}`, false},
		{`up{job="a"}`, `up{job="b"}`, false},
		{`up`, `up{job="b"}`, true},
		{`up{job="a"}`, `down{job="a"}`, false},
		{`l{host="west"}`, `l{host="west",unit="expectations-test"}`, true},
		{`l{host="west",unit="app.service"}`, `l{host="west",unit="expectations-test"}`, false},
	} {
		if got := selects(c.selector, c.series); got != c.want {
			t.Errorf("selects(%s, %s) = %v", c.selector, c.series, got)
		}
	}
}

// A row whose selector is no plain series cannot be given a test: it is
// named, not skipped.
func TestRowWithoutATestIsRefused(t *testing.T) {
	f := loadFixture(t, "series")
	for i, r := range f.Rows {
		if r.Signal == "west/series/boot" {
			f.Rows[i].Match = `unheaded_host_boot_timestamp_seconds{host=~"west|east"}`
		}
	}
	if _, errs := buildRules(f, fixtureTree(), defaultOptions()); len(errs) != 1 || !strings.Contains(errs[0].Error(), "west/series/boot: its test cannot be written") {
		t.Errorf("a matcher that is no equality, and: %v", errs)
	}
}

// A row that is owed an alert this file cannot make is an error, never a
// shorter rule file: "an expectation nothing evaluates".
func TestOwedAndNotMadeIsRefused(t *testing.T) {
	f := loadFixture(t, "scrape")
	b := &builder{f: f, t: fixtureTree(), o: defaultOptions(), out: map[string][]rule{}, there: map[string][]ruleSample{}, always: map[string][]ruleSample{}}
	r, _ := f.Row("west/scrape/node")
	b.owed(r, alertScrape)
	if len(b.errs) != 0 || countRules(b.out) != 2 {
		t.Fatalf("a scrape row: %d rules, %v", countRules(b.out), b.errs)
	}
	b.owed(r, "ExpectedSomethingNew")
	if len(b.errs) != 1 || !strings.Contains(b.errs[0].Error(), "west/scrape/node: the registry owes it the alert ExpectedSomethingNew and no rule was made") {
		t.Errorf("an alert nobody makes, and: %v", b.errs)
	}
}

// A rule on too much holds for its max_silence in for:, which Prometheus
// forgets when its host is off for the night: over an hour is refused.
func TestOverHeldTooLongIsRefused(t *testing.T) {
	f := loadFixture(t, "series")
	for i, r := range f.Rows {
		if r.Signal == "west/series/mail-refused" {
			f.Rows[i].MaxSilence = "2h"
		}
	}
	if _, errs := buildRules(f, fixtureTree(), defaultOptions()); len(errs) != 1 || !strings.Contains(errs[0].Error(), "west/series/mail-refused: form over holds for its max_silence, and 2h is more than 1h") {
		t.Errorf("held for 2h, and: %v", errs)
	}
}

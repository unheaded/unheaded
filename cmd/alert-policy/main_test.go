// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The repo's generated files match its policy, and every hand-written rule
// is urgency none. CI runs the same check (security.yml, prometheus-rules).
func TestRepoIsCurrent(t *testing.T) {
	if errs := run(filepath.Join("..", ".."), true); len(errs) > 0 {
		t.Fatal(errs)
	}
}

// tree copies the policy and rules into a temp repo for the edit cases.
func tree(t *testing.T, policyEdit func(string) string, extraRule string) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"observability/alerting", rulesDir, "monitoring/alertmanager"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p, err := os.ReadFile(filepath.Join("..", "..", policyPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, policyPath), []byte(policyEdit(string(p))), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{registryPath, "config/logging/sources.yaml"} {
		b, err := os.ReadFile(filepath.Join("..", "..", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if extraRule != "" {
		if err := os.WriteFile(filepath.Join(root, rulesDir, "extra.yml"), []byte(extraRule), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func same(s string) string { return s }

// copyHandRules copies the repo's hand-written rules, the platform's and every
// module's (ADR-149), into root at the same relative paths.
func copyHandRules(t *testing.T, root string) {
	t.Helper()
	repo := filepath.Join("..", "..")
	for _, m := range handRuleFiles(repo) {
		rel, err := filepath.Rel(repo, m)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(m) // #nosec G304 -- repo file
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// promoteRE finds the promote: key, empty ("promote: []") or a list.
var promoteRE = regexp.MustCompile(`(?m)^promote:( \[\])?$`)

// addPromotion returns an edit that puts one entry first in promote:,
// whatever the live policy already promotes.
// immediateRE is the policy's mailer.immediate line, whatever it lists.
var immediateRE = regexp.MustCompile(`(?m)^  immediate: \[.*\]$`)

func addPromotion(t *testing.T, entry string) func(string) string {
	return func(s string) string {
		if !promoteRE.MatchString(s) {
			t.Fatalf("no promote: line in policy")
		}
		return promoteRE.ReplaceAllLiteralString(s, "promote:\n"+entry)
	}
}

func markRule(expr string) string {
	return "groups:\n  - name: x\n    rules:\n      - alert: Stopped\n        expr: '" + expr + "'\n        labels:\n          urgency: none\n"
}

// The bound of a mark is the registry's planned_stop_max, for the SLOs and for
// the hand-written rules alike.
func TestPlannedStopMaxIsTheRegistrys(t *testing.T) {
	root := tree(t, same, "")
	copyHandRules(t, root)
	reg := filepath.Join(root, registryPath)
	b, err := os.ReadFile(reg)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Count(s, "planned_stop_max: 30d") != 1 {
		t.Fatal("no planned_stop_max: 30d in the registry")
	}
	if err := os.WriteFile(reg, []byte(strings.Replace(s, "planned_stop_max: 30d", "planned_stop_max: 7d", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if errs := run(root, false); len(errs) == 0 || !strings.Contains(errs[0].Error(), "<= time() + 604800") {
		t.Fatalf("hand-written rules with the old bound: %v", errs)
	}
	for _, f := range handRuleFiles(root) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(strings.ReplaceAll(string(b), "time() + 2592000", "time() + 604800")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if errs := run(root, false); len(errs) > 0 {
		t.Fatal(errs)
	}
	slo, err := os.ReadFile(filepath.Join(root, sloRules))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(slo), "<= time() + 604800) > bool time()") || strings.Contains(string(slo), "2592000") {
		t.Error("slo.yml does not follow the registry")
	}
}

func TestRefusals(t *testing.T) {
	replace := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				t.Fatalf("anchor %q not in policy", old)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	cases := []struct {
		name  string
		edit  func(string) string
		rule  string
		wants string
	}{
		{"hand rule that pages", same, "groups:\n  - name: x\n    rules:\n      - alert: Loud\n        expr: vector(1)\n        labels:\n          urgency: page\n", "hand-written rules are urgency \"none\""},
		{"hand rule under a mark of any length", same, markRule(`x == 0 unless (unheaded_planned_stop_until_timestamp_seconds{scope="all"} > time())`), "with no <= time() + 2592000 after it"},
		{"hand rule with a bound of its own", same, markRule(`x == 0 unless (unheaded_planned_stop_until_timestamp_seconds <= time() + 25920000 > time())`), "with no <= time() + 2592000 after it"},
		{"hand rule with one bound of two", same, markRule(`x unless (unheaded_planned_stop_until_timestamp_seconds <= time() + 2592000 > time()) unless (unheaded_planned_stop_until_timestamp_seconds > time())`), "reads unheaded_planned_stop_until_timestamp_seconds 1 time(s)"},
		{"hand rule without urgency", same, "groups:\n  - name: x\n    rules:\n      - alert: Unlabelled\n        expr: vector(1)\n", "Unlabelled has urgency \"\""},
		{"objective the fast tier can never reach", replace("objective: 99.5", "objective: 90"), "", "want 95 <= objective < 100"},
		{"objective finer than the Well stores", replace("objective: 99.5", "objective: 99.555"), "", "at most two decimals"},
		{"cap of zero", replace("max_per_day: 6", "max_per_day: 0"), "", "max_per_day 0"},
		{"cap too big to mean anything", replace("max_per_day: 6", "max_per_day: 500"), "", "max_per_day 500"},
		{"hourly cap of zero", replace("max_per_hour: 3", "max_per_hour: 0"), "", "max_per_hour 0"},
		{"hourly cap above the daily one", replace("max_per_hour: 3", "max_per_hour: 7"), "", "max_per_hour 7"},
		// The live mode changes (dry-run → send on 2026-10-27), so anchor on the
		// mailer's mode line whatever it holds, not on one literal value.
		{"unknown mode", func(s string) string {
			re := regexp.MustCompile(`(?m)^  mode: (dry-run|send)$`)
			if !re.MatchString(s) {
				t.Fatalf("no mailer mode line in policy")
			}
			return re.ReplaceAllString(s, "  mode: yolo")
		}, "", `mailer.mode "yolo"`},
		{"template in text", replace("description: The message bus answers on west", "description: hi {{ $labels }}"), "", "may not contain {{"},
		{"duplicate slo", replace("  - name: dashboard\n", "  - name: wotan\n"), "", "duplicate name"},
		{"promotion of an alert that does not exist", addPromotion(t, "  - alert: Nope\n    urgency: ticket\n    reason: test"), "", "Nope is not an alert"},
		{"promotion without a reason", addPromotion(t, "  - alert: HostDiskFull\n    urgency: ticket\n    reason: \"\""), "", "a reason is required"},
		{"unknown policy key", replace("window: 28d", "window: 28d\nwindw: 7d"), "", "field windw not found"},
		{"slo runbook outside runbooks/", replace("  - name: dashboard\n", "  - name: dashboard\n    runbook: ../etc/passwd\n"), "", "runbook \"../etc/passwd\": want runbooks/<area>/<name>.yaml"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := tree(t, c.edit, c.rule)
			// Hand rules from the repo, so promote: can name real alerts.
			copyHandRules(t, root)
			errs := run(root, false)
			var all []string
			for _, e := range errs {
				all = append(all, e.Error())
			}
			if !strings.Contains(strings.Join(all, "\n"), c.wants) {
				t.Fatalf("want an error containing %q, got %v", c.wants, all)
			}
		})
	}
}

// mailer.delivery and mailer.immediate (Stevie, 2026-11-17): the generator
// knows both keys, and refuses an immediate alert that could never reach the
// mailer's page hook.
func TestValidateDelivery(t *testing.T) {
	replace := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				t.Fatalf("anchor %q not in policy", old)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	immediate := func(name string) func(string) string {
		return func(s string) string {
			if !immediateRE.MatchString(s) {
				t.Fatal("no immediate: line in policy")
			}
			return immediateRE.ReplaceAllLiteralString(s, "  immediate: ["+name+"]")
		}
	}
	for _, c := range []struct {
		name  string
		edit  func(string) string
		wants string
	}{
		{"the repo's own", same, ""},
		{"immediate", replace("  delivery: digest", "  delivery: immediate"), ""},
		{"unknown delivery", replace("  delivery: digest", "  delivery: weekly"), `mailer.delivery "weekly"`},
		{"a promoted page", immediate("ContainerStopped"), ""},
		{"a ticket cannot be immediate", immediate("HostSwapping"), "mailer.immediate: HostSwapping is not promoted with urgency page"},
		{"an alert nobody promoted", immediate("Nope"), "mailer.immediate: Nope is not promoted with urgency page"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := tree(t, c.edit, "")
			copyHandRules(t, root)
			var all []string
			for _, e := range run(root, false) {
				all = append(all, e.Error())
			}
			got := strings.Join(all, "\n")
			if c.wants == "" && got != "" {
				t.Fatalf("want no error, got %s", got)
			}
			if !strings.Contains(got, c.wants) {
				t.Fatalf("want an error containing %q, got %q", c.wants, got)
			}
		})
	}
}

// mailer.run_days (ADR-147 decision 2): the generator knows the block and
// refuses what the mailer refuses.
func TestValidateRunDays(t *testing.T) {
	block := func(day, hour int, date string) func(string) string {
		return func(s string) string {
			re := regexp.MustCompile(`(?m)^  timezone: .*$`)
			if !re.MatchString(s) {
				t.Fatalf("no mailer timezone line in policy")
			}
			s = regexp.MustCompile(`(?m)^  run_days:\n(    .*\n)+`).ReplaceAllString(s, "")
			return re.ReplaceAllStringFunc(s, func(l string) string {
				return l + "\n  run_days:\n    max_per_day: " + strconv.Itoa(day) + "\n    max_per_hour: " + strconv.Itoa(hour) + "\n    dates: [\"" + date + "\"]"
			})
		}
	}
	for _, c := range []struct {
		name  string
		edit  func(string) string
		wants string
	}{
		{"valid", block(24, 6, "2026-12-01"), ""},
		{"bad date", block(24, 6, "2026-13-01"), "mailer.run_days.dates"},
		{"below normal", block(3, 3, "2026-12-01"), "at least mailer.max_per_day"},
		{"over 50", block(51, 6, "2026-12-01"), "1..50"},
		{"hour over day", block(24, 30, "2026-12-01"), "1..run_days.max_per_day"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := tree(t, c.edit, "")
			copyHandRules(t, root) // platform and module rules (ADR-149)
			var all []string
			for _, e := range run(root, false) {
				all = append(all, e.Error())
			}
			got := strings.Join(all, "\n")
			if c.wants == "" && got != "" {
				t.Fatalf("want no error, got %s", got)
			}
			if !strings.Contains(got, c.wants) {
				t.Fatalf("want an error containing %q, got %q", c.wants, got)
			}
		})
	}
}

// renderedRules renders slo.yml from the repo's policy with edit applied.
func renderedRules(t *testing.T, edit func(*Policy)) []rule {
	t.Helper()
	p, err := loadPolicy(filepath.Join("..", "..", policyPath))
	if err != nil {
		t.Fatal(err)
	}
	edit(p)
	out, err := renderRules(p, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var rf ruleFile
	if err := yaml.Unmarshal(out, &rf); err != nil {
		t.Fatal(err)
	}
	return rf.Groups[0].Rules
}

// ADR-147 decision 4: a minute under a planned-stop mark for the SLO, or
// for all, counts as good.
func TestGoodHonoursPlannedStop(t *testing.T) {
	want := `clamp_max(((avg(up{job="wotan"})) or on() vector(0)) + ((max(unheaded_planned_stop_until_timestamp_seconds{host=~"west",scope=~"all|wotan"} <= time() + 2592000) > bool time()) or on() vector(0)) + (count_over_time(slo:evaluated[15m]) < bool 13), 1)`
	for _, r := range renderedRules(t, func(*Policy) {}) {
		if r.Record == "slo:good" && r.Labels["slo"] == "wotan" {
			if r.Expr != want {
				t.Fatalf("slo:good for wotan:\n got %s\nwant %s", r.Expr, want)
			}
			return
		}
	}
	t.Fatal("no slo:good for wotan")
}

// A planned stop of one host must not excuse the other's part of an SLO, and
// every mark an SLO reads names its host.
func TestPlannedStopExcusesItsOwnHost(t *testing.T) {
	mark := func(host, slo string) string {
		return `((max(unheaded_planned_stop_until_timestamp_seconds{host=~"` + host + `",scope=~"all|` + slo + `"} <= time() + 2592000) > bool time()) or on() vector(0))`
	}
	want := map[string][]string{
		"dashboard":    {`::1]:20000"}) or on() vector(0)) + ` + mark("west", "dashboard") + ", 1)", `::2]:20000"}) or on() vector(0)) + ` + mark("east", "dashboard") + ", 1)"},
		"kev-feed":     {mark("west", "kev-feed") + " * " + mark("east", "kev-feed")},
		"well-backups": {"< bool 26 * 3600) + " + mark("east", "well-backups") + ", 1)", " + " + mark("west", "well-backups")},
		"overlay":      {" + " + mark("west|east", "overlay")},
	}
	reads := map[string]int{"dashboard": 2, "kev-feed": 2, "well-backups": 2}
	seen := 0
	for _, r := range renderedRules(t, func(*Policy) {}) {
		if r.Record != "slo:good" {
			continue
		}
		slo := r.Labels["slo"]
		seen++
		if n := strings.Count(r.Expr, plannedSeries); n != cmp.Or(reads[slo], 1) || n != strings.Count(r.Expr, plannedSeries+`{host=~"`) {
			t.Errorf("%s reads %d marks, or one with no host: %s", slo, n, r.Expr)
		}
		if strings.Contains(r.Expr, "$") {
			t.Errorf("%s: a $ is left: %s", slo, r.Expr)
		}
		if _, ok := want[slo]; !ok {
			want[slo] = []string{" + " + mark("west", slo)}
		}
		for _, w := range want[slo] {
			if !strings.Contains(r.Expr, w) {
				t.Errorf("%s:\n got %s\nwant %s", slo, r.Expr, w)
			}
		}
	}
	if seen != len(want) {
		t.Errorf("%d SLOs, want %d", seen, len(want))
	}
}

func TestSLOHostsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ old, new, want string }{
		"none":            {"    hosts: [west]\n    good: avg(up{job=\"wotan\"})", "    good: avg(up{job=\"wotan\"})", `"wotan": hosts: name the hosts`},
		"unknown":         {"    hosts: [west, east]", "    hosts: [west, eest]", `slo overlay: host "eest" is not in`},
		"unknown in good": {"$planned_west * $planned_east", "$planned_west * $planned_eest", `slo kev-feed: host "eest" is not in`},
		"another macro":   {"$planned_west * $planned_east", "$planned_west * $planed_east", `"kev-feed": good: $ stands only`},
	} {
		t.Run(name, func(t *testing.T) {
			root := tree(t, func(s string) string {
				if strings.Count(s, tc.old) != 1 {
					t.Fatalf("%q is not in the policy once", tc.old)
				}
				return strings.Replace(s, tc.old, tc.new, 1)
			}, "")
			copyHandRules(t, root)
			errs := run(root, false)
			if len(errs) == 0 || !strings.Contains(errors.Join(errs...).Error(), tc.want) {
				t.Errorf("got %v, want %q", errs, tc.want)
			}
		})
	}
}

// A start of the stack counts as good for start_grace. The rule that counts
// the evaluations is the group's first, or the first minute is judged without
// it; with no start_grace there is neither the rule nor the term.
func TestStartGrace(t *testing.T) {
	rules := renderedRules(t, func(*Policy) {})
	if rules[0].Record != startRecord || rules[0].Expr != "vector(1)" {
		t.Errorf("the group's first rule is %+v, want %s", rules[0], startRecord)
	}
	n := 0
	for _, r := range rules {
		if r.Record != "slo:good" {
			continue
		}
		if n++; strings.Count(r.Expr, "count_over_time("+startRecord+"[15m]) < bool 13") != 1 {
			t.Errorf("slo:good of %s has no grace: %s", r.Labels["slo"], r.Expr)
		}
	}
	if n == 0 {
		t.Error("no slo:good")
	}
	for _, r := range renderedRules(t, func(p *Policy) { p.StartGrace = "" }) {
		if r.Record == startRecord || strings.Contains(r.Expr, startRecord) {
			t.Errorf("no start_grace and %+v", r)
		}
	}
	for v, ok := range map[string]bool{"": true, "5m": true, "60m": true, "4m": false, "61m": false, "1h": false, "15": false, "soon": false} {
		p, err := loadPolicy(filepath.Join("..", "..", policyPath))
		if err != nil {
			t.Fatal(err)
		}
		if p.StartGrace == "" {
			t.Fatal("the repository's policy has no start_grace")
		}
		p.StartGrace = v
		hit := false
		for _, e := range p.validate() {
			hit = hit || strings.Contains(e.Error(), "start_grace")
		}
		if hit == ok {
			t.Errorf("start_grace %q: refused=%v, want %v", v, hit, !ok)
		}
	}
}

func countFor(rules []rule, slo string) (records map[string]int, burns int) {
	records = map[string]int{}
	for _, r := range rules {
		if r.Labels["slo"] != slo {
			continue
		}
		if r.Record != "" {
			records[r.Record]++
		}
		if r.Alert == "ErrorBudgetBurn" {
			burns++
		}
	}
	return records, burns
}

// notify: false records the SLO and notifies nobody (ADR-147 decision 4:
// ci-develop leaves the alert set).
func TestNotifyFalse(t *testing.T) {
	no := false
	rules := renderedRules(t, func(p *Policy) { p.SLOs[0].Notify = &no })
	p, _ := loadPolicy(filepath.Join("..", "..", policyPath))
	rec, burns := countFor(rules, p.SLOs[0].Name)
	if burns != 0 {
		t.Fatalf("%d ErrorBudgetBurn rules for an SLO with notify: false", burns)
	}
	for _, name := range []string{"slo:good", "slo:objective", "slo:error_budget_remaining"} {
		if rec[name] != 1 {
			t.Fatalf("notify: false: %s rendered %d times, want 1", name, rec[name])
		}
	}
}

func TestNotifyDefaultTrue(t *testing.T) {
	rules := renderedRules(t, func(p *Policy) { p.SLOs[0].Notify = nil })
	p, _ := loadPolicy(filepath.Join("..", "..", policyPath))
	if _, burns := countFor(rules, p.SLOs[0].Name); burns != len(tiers) {
		t.Fatalf("no notify field: %d tiers rendered, want %d", burns, len(tiers))
	}
}

// renderAM renders alertmanager.yml from the repo's policy with edit applied.
func renderAM(t *testing.T, edit func(*Policy)) amFile {
	t.Helper()
	p, err := loadPolicy(filepath.Join("..", "..", policyPath))
	if err != nil {
		t.Fatal(err)
	}
	edit(p)
	out, err := renderAlertmanager(p)
	if err != nil {
		t.Fatal(err)
	}
	var f amFile
	if err := yaml.Unmarshal(out, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func withPipeline(v string) func(*Policy) { return func(p *Policy) { p.Pipeline.SilentAfter = v } }

// The pipeline receipt (ADR-116 R4): AlertPipelineHeartbeat goes to the
// mailer before any other route can catch it.
func TestPipelineRouteFirst(t *testing.T) {
	f := renderAM(t, withPipeline("20m"))
	r := f.Route.Routes[0]
	if r.Receiver != "pipeline" || len(r.Matchers) != 1 || r.Matchers[0] != `alertname="AlertPipelineHeartbeat"` {
		t.Fatalf("route 0: %+v", r)
	}
	if r.GroupWait != "30s" || r.GroupInterval != "1m" || r.RepeatInterval != "5m" {
		t.Fatalf("route 0 timing %s/%s/%s, want 30s/1m/5m", r.GroupWait, r.GroupInterval, r.RepeatInterval)
	}
}

func TestPipelineReceiverURL(t *testing.T) {
	f := renderAM(t, withPipeline("20m"))
	for _, rc := range f.Receivers {
		if rc.Name == "pipeline" {
			if len(rc.WebhookConfigs) != 1 || rc.WebhookConfigs[0].URL != "http://alert-mailer:19130/v1/alerts/pipeline" || rc.WebhookConfigs[0].SendResolved {
				t.Fatalf("pipeline receiver: %+v", rc.WebhookConfigs)
			}
			return
		}
	}
	t.Fatal("no pipeline receiver")
}

func TestPipelineAbsentNoRoute(t *testing.T) {
	f := renderAM(t, withPipeline(""))
	for _, r := range f.Route.Routes {
		if r.Receiver == "pipeline" {
			t.Fatal("pipeline route without pipeline.silent_after")
		}
	}
	for _, rc := range f.Receivers {
		if rc.Name == "pipeline" {
			t.Fatal("pipeline receiver without pipeline.silent_after")
		}
	}
}

func TestValidatePipeline(t *testing.T) {
	for v, ok := range map[string]bool{"": true, "20m": true, "10m": true, "5m": false, "soon": false} {
		p, err := loadPolicy(filepath.Join("..", "..", policyPath))
		if err != nil {
			t.Fatal(err)
		}
		p.Pipeline.SilentAfter = v
		var hit bool
		for _, e := range p.validate() {
			hit = hit || strings.Contains(e.Error(), "pipeline.silent_after")
		}
		if hit == ok {
			t.Errorf("silent_after %q: refused=%v, want %v", v, hit, !ok)
		}
	}
}

// boot.state_max_age (the mailer's boot line, decision pack 2026-11-18 row
// 22): absent is the mailer's default, under 1m is refused. The mailer alone
// reads it; the repository's policy carries it.
func TestValidateBoot(t *testing.T) {
	for v, ok := range map[string]bool{"": true, "5m": true, "1m": true, "30s": false, "soon": false} {
		p, err := loadPolicy(filepath.Join("..", "..", policyPath))
		if err != nil {
			t.Fatal(err)
		}
		if p.Boot.StateMaxAge == "" {
			t.Fatal("the repository's policy has no boot.state_max_age")
		}
		p.Boot.StateMaxAge = v
		var hit bool
		for _, e := range p.validate() {
			hit = hit || strings.Contains(e.Error(), "boot.state_max_age")
		}
		if hit == ok {
			t.Errorf("state_max_age %q: refused=%v, want %v", v, hit, !ok)
		}
	}
}

// beat.silent_after and mailer.standby_delay (S-MONITOR-MONITORS Step 123):
// absent is the mailer's default; a window of nothing, or one outside its
// bounds, is refused. The mailer alone reads them; the repository's policy
// carries them, with beat.immediate.
func TestValidateBeat(t *testing.T) {
	load := func() *Policy {
		p, err := loadPolicy(filepath.Join("..", "..", policyPath))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := load(); p.Beat.SilentAfter == "" || p.Beat.PlannedMax == "" || p.Mailer.StandbyDelay == "" || p.Mailer.ImmediatePastCap == nil {
		t.Fatal("the repository's policy has no beat.silent_after, beat.planned_max, mailer.standby_delay or mailer.immediate_past_cap")
	}
	for n, ok := range map[whole]bool{0: true, 4: true, 10: true, -1: false, 11: false} {
		p := load()
		p.Mailer.ImmediatePastCap = &n
		var hit bool
		for _, e := range p.validate() {
			hit = hit || strings.Contains(e.Error(), "mailer.immediate_past_cap")
		}
		if hit == ok {
			t.Errorf("mailer.immediate_past_cap %d: refused=%v, want %v", n, hit, !ok)
		}
	}
	for key, cases := range map[string]map[string]bool{
		"beat.silent_after":    {"": true, "10m": true, "2m": true, "1d": true, "0s": false, "0": false, "90s": false, "2d": false, "soon": false},
		"beat.planned_max":     {"": true, "24h": true, "1h": true, "7d": true, "0s": false, "59m": false, "8d": false, "soon": false},
		"mailer.standby_delay": {"": true, "30m": true, "10m": true, "6h": true, "0s": false, "5m": false, "7h": false, "soon": false},
	} {
		for v, ok := range cases {
			p := load()
			switch key {
			case "beat.silent_after":
				p.Beat.SilentAfter = v
			case "beat.planned_max":
				p.Beat.PlannedMax = v
			default:
				p.Mailer.StandbyDelay = v
			}
			var hit bool
			for _, e := range p.validate() {
				hit = hit || strings.Contains(e.Error(), key)
			}
			if hit == ok {
				t.Errorf("%s %q: refused=%v, want %v", key, v, hit, !ok)
			}
		}
	}
	// A host that said goodbye must not read as in order for longer than it is
	// held away: planned_max is not under silent_after, defaults counted in.
	for _, tc := range []struct {
		silent, planned string
		ok              bool
	}{{"12h", "1h", false}, {"1d", "", true}, {"12h", "12h", true}, {"", "1h", true}} {
		p := load()
		p.Beat.SilentAfter, p.Beat.PlannedMax = tc.silent, tc.planned
		var hit bool
		for _, e := range p.validate() {
			hit = hit || strings.Contains(e.Error(), "is under beat.silent_after")
		}
		if hit == tc.ok {
			t.Errorf("silent_after %q, planned_max %q: refused=%v, want %v", tc.silent, tc.planned, hit, !tc.ok)
		}
	}
	// A key under beat: that is none is refused when the file is read.
	raw, err := os.ReadFile(filepath.Join("..", "..", policyPath))
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(bad, []byte(strings.Replace(string(raw), "\nbeat:\n", "\nbeat:\n  silent_afterr: 10m\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPolicy(bad); err == nil {
		t.Error("a key under beat: that nobody reads was taken")
	}
	half := strings.Replace(string(raw), "immediate_past_cap: 4", "immediate_past_cap: 2.5", 1)
	if err := os.WriteFile(bad, []byte(half), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPolicy(bad); half == string(raw) || err == nil {
		t.Error("immediate_past_cap: 2.5 was taken")
	}
}

// planned_stop.probe_max (alert-route under a planned-stop mark, Stevie
// 2026-11-22): absent means no mark counts; <n>m or <n>h, 1m to 24h. Only
// compliance-evidence reads it; the repository's policy carries it.
func TestValidatePlannedStop(t *testing.T) {
	for v, ok := range map[string]bool{"": true, "2h": true, "1m": true, "24h": true, "25h": false, "30s": false, "1d": false, "soon": false} {
		p, err := loadPolicy(filepath.Join("..", "..", policyPath))
		if err != nil {
			t.Fatal(err)
		}
		if p.PlannedStop.ProbeMax == "" {
			t.Fatal("the repository's policy has no planned_stop.probe_max")
		}
		p.PlannedStop.ProbeMax = v
		var hit bool
		for _, e := range p.validate() {
			hit = hit || strings.Contains(e.Error(), "planned_stop.probe_max")
		}
		if hit == ok {
			t.Errorf("probe_max %q: refused=%v, want %v", v, hit, !ok)
		}
	}
}

// A promotion routes exactly that alert, ahead of the urgency routes.
func TestPromotionRoutesOneAlert(t *testing.T) {
	root := tree(t, addPromotion(t, "  - alert: HostDiskFull\n    urgency: ticket\n    reason: test"), "")
	copyHandRules(t, root)
	if errs := run(root, false); len(errs) > 0 {
		t.Fatal(errs)
	}
	am, _ := os.ReadFile(filepath.Join(root, amConfig))
	s := string(am)
	promo := strings.Index(s, `alertname="HostDiskFull"`)
	page := strings.Index(s, `- urgency="page"`)
	if promo < 0 || page < 0 || promo > page {
		t.Fatalf("promotion route missing or after the urgency routes:\n%s", s)
	}
}

// mailer.immediate (ADR-153 R5): the named pages share one route of their
// own, first, so a burst is one mail and the page route's wait does not hold
// it back. Nothing changes while the list is empty.
func TestImmediateRoute(t *testing.T) {
	edit := func(s string) string {
		return immediateRE.ReplaceAllLiteralString(s, "  immediate: [HostDiskFull, ContainerStopped]\n  immediate_group_wait: 5s")
	}
	root := tree(t, edit, "")
	copyHandRules(t, root)
	if errs := run(root, false); len(errs) > 0 {
		t.Fatal(errs)
	}
	am, _ := os.ReadFile(filepath.Join(root, amConfig))
	var f amFile
	if err := yaml.Unmarshal(am, &f); err != nil {
		t.Fatal(err)
	}
	var im *amRoute
	at := -1
	for i, r := range f.Route.Routes {
		for _, m := range r.Matchers {
			if m == `alertname=~"ContainerStopped|HostDiskFull"` {
				im, at = &f.Route.Routes[i], i
			}
			if m == `alertname="HostDiskFull"` || m == `alertname="ContainerStopped"` {
				t.Errorf("an immediate alert kept a route of its own: %v", r)
			}
		}
	}
	if im == nil || at > 1 || im.Receiver != "page" || im.GroupWait != "5s" || im.GroupInterval != "1m" || im.Continue {
		t.Fatalf("immediate route at %d: %+v\n%s", at, im, am)
	}
	// A bad wait is refused.
	for _, w := range []string{"soon", "0s", "1h"} {
		root := tree(t, func(s string) string {
			return immediateRE.ReplaceAllLiteralString(s, "  immediate: [ContainerStopped]\n  immediate_group_wait: "+w)
		}, "")
		copyHandRules(t, root)
		if errs := run(root, false); len(errs) == 0 {
			t.Errorf("immediate_group_wait %s: accepted", w)
		}
	}
}

// immediateKeyRE matches the policy's own immediate_key_* lines.
var immediateKeyRE = regexp.MustCompile(`(?m)^  immediate_key_(labels|window):.*\n`)

// mailer.immediate_key_labels and immediate_key_window (ADR-154 D8, KA-10):
// good values pass; a bad label name, alertname itself, or a window out of
// 1m..24h is refused, as the mailer refuses them.
func TestImmediateKeySettings(t *testing.T) {
	for _, c := range []struct {
		extra string
		ok    bool
	}{
		{"  immediate_key_labels: [host, decoy, service]\n  immediate_key_window: 1h", true},
		{"  immediate_key_labels: [alertname]", false},
		{"  immediate_key_labels: [\"de-coy\"]", false},
		{"  immediate_key_window: 30s", false},
		{"  immediate_key_window: 25h", false},
		{"  immediate_key_window: soon", false},
	} {
		root := tree(t, func(s string) string {
			s = immediateKeyRE.ReplaceAllLiteralString(s, "")
			return immediateRE.ReplaceAllLiteralString(s, "  immediate: [ContainerStopped]\n"+c.extra)
		}, "")
		copyHandRules(t, root)
		if errs := run(root, false); (len(errs) == 0) != c.ok {
			t.Errorf("%q: ok=%v, errors %v", c.extra, c.ok, errs)
		}
	}
}

// A tier keeps firing until its short window is clean again, so a silence
// that ends when the work ends still mails about the planned outage (the
// medium page fired 15m after a restart, 2026-10-21). maintenance.sh adds
// a tail per urgency; each must cover the longest short window that can
// notify at that urgency. Page tiers notify as tickets for SLOs that do
// not page, so every tier counts for tickets.
func TestMaintenanceTailsCoverShortWindows(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "monitoring", "maintenance.sh"))
	if err != nil {
		t.Fatal(err)
	}
	tail := func(name string) time.Duration {
		m := regexp.MustCompile(`(?m)^` + name + `=(\d+)$`).FindSubmatch(src)
		if m == nil {
			t.Fatalf("maintenance.sh: no %s=<minutes> line", name)
		}
		n, _ := strconv.Atoi(string(m[1]))
		return time.Duration(n) * time.Minute
	}
	var page, ticket time.Duration
	for _, tr := range tiers {
		d, err := time.ParseDuration(tr.short)
		if err != nil {
			t.Fatalf("tier %s: short %q: %v", tr.name, tr.short, err)
		}
		if tr.pages && d > page {
			page = d
		}
		if d > ticket {
			ticket = d
		}
	}
	if got := tail("PAGE_TAIL_MIN"); got < page {
		t.Errorf("PAGE_TAIL_MIN = %v, the page tiers' short windows reach %v", got, page)
	}
	if got := tail("TICKET_TAIL_MIN"); got < ticket {
		t.Errorf("TICKET_TAIL_MIN = %v, the short windows reach %v", got, ticket)
	}
}

// An SLO with its own runbook: its burn alerts link to it; the others keep
// the shared slo-error-budget-burn runbook.
func TestSLORunbookOverride(t *testing.T) {
	p, err := loadPolicy(filepath.Join("..", "..", policyPath))
	if err != nil {
		t.Fatal(err)
	}
	p.SLOs[0].Runbook = "runbooks/observe/ci-red.yaml"
	out, err := renderRules(p, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var rf ruleFile
	if err := yaml.Unmarshal(out, &rf); err != nil {
		t.Fatal(err)
	}
	own, shared := 0, 0
	for _, r := range rf.Groups[0].Rules {
		if r.Alert == "" {
			continue
		}
		switch u := r.Annotations["runbook_url"]; {
		case r.Labels["slo"] == p.SLOs[0].Name && u == "https://github.com/unheaded/unheaded/blob/develop/runbooks/observe/ci-red.yaml":
			own++
		case r.Labels["slo"] != p.SLOs[0].Name && (u == runbookURL || strings.HasPrefix(u, repoBlob+"runbooks/")):
			shared++
		default:
			t.Fatalf("%s %s: runbook_url %q", r.Alert, r.Labels["slo"], u)
		}
	}
	if own != len(tiers) || shared == 0 {
		t.Fatalf("own %d (want %d), shared %d", own, len(tiers), shared)
	}
}

// Every alert in the repo names a runbook that exists (ADR-100 section 4;
// scripts/check-prometheus-rules.sh runs the same check through -runbooks).
func TestRepoRunbookURLs(t *testing.T) {
	if errs := checkRunbookURLs(filepath.Join("..", "..")); len(errs) > 0 {
		t.Fatal(errs)
	}
}

// The runbook_url gate refuses an alert without one, a repo path that does
// not exist, and a URL whose file is not in the repo; it accepts both forms
// when the file exists. No baseline: it starts strict.
func TestRunbookURLRefusals(t *testing.T) {
	alert := func(name, annotation string) string {
		s := "groups:\n  - name: x\n    rules:\n      - alert: " + name + "\n        expr: vector(1)\n        labels:\n          urgency: none\n"
		if annotation != "" {
			s += "        annotations:\n          runbook_url: \"" + annotation + "\"\n"
		}
		return s
	}
	cases := []struct {
		name, rule, wants string
	}{
		{"no runbook_url", alert("Bare", ""), "Bare: no annotations.runbook_url"},
		{"repo path missing", alert("Lost", "runbooks/observe/nope.yaml"), "Lost: runbooks/observe/nope.yaml does not exist"},
		{"path escapes the repo", alert("Escape", "../outside.yaml"), "Escape: ../outside.yaml"},
		{"blob URL to a missing file", alert("Remote", "https://github.com/unheaded/unheaded/blob/develop/runbooks/observe/nope.yaml"), "Remote: "},
		{"other URL, no such page", alert("Wiki", "https://github.com/unheaded/unheaded/wiki/No-Such-Page"), "Wiki: "},
		{"repo path ok", alert("Fine", "runbooks/observe/ok.yaml"), ""},
		{"blob URL ok", alert("FineURL", "https://github.com/unheaded/unheaded/blob/develop/runbooks/observe/ok.yaml"), ""},
		{"wiki URL ok", alert("FineWiki", "https://github.com/unheaded/unheaded/wiki/Alerting"), ""},
		{"repo path with a section", alert("Sect", "wiki/Alerting.md#the-part"), ""},
		{"a section the page does not have", alert("NoSect", "wiki/Alerting.md#gone"), "NoSect: wiki/Alerting.md#gone: wiki/Alerting.md has no section #gone"},
		{"a section of a missing page", alert("NoPage", "wiki/Nope.md#the-part"), "NoPage: wiki/Nope.md#the-part: wiki/Nope.md does not exist"},
		{"a section of a file that has none", alert("NoMd", "runbooks/observe/ok.yaml#step"), "NoMd: runbooks/observe/ok.yaml#step: only a Markdown page has sections"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for _, d := range []string{rulesDir, "runbooks/observe", "wiki"} {
				if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for f, body := range map[string]string{"runbooks/observe/ok.yaml": "x", "wiki/Alerting.md": "# Alerting\n\n## The part\n\ntext\n", rulesDir + "/x.yml": c.rule} {
				if err := os.WriteFile(filepath.Join(root, f), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var all []string
			for _, e := range checkRunbookURLs(root) {
				all = append(all, e.Error())
			}
			got := strings.Join(all, "\n")
			if c.wants == "" && got != "" {
				t.Fatalf("want no error, got %s", got)
			}
			if c.wants != "" && !strings.Contains(got, c.wants) {
				t.Fatalf("want an error containing %q, got %q", c.wants, got)
			}
		})
	}
}

// Kingdom audit 2026-12-02 (KA-05): with mailer.webhook_token_file set,
// every webhook carries Alertmanager's bearer token from that file; the
// token itself is never in the generated file.
func TestWebhookToken(t *testing.T) {
	const path = "/run/alert-webhook/alertmanager.token"
	f := renderAM(t, func(p *Policy) { p.Pipeline.SilentAfter = "20m"; p.Mailer.WebhookTokenFile = path })
	n := 0
	for _, rc := range f.Receivers {
		for _, w := range rc.WebhookConfigs {
			n++
			if w.HTTPConfig == nil || w.HTTPConfig.Authorization == nil ||
				w.HTTPConfig.Authorization.Type != "Bearer" || w.HTTPConfig.Authorization.CredentialsFile != path {
				t.Errorf("%s: %+v", rc.Name, w.HTTPConfig)
			}
		}
	}
	if n != 3 {
		t.Fatalf("%d webhooks, want page, ticket and pipeline", n)
	}
	f = renderAM(t, func(p *Policy) { p.Mailer.WebhookTokenFile = "" })
	for _, rc := range f.Receivers {
		for _, w := range rc.WebhookConfigs {
			if w.HTTPConfig != nil {
				t.Errorf("%s: http_config without a token file", rc.Name)
			}
		}
	}
	p, err := loadPolicy(filepath.Join("..", "..", policyPath))
	if err != nil {
		t.Fatal(err)
	}
	p.Mailer.WebhookTokenFile = "relative/token"
	if errs := p.validate(); len(errs) == 0 {
		t.Error("a relative token path was accepted")
	}
}

// Only the first document of the policy was read: SLOs in a second one were
// checked by nobody and rendered nowhere.
func TestLoadPolicy_ASecondDocumentIsRefused(t *testing.T) {
	raw, err := os.ReadFile("../../" + policyPath)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "p.yaml")
	for more, ok := range map[string]bool{"": true, "\n---\nslos: []\n": false, "\n---\n{": false} {
		if err := os.WriteFile(p, append(slices.Clone(raw), more...), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadPolicy(p); (err == nil) != ok {
			t.Errorf("%q after the policy: %v", more, err)
		}
	}
}

// Every value the policy may not hold, in the repository's own policy.
func TestValidate_EachValueOutOfBounds(t *testing.T) {
	load := func() *Policy {
		p, err := loadPolicy(filepath.Join("..", "..", policyPath))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if errs := load().validate(); len(errs) != 0 {
		t.Fatal(errs)
	}
	for want, edit := range map[string]func(*Policy){
		`webhook_token_file "/run/../etc/t"`: func(p *Policy) { p.Mailer.WebhookTokenFile = "/run/../etc/t" },
		`urgency "loud"`:                     func(p *Policy) { p.Promote[0].Urgency = "loud" },
		`page.group_wait "soon"`:             func(p *Policy) { p.Page.GroupWait = "soon" },
		`page.group_interval ""`:             func(p *Policy) { p.Page.GroupInterval = "" },
		`page.repeat_interval "12"`:          func(p *Policy) { p.Page.RepeatInterval = "12" },
		`window "1 month"`:                   func(p *Policy) { p.Window = "1 month" },
		`mailer.digest_at "24:00"`:           func(p *Policy) { p.Mailer.DigestAt = "24:00" },
		`mailer.timezone ""`:                 func(p *Policy) { p.Mailer.Timezone = "" },
		`mailer.timezone "Mars/Base"`:        func(p *Policy) { p.Mailer.Timezone = "Mars/Base" },
		`mailer.immediate_group_wait "11m"`:  func(p *Policy) { p.Mailer.ImmediateGroupWait = "11m" },
		`mailer.immediate_group_wait "1ms"`:  func(p *Policy) { p.Mailer.ImmediateGroupWait = "1ms" },
		"objective 100: want 95 <=":          func(p *Policy) { p.SLOs[0].Objective = 100 },
		"service, description, good and":     func(p *Policy) { p.SLOs[0].Service = "" },
		"description, good and checks are":   func(p *Policy) { p.SLOs[0].Description = "" },
		"good and checks are all":            func(p *Policy) { p.SLOs[0].Good = " \n" },
		"checks are all required":            func(p *Policy) { p.SLOs[0].Checks = "" },
		"name must match":                    func(p *Policy) { p.SLOs[0].Name = "a b" },
		"no slos: nothing could ever notify": func(p *Policy) { p.SLOs = nil },
	} {
		p := load()
		edit(p)
		if errs := p.validate(); len(errs) == 0 || !strings.Contains(errors.Join(errs...).Error(), want) {
			t.Errorf("want %q, got %v", want, errs)
		}
	}
}

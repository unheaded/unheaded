// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// warden rules: the Prometheus rules of the registry (ADR-116 R3, layer 1).
//
// Every expected row that a rule can judge gets its rules, generated: the
// platform's into monitoring/prometheus/rules/expectations.yml, a module's
// into the module's own rules directory, loaded only while its switch is on.
// Nothing here is written by hand and nothing here mails: every alert starts
// at urgency none (D8).
//
// What holds for every rule:
//
//   - A long window stands in the expression, never in for:. Prometheus
//     forgets a pending alert when it is down for longer than an hour, and
//     west is off on many nights: a hold of a day would never end there.
//   - No rule fires on a normal boot. A rule by the wall clock is quiet until
//     the monitoring stack has run for the producer's period (the boot's
//     grace at least): what was due while the host was off catches up in
//     that time. The grace stands in the expression and counts from the
//     stack's own start, not the kernel's: west's stack is started by hand.
//   - A rule that reads a series has a twin that fires when the series is
//     not there. The one exception is a row of form over (too much of
//     something): a counter that has never counted has no series.
//   - A row that counts only its host's hours up (clock: host-up) cannot be
//     judged by a rule alone: nothing in PromQL adds up the hours since a
//     last time. A unit's time, a file's or a job's has no rule then: the
//     host's warden keeps the hours, and the rule reads its verdict where it
//     is live. A log source has the rule alone, which says what it can know:
//     nothing came while the host was up for the whole window inside one,
//     two or four windows by the wall clock, and the hard end by the wall
//     clock (File.HostUpLimit).
//   - A rule on too much of a counter sees its first count: increase() in a
//     row's expression is read as the last value of the window less the last
//     value of the window before, or as increase() where that is more: it
//     knows a counter that began again (firstCount).
//   - "For 5m" is said of a series that was there when the 5m began, never of
//     the first sample after a gap.
//   - A planned stop (planned-stop.sh) quiets what it stops until its mark
//     ends: a host's targets and readiness, and what a container makes
//     (unlessPlanned, unlessStopped). A unit's work goes on.
//   - One alert a cause: a row that waits for another's target (waits_for)
//     speaks only while that one answers (whileThere).
//   - Labels come from fields the registry validates (signal, kind, host).
//     What a person wrote (absence) goes into an annotation, escaped.

import (
	"bytes"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/expectations"
)

// The alerts this file makes (Appendix C of the plan). pkg/expectations names
// the same ones as the evaluators of phase 2, and phase 6's of the receipt.
const (
	alertScrape       = "ExpectedScrapeDown"
	alertAbsent       = "ExpectedSeriesAbsent"
	alertStale        = "ExpectedSeriesStale"
	alertOver         = "ExpectedSeriesOver"
	alertReady        = "ServiceNotReady"
	alertLog          = "ExpectedLogSourceSilent"
	alertVolume       = "ExpectedVolumeDrop"
	alertJob          = "ExpectedJobLate"
	alertRun          = "ExpectedRunMissing"
	alertMissing      = "ExpectationMissing"
	alertNotEvaluated = "ExpectationsNotEvaluated"
	alertDelivery     = "DeliveryReceiptMissing"
)

// generated lists them.
var generated = []string{
	alertScrape, alertAbsent, alertStale, alertOver, alertReady, alertLog, alertVolume, alertJob, alertRun,
	alertMissing, alertNotEvaluated, alertDelivery,
}

// The series the rules read that no row names: each is made by the program
// its comment names. A change of name there is a change here.
const (
	seriesUp         = "up"                                              // Prometheus, for every target
	seriesReady      = "unheaded_service_ready"                          // pkg/httputil, every service about itself
	seriesLogLines   = "unheaded_log_lines_total"                        // Vector (config/vector/vector.yaml): host, unit, level
	seriesRelaySeen  = "syslog_relay_source_last_seen_timestamp_seconds" // cmd/syslog-relay: source
	seriesMtime      = "huginn_textfile_mtime_seconds"                   // cmd/huginn: file, host
	seriesBoot       = "node_boot_time_seconds"                          // the node exporter
	seriesStart      = "process_start_time_seconds"                      // Prometheus about itself: when the stack started
	seriesShipperUp  = "vector_uptime_seconds"                           // Vector about itself
	seriesRunDone    = "unheaded_ci_run_finished_timestamp_seconds"      // scripts/monitoring/ci-status-textfile.sh: workflow
	seriesMissing    = "unheaded_expectation_missing"                    // the warden's textfile: signal, kind
	seriesWardenSigs = "unheaded_warden_signals"                         // the warden's textfile: state
	seriesPlanned    = "unheaded_planned_stop_until_timestamp_seconds"   // scripts/monitoring/planned-stop.sh: scope, and huginn's host
	// federateJob is the job through which the jobs only VictoriaMetrics
	// scrapes reach Prometheus (scripts/gen-prom-keep-list.py, FEDERATE_JOB).
	federateJob = "victoria-federate"
)

// What the generator does not take from a row.
const (
	rulesFile   = "monitoring/prometheus/rules/expectations.yml"
	moduleRules = "modules/%s/prometheus/rules/expectations.yml"
	externalTxt = "config/monitoring/external-series.txt"
	// Each group is evaluated once a minute; the log sources' every five,
	// because each of their rules reads up to four weeks of samples.
	interval    = time.Minute
	logInterval = 5 * time.Minute
	groupLogs   = "expectations-" + expectations.KindLogSource
	groupHosts  = groupLogs + "-host"
	// settle is how many evaluations a finding must hold at least: the first
	// one after a start may come before the first scrape.
	settle = 2
	// step is how finely a host's hours up are counted and a log series is
	// looked for: in steps of ten minutes.
	step = 10 * time.Minute
	// windows is how many windows by the wall clock a host-up row is given to
	// have been up for one of them: 1, 2 and 4 times its own.
	windows = 3
	// deliveryGrace is how long the stack must have run before a missing
	// receipt is one: after a day on which the host was off the last one is over
	// a day old until that day's digest goes, some hours after the start.
	deliveryGrace = 6 * time.Hour
	// maxHold bounds for:. A longer hold would never end on a host that is off
	// at night; a row of form over that asks for one is refused.
	maxHold = time.Hour
)

// rule is one alerting rule.
type rule struct {
	Group   string // expectations-<kind>
	Alert   string
	Signal  string
	Kind    string
	Host    string
	Finding string // which of the alert's rules this is: down, absent, stale, ...
	Urgency string
	Expr    string
	For     string
	Summary string
	// Description says what the rule read, for the person who opens it.
	Description string
	Runbook     string
}

// differs names the first field in which two rules differ, or nothing.
func (r rule) differs(o rule) string {
	for _, f := range []struct{ name, a, b string }{
		{"group", r.Group, o.Group}, {"alert", r.Alert, o.Alert}, {"signal", r.Signal, o.Signal}, {"kind", r.Kind, o.Kind},
		{"host", r.Host, o.Host}, {"finding", r.Finding, o.Finding}, {"urgency", r.Urgency, o.Urgency},
		{"expression", strings.TrimSpace(r.Expr), strings.TrimSpace(o.Expr)}, {"for", r.For, o.For},
		{"summary", r.Summary, o.Summary}, {"description", r.Description, o.Description}, {"runbook_url", r.Runbook, o.Runbook},
	} {
		if f.a != f.b {
			return f.name
		}
	}
	return ""
}

// findings is the order of an alert's rules in the file.
var findings = []string{"down", "not-ready", "no-gauge", "stale", "late", "silent", "drop", "over", "missing", "fewer", "absent"}

func compareRules(a, b rule) int {
	return cmp.Or(
		cmp.Compare(slices.Index(expectations.Kinds, a.Kind), slices.Index(expectations.Kinds, b.Kind)),
		cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.Group, b.Group),
		cmp.Compare(a.Signal, b.Signal),
		cmp.Compare(a.Alert, b.Alert),
		cmp.Compare(slices.Index(findings, a.Finding), slices.Index(findings, b.Finding)),
	)
}

func sortedPaths[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// tree is what the generator reads of the repository beside the registry.
type tree struct {
	// Federated are the scrape jobs that only VictoriaMetrics has: their up
	// reaches Prometheus as a scraped series of the federation job.
	Federated map[string]bool
	// Named reports whether the tree makes a series: its name stands in a
	// program's source, a script, a unit or a config file.
	Named func(series string) bool
	// External are the series of config/monitoring/external-series.txt: made
	// by other people's programs, or under a name the tree builds from parts.
	External map[string]bool
}

// options are the generator's own settings.
type options struct {
	// Retention is how long Prometheus keeps a series: no rule may look
	// further back.
	Retention time.Duration
	// NodeJob is the scrape job of the node exporter, whose boot time says
	// when a host was up.
	NodeJob string
	// StackJob is the scrape job of the Prometheus that evaluates these
	// rules: its start is the monitoring stack's.
	StackJob string
	// LogJob is the scrape job of the program that counts log lines.
	LogJob string
}

func defaultOptions() options {
	return options{Retention: 30 * 24 * time.Hour, NodeJob: "node_exporter", StackJob: "prometheus", LogJob: "vector"}
}

// --- PromQL in parts ---------------------------------------------------------

var selectorRe = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})?$`)

// sel adds label matchers to a series selector.
func sel(series string, matchers ...string) string {
	m := selectorRe.FindStringSubmatch(series)
	if m == nil {
		return series // the registry has refused it before
	}
	all := matchers
	if strings.TrimSpace(m[2]) != "" {
		all = append([]string{strings.TrimSpace(m[2])}, matchers...)
	}
	if len(all) == 0 {
		return m[1]
	}
	return m[1] + "{" + strings.Join(all, ",") + "}"
}

func eq(label, value string) string { return label + "=" + strconv.Quote(value) }

// window writes a length of time the way the registry does, which PromQL reads.
func window(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	default:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
}

func seconds(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }

// offset writes how far back a selector looks from now; nothing for no way back.
func offset(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return " offset " + window(d)
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// lines joins the parts of an expression, one a line.
func lines(parts ...string) string { return strings.Join(parts, "\n") }

func indent(s string) string { return "  " + strings.ReplaceAll(s, "\n", "\n  ") }

// anyOf is the union of its parts, each in its own brackets.
func anyOf(parts []string) string {
	if len(parts) == 1 {
		return parts[0]
	}
	for i, p := range parts {
		parts[i] = "(\n" + indent(p) + "\n)"
	}
	return strings.Join(parts, "\nor\n")
}

// --- the builder -------------------------------------------------------------

type builder struct {
	f    *expectations.File
	t    tree
	o    options
	out  map[string][]rule
	errs []error
	// What the test of each rule file is made of (ruletest.go): the series
	// of a world in which every row is there, and those that are there even
	// when no row's own series is.
	there  map[string][]ruleSample
	always map[string][]ruleSample
}

// fileOf is the rule file a row's rules go to.
func fileOf(r expectations.Row) string {
	if r.Module != "" {
		return fmt.Sprintf(moduleRules, r.Module)
	}
	return rulesFile
}

func (b *builder) bad(r expectations.Row, format string, a ...any) {
	b.errs = append(b.errs, fmt.Errorf("%s: %s", r.Signal, fmt.Sprintf(format, a...)))
}

// since keeps a rule quiet until the monitoring stack has run for a grace.
// What was due while the host was off catches up after a start, and a window
// that reaches back before the start says nothing of the time in between:
// "no scrape answered for 5m" is true only of a stack that has run for 5m.
// The grace counts from the start of the Prometheus that evaluates the rule,
// not from the kernel's boot: west's stack is started by hand, hours after.
// With no start time to read (the stack's own job is not scraped) nothing is
// held back: the rule speaks.
func (b *builder) since(expr string, grace time.Duration) string {
	return lines(expr, fmt.Sprintf("unless on () (time() - %s < %s)", sel(seriesStart, eq("job", b.o.StackJob)), seconds(grace)))
}

// unlessPlanned keeps a rule quiet under a planned-stop mark of a host
// (planned-stop.sh): one for everything there, or one for the container the
// rule is about, where one is named. A mark that has ended excuses nothing, nor
// does one that ends later than any the script writes (planned_stop_max): a
// file edited by hand, a clock that was wrong.
func (b *builder) unlessPlanned(expr, host, container string) string {
	scope := eq("scope", "all")
	if container != "" {
		scope = "scope=~" + strconv.Quote("all|"+regexp.QuoteMeta(container))
	}
	return lines(expr, fmt.Sprintf("unless on () (max(%s <= time() + %s) > time())", sel(seriesPlanned, eq("host", host), scope), seconds(b.f.Defaults.LongestPlannedStop())))
}

// unlessStopped is unlessPlanned for a row whose series a container makes, by
// the row's produced_by. What a unit makes does not stop with the stack, and
// no mark excuses it. The container is on the host that watches the row's:
// the Pi-hole's lines are counted on west.
func (b *builder) unlessStopped(r expectations.Row, expr string) string {
	host := b.f.ClockHost(r)
	if _, ok := b.f.Container(host, r.ProducedBy); !ok {
		return expr
	}
	return b.unlessPlanned(expr, host, r.ProducedBy)
}

// upOf is the up of a scrape row's target.
func upOf(r expectations.Row) string {
	m := []string{eq("job", r.Match)}
	if r.Instance != "" {
		m = append(m, eq("instance", r.Instance))
	}
	return sel(seriesUp, m...)
}

// whileThere lets a rule speak only while what its row waits for has answered
// every scrape of the window, and was there when the window began. A target
// that is down or gone is its own row's finding; after its return this row
// has a whole window again.
func (b *builder) whileThere(r expectations.Row, expr string) string {
	on, ok := b.f.Row(r.WaitsFor)
	if !ok {
		return expr
	}
	up := upOf(on)
	b.isThere(r, up, valuesOne)
	return lines(expr,
		fmt.Sprintf("and on () (min(min_over_time(%s[%s])) == 1)", up, r.MaxSilence),
		fmt.Sprintf("and on () present_over_time(%s[%s]%s)", up, window(interval), offset(r.MaxSilence.Duration())))
}

// catchUp is the grace of a row that is refreshed every period: the
// producer's period, and the boot's grace at least.
func (b *builder) catchUp(period time.Duration) time.Duration {
	return max(period, b.f.Defaults.BootGrace.Duration())
}

func settled(every time.Duration) string { return window(settle * every) }

// add files one rule of a row.
func (b *builder) add(r expectations.Row, alert, finding, expr, hold, what, read string) {
	file := fileOf(r)
	b.out[file] = append(b.out[file], rule{
		Group: "expectations-" + r.Kind, Alert: alert, Signal: r.Signal, Kind: r.Kind, Host: r.Host, Finding: finding,
		Urgency: "none", Expr: expr, For: hold, Runbook: r.Runbook,
		Summary:     templateText(what + ": " + r.Absence),
		Description: values.Replace(templateText(r.Signal + ": " + read)),
	})
}

// within refuses a window Prometheus does not keep.
func (b *builder) within(r expectations.Row, d time.Duration) bool {
	if d > b.o.Retention {
		b.bad(r, "its rule would read %s back and Prometheus keeps %s: shorten the window, or hold the rule back (rule_held)", window(d), window(b.o.Retention))
		return false
	}
	return true
}

// bootSeries is the boot time of the host whose hours a row counts, or
// nothing when the registry has no node exporter row for that host.
func (b *builder) bootSeries(r expectations.Row) string {
	host := b.f.ClockHost(r)
	for _, n := range b.f.ForHost(host) {
		if n.Kind == expectations.KindScrape && n.Match == b.o.NodeJob && n.Owed() {
			m := []string{eq("job", n.Match)}
			if n.Instance != "" {
				m = append(m, eq("instance", n.Instance))
			}
			return sel(seriesBoot, m...)
		}
	}
	return ""
}

// upFor is true while the host was up for at least need inside the last
// span: its boot time was there in that many steps.
func upFor(boot string, span, need time.Duration) string {
	return fmt.Sprintf("max(count_over_time(%s[%s:%s])) >= %d", boot, window(span), window(step), need/step)
}

// spans are the windows by the wall clock inside which a host-up row may have
// had its own window of hours up: once, twice and four times it, below the
// hard end.
func (b *builder) spans(r expectations.Row) []time.Duration {
	var out []time.Duration
	w := r.MaxSilence.Duration()
	for i, s := 0, w; i < windows && s < b.f.HostUpLimit(r); i, s = i+1, 2*s {
		out = append(out, s)
	}
	return out
}

// aged makes the two rules of a row that is judged by a time of last success:
// too old, and not there. S holds a Unix time. A wall-clock row is too old
// when the newest value of its window is older than the window; a row that
// counts hours up when that holds for a span the host was up enough in, or
// at the hard end.
func (b *builder) aged(r expectations.Row, alert, finding, s, subject string) {
	grace := b.catchUp(r.Cadence.Duration())
	b.agedIf(r, alert, finding, s, subject, func(e string) string { return b.since(e, grace) }, settled(interval))
}

// agedIf is aged with a guard around each expression and a hold of its own.
func (b *builder) agedIf(r expectations.Row, alert, finding, s, subject string, guard func(string) string, hold string) {
	w := r.MaxSilence.Duration()
	b.isThere(r, s, valuesClock)
	if r.Clock != expectations.ClockHostUp {
		if !b.within(r, w) {
			return
		}
		b.add(r, alert, finding,
			guard(fmt.Sprintf("time() - max(max_over_time(%s[%s])) > %s", s, r.MaxSilence, seconds(w))), hold,
			subject+" is older than "+string(r.MaxSilence),
			fmt.Sprintf("the newest value of %s is %s old; it may be %s", s, valueAge, r.MaxSilence))
		b.add(r, alert, "absent", guard(fmt.Sprintf("absent_over_time(%s[%s])", s, r.MaxSilence)), hold,
			subject+" has not been there for "+string(r.MaxSilence),
			fmt.Sprintf("no sample of %s for %s: its age is not known", s, r.MaxSilence))
		return
	}
	end := b.f.HostUpLimit(r)
	if !b.within(r, end) {
		return
	}
	age := fmt.Sprintf("time() - max(max_over_time(%s[%s]))", s, window(end))
	var parts []string
	if boot := b.bootSeries(r); boot != "" {
		for _, span := range b.spans(r) {
			parts = append(parts, lines(upFor(boot, span, w), fmt.Sprintf("and on () (%s > %s)", age, seconds(span))))
		}
	}
	parts = append(parts, fmt.Sprintf("%s > %s", age, seconds(end)))
	b.add(r, alert, finding, guard(anyOf(parts)), hold,
		fmt.Sprintf("%s is older than %s of hours up, or than %s", subject, r.MaxSilence, window(end)),
		fmt.Sprintf("the newest value of %s is too old: %s in which %s was up, or %s by the wall clock", s, r.MaxSilence, b.f.ClockHost(r), window(end)))
	b.add(r, alert, "absent", guard(fmt.Sprintf("absent_over_time(%s[%s])", s, window(end))), hold,
		fmt.Sprintf("%s has not been there for %s", subject, window(end)),
		fmt.Sprintf("no sample of %s for %s: its age is not known", s, window(end)))
}

func (b *builder) scrape(r expectations.Row) {
	w := r.MaxSilence.Duration()
	if !b.within(r, w) {
		return
	}
	subject := "job " + r.Match
	if r.Instance != "" {
		subject += " (" + r.Instance + ")"
	}
	up := upOf(r)
	b.isThere(r, up, valuesOne)
	// A federated job's up is not there while VictoriaMetrics is away, and one
	// 0 after its return is not "for 5m": the series must have been there when
	// the window began.
	down := b.whileThere(r, lines(
		fmt.Sprintf("max_over_time(%s[%s]) == 0", up, r.MaxSilence),
		fmt.Sprintf("and present_over_time(%s[%s]%s)", up, window(interval), offset(w-interval))))
	b.add(r, alertScrape, "down", b.since(b.unlessPlanned(down, r.Host, r.ProducedBy), w), settled(interval),
		fmt.Sprintf("%s on %s has answered no scrape for %s", subject, r.Host, r.MaxSilence),
		fmt.Sprintf("every sample of %s in %s is 0, and the stack has run for longer than that", up, r.MaxSilence))
	gone := fmt.Sprintf("absent_over_time(%s[%s])", up, r.MaxSilence)
	read := fmt.Sprintf("no sample of %s for %s: the target is gone from the scrape configuration, or was never there", up, r.MaxSilence)
	if b.t.Federated[r.Match] {
		// One alert a cause: while the federation is down, that is the finding.
		b.isAlways(r, sel(seriesUp, eq("job", federateJob)), valuesOne)
		gone = lines(gone, fmt.Sprintf("and on () (min_over_time(%s[%s]) == 1)", sel(seriesUp, eq("job", federateJob)), r.MaxSilence))
		read = fmt.Sprintf("no sample of %s for %s while the federation from VictoriaMetrics worked: VictoriaMetrics does not scrape the job", up, r.MaxSilence)
	}
	b.add(r, alertScrape, "absent", b.since(b.unlessPlanned(gone, r.Host, ""), w), settled(interval),
		fmt.Sprintf("%s on %s is not among the targets", subject, r.Host), read)
}

func (b *builder) series(r expectations.Row) {
	w := r.MaxSilence.Duration()
	switch r.Form {
	case "present":
		if !b.within(r, w) {
			return
		}
		b.isThere(r, r.Match, valuesOne)
		b.add(r, alertAbsent, "absent", b.since(b.unlessStopped(r, fmt.Sprintf("absent_over_time(%s[%s])", r.Match, r.MaxSilence)), b.catchUp(w)), settled(interval),
			fmt.Sprintf("%s has not been there for %s", r.Signal, r.MaxSilence),
			fmt.Sprintf("no sample of %s for %s", r.Match, r.MaxSilence))
	case "timestamp":
		b.aged(r, alertStale, "stale", r.Match, r.Signal)
	case "over":
		if w > maxHold {
			b.bad(r, "form over holds for its max_silence, and %s is more than %s: Prometheus forgets a pending alert when its host is off for the night", r.MaxSilence, window(maxHold))
			return
		}
		expr, err := firstCount(strings.TrimSpace(r.Over))
		if err != nil {
			b.bad(r, "%v", err)
			return
		}
		b.add(r, alertOver, "over", expr, string(r.MaxSilence),
			fmt.Sprintf("%s has held for %s", r.Signal, r.MaxSilence),
			"the row's own expression is true: "+strings.TrimSpace(r.Over))
	}
}

func (b *builder) file(r expectations.Row) {
	s := sel(seriesMtime, eq("file", path.Base(r.Match)), eq("host", r.Host))
	b.aged(r, alertStale, "stale", s, "the textfile "+path.Base(r.Match)+" on "+r.Host)
}

func (b *builder) ready(r expectations.Row) {
	w := r.MaxSilence.Duration()
	if !b.within(r, w) {
		return
	}
	target := []string{eq("job", r.Job)}
	gauge := []string{eq("job", r.Job), eq("service", r.Service)}
	if r.Instance != "" {
		target, gauge = append(target, eq("instance", r.Instance)), append(gauge, eq("instance", r.Instance))
	}
	g, up := sel(seriesReady, gauge...), sel(seriesUp, target...)
	b.isThere(r, g, valuesOne)
	b.isThere(r, up, valuesOne)
	// A program that was away for longer than the window has one sample after
	// its start, a 0 until its first round is through. So the gauge must have
	// been there when the window began. And under a mark for everything on the
	// host (planned-stop.sh all) what still runs says 0 because what it needs
	// was stopped on purpose.
	notReady := b.whileThere(r, lines(
		fmt.Sprintf("max_over_time(%s[%s]) == 0", g, r.MaxSilence),
		fmt.Sprintf("and present_over_time(%s[%s]%s)", g, window(interval), offset(w-interval))))
	b.add(r, alertReady, "not-ready", b.since(b.unlessPlanned(notReady, r.Host, ""), w), settled(interval),
		fmt.Sprintf("%s on %s has said for %s that it is not ready", r.Service, r.Host, r.MaxSilence),
		fmt.Sprintf("every sample of %s in %s is 0: its own /ready does not answer 200", g, r.MaxSilence))
	// A target that is down is the scrape's finding: one alert a cause.
	b.add(r, alertReady, "no-gauge", b.since(lines(
		fmt.Sprintf("min_over_time(%s[%s]) == 1", up, r.MaxSilence),
		fmt.Sprintf("unless on (job, instance) present_over_time(%s[%s])", g, r.MaxSilence)), w), settled(interval),
		fmt.Sprintf("%s on %s is up and reports no readiness", r.Service, r.Host),
		fmt.Sprintf("%s was 1 for %s and no sample of %s came: nothing says whether it can do its work", up, r.MaxSilence, g))
}

// regroup moves the rules a row got since from into another group of its
// file. A host's whole log is asked for every minute; a single source's
// rules read weeks of samples and are asked every five.
func (b *builder) regroup(r expectations.Row, group string, from int) {
	file := fileOf(r)
	for i := from; i < len(b.out[file]); i++ {
		b.out[file][i].Group = group
	}
}

// anySource returns the row that stands for a host's whole log.
func (b *builder) anySource(host string) (expectations.Row, bool) {
	for _, r := range b.f.ForHost(host) {
		if r.Kind == expectations.KindLogSource && r.Match == expectations.AnySource && r.Owed() {
			return r, true
		}
	}
	return expectations.Row{}, false
}

// ships guards a single source: while its host ships nothing at all, that is
// the finding of the host's own row.
func (b *builder) ships(r expectations.Row, expr string) string {
	whole, ok := b.anySource(r.Host)
	if !ok {
		return expr
	}
	if r.Module != "" { // the host's own row, which says this of the platform's file, is not in the module's
		b.isAlways(r, sel(seriesLogLines, eq("host", r.Host), eq("unit", "expectations-test")), valuesCount)
	}
	return lines("(", indent(expr), ")", fmt.Sprintf("and on () (sum(increase(%s[%s])) > 0)", sel(seriesLogLines, eq("host", r.Host)), whole.MaxSilence))
}

func (b *builder) logSource(r expectations.Row) {
	w := r.MaxSilence.Duration()
	every := settled(logInterval)
	if r.Match == expectations.AnySource {
		// Right after a start nothing has been shipped yet.
		grace := b.f.Defaults.BootGrace.Duration()
		if !b.within(r, w) {
			return
		}
		l := sel(seriesLogLines, eq("host", r.Host))
		// The host ships something, whatever becomes of its single sources.
		b.isAlways(r, sel(l, eq("unit", "expectations-test")), valuesCount)
		defer b.regroup(r, groupHosts, len(b.out[rulesFile]))
		// What counts the lines is the log job's container, on the host that
		// watches this one.
		planned := func(expr string) string {
			host := b.f.ClockHost(r)
			for _, s := range b.f.ForHost(host) {
				if s.Kind == expectations.KindScrape && s.Match == b.o.LogJob && s.Owed() {
					return b.unlessPlanned(expr, host, s.ProducedBy)
				}
			}
			return b.unlessPlanned(expr, host, "")
		}
		// The first line after a longer silence makes the series, and one
		// sample has no rise: a count that was not there when the window
		// began says nothing of the window.
		still := lines(fmt.Sprintf("sum(increase(%s[%s])) == 0", l, r.MaxSilence),
			fmt.Sprintf("and on () (count(present_over_time(%s[%s]%s)) > 0)", l, window(step), offset(w)))
		b.add(r, alertLog, "silent", b.since(planned(still), grace), settled(interval),
			fmt.Sprintf("no log line of %s for %s", r.Host, r.MaxSilence),
			fmt.Sprintf("%s did not move in %s, and the stack has run for longer than %s", l, r.MaxSilence, window(grace)))
		b.add(r, alertLog, "absent", b.since(planned(fmt.Sprintf("absent_over_time(%s[%s])", l, r.MaxSilence)), grace), settled(interval),
			fmt.Sprintf("no log series of %s at all for %s", r.Host, r.MaxSilence),
			fmt.Sprintf("no sample of %s for %s, and the stack has run for longer than %s", l, r.MaxSilence, window(grace)))
		return
	}
	name := r.Signal[strings.LastIndex(r.Signal, "/")+1:]
	if r.LogKind == "syslog-device" {
		// The relay's own gauge: the time of the source's last line.
		g := sel(seriesRelaySeen, eq("source", r.LogID))
		b.agedIf(r, alertLog, "silent", g, "the last line from "+name+" on "+r.Host, func(e string) string { return b.ships(r, e) }, every)
		return
	}
	// A journal unit or a container: Vector's count of its lines. A line has
	// come when the count moved, or when one of its series is new: Vector
	// makes a series at its first line, and increase() does not see that one.
	end := b.f.HostUpLimit(r)
	if !b.within(r, end) {
		return
	}
	l := sel(seriesLogLines, eq("host", r.Host), eq("unit", r.Match))
	b.isThere(r, sel(l, eq("level", "info")), valuesCount)
	// A series is new where the shipper was seen without it a step before,
	// or where the shipper itself has just started. After a gap of Prometheus
	// alone every counter is there again and none of them is new: without
	// this every source's silence would start again at such a gap.
	shipper := eq("job", b.o.LogJob)
	seen := fmt.Sprintf("present_over_time(%s[%s] offset %s) or %s < %s",
		sel(seriesUp, shipper), window(step), window(step), sel(seriesShipperUp, shipper), seconds(2*step))
	came := func(span time.Duration) string {
		return lines(
			fmt.Sprintf("sum(changes(%s[%s])) > 0", l, window(span)),
			"or max_over_time((",
			indent(fmt.Sprintf("count(present_over_time(%s[%s]) unless present_over_time(%s[%s] offset %s))", l, window(step), l, window(step), window(step))),
			indent(fmt.Sprintf("and on () (%s)", seen)),
			fmt.Sprintf(")[%s:%s]) > 0", window(span), window(step)))
	}
	var parts, spans []string
	if boot := b.bootSeries(r); boot != "" {
		for _, span := range b.spans(r) {
			spans = append(spans, lines(upFor(boot, span, w), "unless on () (", indent(came(span)), ")"))
		}
	}
	if len(spans) > 0 {
		// Silent is said of a source that was seen inside the hard end. One
		// that never was is the twin's finding alone: one alert a cause.
		parts = append(parts, lines("(", indent(anyOf(spans)), ")",
			fmt.Sprintf("and on () (count(present_over_time(%s[%s])) > 0)", l, window(end))))
	}
	// The hard end: the count was there that long ago and nothing came since.
	// A count that is younger than that says nothing of the time before it.
	parts = append(parts, lines(fmt.Sprintf("count(present_over_time(%s[%s] offset %s)) > 0", l, window(step), window(end)), "unless on () (", indent(came(end)), ")"))
	b.add(r, alertLog, "silent", b.ships(r, anyOf(parts)), every,
		fmt.Sprintf("no line from %s on %s for %s of hours up, or for %s", name, r.Host, r.MaxSilence, window(end)),
		fmt.Sprintf("%s neither moved nor got a new series while %s was up for %s, or in %s by the wall clock", l, b.f.ClockHost(r), r.MaxSilence, window(end)))
	b.add(r, alertLog, "absent", b.ships(r, fmt.Sprintf("absent_over_time(%s[%s])", l, window(end))), every,
		fmt.Sprintf("no line from %s on %s in %s at all", name, r.Host, window(end)),
		fmt.Sprintf("no sample of %s for %s: zero lines is not quiet", l, window(end)))
}

func (b *builder) volume(r expectations.Row) {
	v := *r.Volume
	w := r.MaxSilence.Duration()
	days := int(v.Over.Duration() / (24 * time.Hour))
	if !b.within(r, time.Duration(days)*24*time.Hour+2*w) {
		return
	}
	// now is what there is of it in the last window; day(n) the same n days
	// ago. A counter counts only when its series was already there as the
	// window began: an hour that began with a boot is short, not low.
	now, what := fmt.Sprintf("max(%s)", r.Match), r.Match
	b.isThere(r, r.Match, map[bool]string{true: valuesCount, false: valuesOne}[r.Form == "counter"])
	day := func(n int) string { return fmt.Sprintf("max(%s offset %dd)", r.Match, n) }
	if r.Form == "counter" {
		what = fmt.Sprintf("the rise of %s in %s", r.Match, r.MaxSilence)
		now = fmt.Sprintf("(sum(increase(%s[%s])) and on () count(%s offset %s))", r.Match, r.MaxSilence, r.Match, r.MaxSilence)
		day = func(n int) string {
			back := time.Duration(n) * 24 * time.Hour
			return fmt.Sprintf("(sum(increase(%s[%s] offset %s)) and on () count(%s offset %s))", r.Match, r.MaxSilence, window(back), r.Match, window(back+w))
		}
	}
	var each []string
	for n := 1; n <= days; n++ {
		each = append(each, fmt.Sprintf(`label_replace(%s, "day", "%d", "", "")`, day(n), n))
	}
	history := indent(strings.Join(each, "\nor "))
	b.add(r, alertVolume, "drop", b.unlessStopped(r, lines(
		now,
		fmt.Sprintf("< %s * (quantile(0.5,", num(v.Below)), history, fmt.Sprintf(") >= %s)", num(r.MinVolume)),
		"and on () (count(", history, fmt.Sprintf(") >= %d)", v.MinDays))), settled(interval),
		fmt.Sprintf("%s is under %s of what it usually is at this hour", r.Signal, num(v.Below)),
		fmt.Sprintf("%s is %s: under %s of its median at this hour on the last %d days (%d needed, a median of %s at least)", what, valueNum, num(v.Below), days, v.MinDays, num(r.MinVolume)))
	b.add(r, alertVolume, "absent", b.since(b.unlessStopped(r, fmt.Sprintf("absent_over_time(%s[%s])", r.Match, r.MaxSilence)), b.catchUp(w)), settled(interval),
		fmt.Sprintf("%s has not been there for %s", r.Signal, r.MaxSilence),
		fmt.Sprintf("no sample of %s for %s: gone is not low", r.Match, r.MaxSilence))
}

func (b *builder) delivery(r expectations.Row) {
	b.agedIf(r, alertDelivery, "stale", r.Match, "the last daily digest the relay accepted",
		func(e string) string { return b.since(e, deliveryGrace) }, settled(interval))
}

func (b *builder) job(r expectations.Row) {
	b.aged(r, alertJob, "late", sel(r.Series, eq("schedule", r.Match)), "the last success of job "+r.Match)
}

func (b *builder) workflow(r expectations.Row) {
	// The label is the workflow's file, as the row's match is.
	b.aged(r, alertRun, "late", sel(seriesRunDone, eq("workflow", r.Match)), "the last finished scheduled run of "+r.Match)
}

// warden makes the rules that read a live warden's series (D9): one for each
// row it answers for, and one pair for the warden itself.
func (b *builder) warden(host string) {
	n := 0
	for _, r := range b.f.WatchedFrom(host) {
		if !r.Owed() || !slices.ContainsFunc(b.f.Possible(r), func(e expectations.Evaluator) bool { return e.Where == expectations.InWarden }) {
			continue
		}
		n++
		s := sel(seriesMissing, eq("signal", r.Signal))
		b.add(r, alertMissing, "missing", fmt.Sprintf("max(%s) == 1", s), settled(interval),
			fmt.Sprintf("the warden of %s finds %s missing", host, r.Signal), s+" is 1")
	}
	if n == 0 {
		return
	}
	w := b.f.Defaults.ReadyMaxSilence
	s := sel(seriesWardenSigs, eq("host", host))
	b.there[rulesFile] = append(b.there[rulesFile], ruleSample{sel(s, eq("state", "present")), fmt.Sprintf("%dx%d", n, testSamples)})
	own := expectations.Row{
		Signal: host + "/warden/signals", Kind: "warden", Host: host, Runbook: "wiki/Expectations.md#expectationsnotevaluated",
		Absence: "what is missing on " + host + " goes unsaid, and nothing in the stack knows",
	}
	b.add(own, alertNotEvaluated, "fewer", fmt.Sprintf("sum(%s) < %d", s, n), string(w),
		fmt.Sprintf("the warden of %s looks at fewer signals than the registry holds for it", host),
		fmt.Sprintf("the sum of %s is %s; the registry holds %d rows a warden answers for there", s, valueNum, n))
	b.add(own, alertNotEvaluated, "absent", b.since(fmt.Sprintf("absent_over_time(%s[%s])", s, w), b.catchUp(w.Duration())), settled(interval),
		fmt.Sprintf("the warden of %s reports nothing", host),
		fmt.Sprintf("no sample of %s for %s", s, w))
}

// buildRules makes every rule of a registry, by output file, sorted.
func buildRules(f *expectations.File, t tree, o options) (map[string][]rule, []error) {
	b, errs := build(f, t, o)
	if b == nil {
		return nil, errs
	}
	return b.out, errs
}

// build makes the rules and what their tests are made of.
func build(f *expectations.File, t tree, o options) (*builder, []error) {
	b := &builder{f: f, t: t, o: o, out: map[string][]rule{}, there: map[string][]ruleSample{}, always: map[string][]ruleSample{}}
	if f.Defaults.BootGrace.Duration() == 0 {
		return nil, []error{errors.New("defaults.boot_grace is not set: how long after a boot a host's whole log may be silent, and how long what was due while it was off has to catch up, is not guessed here")}
	}
	for _, r := range f.Rows {
		for _, alert := range f.Rules(r) {
			b.owed(r, alert)
		}
	}
	for _, host := range sortedPaths(f.Hosts) {
		if f.Hosts[host].Warden == expectations.WardenLive {
			b.warden(host)
		}
	}
	for _, p := range sortedPaths(b.out) {
		slices.SortStableFunc(b.out[p], compareRules)
	}
	b.errs = append(b.errs, b.producers()...)
	return b, b.errs
}

// owed makes the rules of one alert a row is owed. "An expectation nothing
// evaluates": a row that is owed a rule and gets none is an error, never a
// shorter file.
func (b *builder) owed(r expectations.Row, alert string) {
	before := len(b.errs) + countRules(b.out)
	switch {
	case alert == alertScrape:
		b.scrape(r)
	case alert == alertAbsent, alert == alertOver, alert == alertStale && r.Kind == expectations.KindSeries:
		b.series(r)
	case alert == alertStale && r.Kind == expectations.KindFile:
		b.file(r)
	case alert == alertReady:
		b.ready(r)
	case alert == alertLog:
		b.logSource(r)
	case alert == alertVolume:
		b.volume(r)
	case alert == alertJob:
		b.job(r)
	case alert == alertRun:
		b.workflow(r)
	case alert == alertDelivery:
		b.delivery(r)
	}
	if len(b.errs)+countRules(b.out) == before {
		b.bad(r, "the registry owes it the alert %s and no rule was made: cmd/warden/rules.go does not know this kind of row", alert)
	}
}

func countRules(files map[string][]rule) (n int) {
	for _, rs := range files {
		n += len(rs)
	}
	return n
}

// --- who makes the series -----------------------------------------------------

var (
	promStrings  = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'`)
	promBraces   = regexp.MustCompile(`\{[^{}]*\}`)
	promBrackets = regexp.MustCompile(`\[[^\[\]]*\]`)
	promGrouping = regexp.MustCompile(`\b(?:by|without|on|ignoring|group_left|group_right)\s*\([^()]*\)`)
	promIdent    = regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*`)
	promKeywords = []string{"and", "or", "unless", "offset", "bool", "by", "without", "on", "ignoring", "group_left", "group_right", "inf", "nan", "atan2"}
)

// seriesIn returns the series an expression reads, sorted: every name that is
// no function, keyword, label or recorded series. It is the reading of
// scripts/gen-prom-keep-list.py, which keeps what the rules read.
func seriesIn(expr string) []string {
	text := promStrings.ReplaceAllString(expr, " ")
	text = promBraces.ReplaceAllString(text, " ")
	text = promBrackets.ReplaceAllString(text, " ")
	text = promGrouping.ReplaceAllString(text, " ")
	var out []string
	for _, m := range promIdent.FindAllStringIndex(text, -1) {
		name := text[m[0]:m[1]]
		if strings.HasPrefix(strings.TrimLeft(text[m[1]:], " \t\n"), "(") {
			continue // a function or an aggregation
		}
		if m[0] > 0 && (text[m[0]-1] == '.' || (text[m[0]-1] >= '0' && text[m[0]-1] <= '9')) {
			continue // the unit of a number: 5m, 1e3
		}
		if slices.Contains(promKeywords, name) || strings.Contains(name, ":") || slices.Contains(out, name) {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// producers refuses a rule on a series that nothing makes: named nowhere in
// the tree and not on the list of other people's series. Such a rule could
// only ever fire its absent twin. A name on the list that no rule reads any
// more is refused too, so the list stays what is read.
func (b *builder) producers() []error {
	readBy := map[string][]string{}
	for _, p := range sortedPaths(b.out) {
		for _, r := range b.out[p] {
			for _, s := range seriesIn(r.Expr) {
				if !slices.Contains(readBy[s], r.Signal) {
					readBy[s] = append(readBy[s], r.Signal)
				}
			}
		}
	}
	var errs []error
	for _, s := range sortedPaths(readBy) {
		if s == seriesUp || b.t.External[s] || (b.t.Named != nil && b.t.Named(s)) {
			continue
		}
		errs = append(errs, fmt.Errorf("%s: its rule reads %s, which nothing in the tree makes and %s does not name: the rule could never fire for the right reason. Hold it back (rule_held) until its producer is there, or name the producer on that list", strings.Join(readBy[s], ", "), s, externalTxt))
	}
	for _, s := range sortedPaths(b.t.External) {
		if _, ok := readBy[s]; !ok {
			errs = append(errs, fmt.Errorf("%s names %s, which no generated rule reads: take the line out", externalTxt, s))
		}
	}
	return errs
}

// generatorFile is this file: it names the series its rules read, and makes
// none of them.
const generatorFile = "cmd/warden/rules.go"

// scanned are the directories in which a series can be made.
var scanned = []string{"cmd", "pkg", "services", "scripts", "deploy", "config", "configs", "modules", "systemd", "docker", "crates", "ebpf"}

// maxScan bounds one file read for names.
const maxScan = 4 << 20

// producerFile reports whether a file can make a series: a test, a fixture,
// a dashboard, a rule and the registry only read them.
func producerFile(rel string) bool {
	base := path.Base(rel)
	switch {
	case strings.HasSuffix(base, "_test.go"), strings.HasPrefix(base, "test-"), strings.HasPrefix(base, "test_"), strings.HasSuffix(base, "_test.yml"):
		return false
	case strings.HasPrefix(rel, "config/grafana/"), strings.HasPrefix(rel, "config/monitoring/"), rel == generatorFile:
		return false
	case strings.Contains("/"+rel, "/testdata/"), strings.Contains("/"+rel, "/tests/"), strings.Contains(rel, "/prometheus/rules/"):
		return false
	}
	return true
}

// readTree reads what the generator needs of the repository at root.
func readTree(root string) (tree, error) {
	t := tree{Federated: map[string]bool{}, External: map[string]bool{}}
	// Everything is read through the repository's own root: a link in it
	// cannot lead out of it.
	dir, err := os.OpenRoot(root)
	if err != nil {
		return t, err
	}
	defer func() { _ = dir.Close() }()
	repo := dir.FS()
	jobs := func(file string) (map[string]bool, error) {
		raw, err := fs.ReadFile(repo, file)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Scrape []struct {
				Job string `yaml:"job_name"`
			} `yaml:"scrape_configs"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		out := map[string]bool{}
		for _, s := range doc.Scrape {
			out[s.Job] = true
		}
		return out, nil
	}
	own, err := jobs("monitoring/prometheus/prometheus.yml")
	if err != nil {
		return t, err
	}
	theirs, err := jobs("config/victoria/scrape.yml")
	if err != nil {
		return t, err
	}
	for j := range theirs {
		if !own[j] {
			t.Federated[j] = true
		}
	}
	raw, err := fs.ReadFile(repo, externalTxt)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return t, err
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if name, _, _ := strings.Cut(l, "#"); strings.TrimSpace(name) != "" {
			t.External[strings.TrimSpace(name)] = true
		}
	}
	var names map[string]bool
	t.Named = func(series string) bool {
		if names == nil {
			names = namesIn(root)
		}
		return names[series]
	}
	return t, nil
}

// namesIn returns every word of the producer files under root that could be
// the name of a series. A file that cannot be read names nothing: the rule on
// its series is then refused, which says so.
func namesIn(root string) map[string]bool {
	names := map[string]bool{}
	top, err := os.OpenRoot(root)
	if err != nil {
		return names
	}
	defer func() { _ = top.Close() }()
	repo := top.FS()
	for _, dir := range scanned {
		_ = fs.WalkDir(repo, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // a directory that is not there names nothing
			}
			if d.IsDir() {
				if n := d.Name(); n == "node_modules" || n == "target" || n == ".git" {
					return fs.SkipDir
				}
				return nil
			}
			if info, err := d.Info(); err != nil || !info.Mode().IsRegular() || info.Size() > maxScan || !producerFile(p) {
				return nil
			}
			raw, err := fs.ReadFile(repo, p)
			if err != nil {
				return nil // see above
			}
			for start, i := -1, 0; i <= len(raw); i++ {
				word := i < len(raw) && (raw[i] == '_' || raw[i] == ':' || (raw[i] >= 'a' && raw[i] <= 'z') || (raw[i] >= 'A' && raw[i] <= 'Z') || (raw[i] >= '0' && raw[i] <= '9'))
				switch {
				case word && start < 0:
					start = i
				case !word && start >= 0:
					if w := raw[start:i]; bytes.IndexByte(w, '_') > 0 {
						names[string(w)] = true
					}
					start = -1
				}
			}
			return nil
		})
	}
	return names
}

// --- the file ------------------------------------------------------------------

// templateText keeps words that come from the registry out of the alert
// template's reach: Prometheus reads {{ in an annotation as its own.
func templateText(s string) string {
	return strings.ReplaceAll(s, "{{", `{{ "{{" }}`)
}

// The places in a description where the rule's own value goes. They are put
// in after the registry's words are escaped.
const (
	valueAge = "\x00age\x00"
	valueNum = "\x00num\x00"
)

var values = strings.NewReplacer(valueAge, "{{ $value | humanizeDuration }}", valueNum, "{{ $value | humanize }}")

// yamlString writes any string as a YAML scalar in double quotes that reads
// back as itself: a quote and a backslash escaped, and so every control
// character and every line break YAML knows (U+0085, U+2028, U+2029), which
// would otherwise end or fold the scalar. Nothing a string holds can break
// the file.
func yamlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteRune(c)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\t':
			b.WriteString(`\t`)
		case unicode.IsControl(c), c == 0x2028, c == 0x2029, c == 0xFEFF, c == utf8.RuneError:
			fmt.Fprintf(&b, `\u%04X`, c)
		default:
			b.WriteRune(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// plainBlock reports whether an expression can stand in a block scalar as it
// is: printable text and newlines, no line that ends in a space.
func plainBlock(expr string) bool {
	for _, l := range strings.Split(expr, "\n") {
		if l != strings.TrimRight(l, " ") || strings.ContainsFunc(l, func(c rune) bool {
			return unicode.IsControl(c) || c == 0x2028 || c == 0x2029 || c == 0xFEFF || c == utf8.RuneError
		}) {
			return false
		}
	}
	return expr != ""
}

// render writes one rule file. registry is the path it was made from, for
// the file's first lines.
func render(rules []rule, registry string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `# SPDX-License-Identifier: GPL-3.0-or-later
# generated from %s; do not edit.
# Regenerate: go run ./cmd/warden rules, then scripts/gen-prom-keep-list.py.
# One alert a row that a rule can judge, with a twin for the series that is
# not there (ADR-116). Every one is urgency "none"; which ones reach the
# digest is observability/alerting/policy.yaml's promote list. What each
# means: wiki/Expectations.md, "The alerts".
groups:
`, registry)
	group := ""
	for _, r := range rules {
		if r.Group != group {
			every := interval
			if r.Group == groupLogs {
				every = logInterval
			}
			if group != "" {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "  - name: %s\n    interval: %s\n    rules:\n", r.Group, window(every))
			group = r.Group
		}
		fmt.Fprintf(&b, "      - alert: %s\n", r.Alert)
		if plainBlock(r.Expr) {
			b.WriteString("        expr: |\n")
			for _, l := range strings.Split(r.Expr, "\n") {
				fmt.Fprintf(&b, "          %s\n", l)
			}
		} else {
			fmt.Fprintf(&b, "        expr: %s\n", yamlString(r.Expr))
		}
		fmt.Fprintf(&b, "        for: %s\n", r.For)
		fmt.Fprintf(&b, "        labels:\n          severity: warning\n          urgency: %s\n          signal: %s\n          kind: %s\n          host: %s\n          finding: %s\n",
			yamlString(r.Urgency), yamlString(r.Signal), yamlString(r.Kind), yamlString(r.Host), yamlString(r.Finding))
		fmt.Fprintf(&b, "        annotations:\n          summary: %s\n          description: %s\n          runbook_url: %s\n",
			yamlString(r.Summary), yamlString(r.Description), yamlString(r.Runbook))
	}
	return b.Bytes()
}

// renderFile is render. A test puts a writer that garbles in its place, to
// see that what is written is read back before it reaches the disk.
var renderFile = render

// readsBack holds a rendered file to the rules it was made from: it parses,
// and every rule in it says what the generator meant. --check compares bytes
// with what the generator would write, which a file that does not parse
// passes as well as any other.
func readsBack(text []byte, rules []rule) error {
	var doc ruleDoc
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return fmt.Errorf("the generator wrote a rule file that does not parse: %w", err)
	}
	var got []rule
	for _, g := range doc.Groups {
		for _, r := range g.Rules {
			got = append(got, r.rule(g.Name))
		}
	}
	if len(got) != len(rules) {
		return fmt.Errorf("the generator wrote %d rules and its file holds %d", len(rules), len(got))
	}
	for i, r := range rules {
		if d := r.differs(got[i]); d != "" {
			return fmt.Errorf("the generator wrote a rule file whose %s of %s (%s) for %s does not read back as meant", d, r.Alert, r.Finding, r.Signal)
		}
	}
	return nil
}

// firstCountRe is increase() of one selector over one window, and nothing
// else: no offset, no @, no subquery.
var firstCountRe = regexp.MustCompile(`increase\(\s*([a-zA-Z_:][a-zA-Z0-9_:]*(?:\{(?:[^{}"]|"(?:[^"\\]|\\.)*")*\})?)\s*\[\s*([0-9]+[smhdw])\s*\]\s*\)`)

// firstCount rewrites increase(X[w]) in a row's expression so that a
// counter's first count is a rise. increase() needs two samples: a series
// born at 1 is no rise to it, and a program that makes a counter at its first
// event (the mailer, Vector) is not seen until its second. The rise is the
// last value of the window less the last value of the window before it; where
// there is no window before, nothing is taken off, and where the counter
// began again and stands lower, its whole value is the rise, never a negative
// one. A counter that began again and has reached its old value or passed it
// has too much taken off; increase() sees the fall in between, so a series
// counts by it where it says more, and only there: of a series born at 1 it
// says less. An increase() of any other shape is refused: it would stay blind.
func firstCount(expr string) (string, error) {
	if strings.Contains(promStrings.ReplaceAllString(firstCountRe.ReplaceAllString(expr, ""), ""), "increase") {
		return "", errors.New("its expression holds an increase() that is not of one selector over one window (an offset, an @ or a subquery): such a rule does not see a counter's first count; write increase(series[window])")
	}
	const rise = "((last_over_time($1[$2]) - last_over_time($1[$2] offset $2) >= 0) or last_over_time($1[$2]))"
	return firstCountRe.ReplaceAllString(expr, "((increase($1[$2]) > "+rise+") or "+rise+")"), nil
}

// ruleDoc is a rule file read back.
type ruleDoc struct {
	Groups []struct {
		Name     string     `yaml:"name"`
		Interval string     `yaml:"interval"`
		Rules    []ruleYAML `yaml:"rules"`
	} `yaml:"groups"`
}

type ruleYAML struct {
	Alert       string            `yaml:"alert"`
	Expr        string            `yaml:"expr"`
	For         string            `yaml:"for"`
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations"`
}

func (r ruleYAML) rule(group string) rule {
	return rule{
		Group: group, Alert: r.Alert, Signal: r.Labels["signal"], Kind: r.Labels["kind"], Host: r.Labels["host"],
		Finding: r.Labels["finding"], Urgency: r.Labels["urgency"], Expr: strings.TrimSpace(r.Expr), For: r.For,
		Summary: r.Annotations["summary"], Description: r.Annotations["description"], Runbook: r.Annotations["runbook_url"],
	}
}

// stale says how a file on disk differs from what the registry gives now,
// naming the rows; nothing when it is current.
func stale(file string, have []byte, want []rule, registry string) []string {
	text := renderFile(want, registry)
	if bytes.Equal(have, text) {
		return nil
	}
	key := func(r rule) string { return r.Alert + " " + r.Signal + " " + r.Finding }
	var doc ruleDoc
	if err := yaml.Unmarshal(have, &doc); err != nil {
		return []string{fmt.Sprintf("%s: %v", file, err)}
	}
	on := map[string]rule{}
	for _, g := range doc.Groups {
		for _, r := range g.Rules {
			on[key(r.rule(g.Name))] = r.rule(g.Name)
		}
	}
	var out []string
	for _, r := range want {
		h, ok := on[key(r)]
		delete(on, key(r))
		switch d := r.differs(h); {
		case !ok:
			out = append(out, fmt.Sprintf("%s: no rule %s (%s) for %s", file, r.Alert, r.Finding, r.Signal))
		case d != "":
			out = append(out, fmt.Sprintf("%s: the %s of %s (%s) for %s is not the registry's", file, d, r.Alert, r.Finding, r.Signal))
		}
	}
	for _, k := range sortedPaths(on) {
		out = append(out, fmt.Sprintf("%s: a rule %s (%s) for %s that the registry does not give", file, on[k].Alert, on[k].Finding, on[k].Signal))
	}
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("%s: not what the generator writes (its head, its order or a comment was changed)", file))
	}
	return out
}

func runRules(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("warden rules", flag.ContinueOnError)
	root := fl.String("root", ".", "the repository")
	registry := fl.String("registry", os.Getenv("WARDEN_REGISTRY"), "the registry (env WARDEN_REGISTRY; default config/monitoring/expectations.yaml under --root)")
	sources := fl.String("log-sources", os.Getenv("WARDEN_LOG_SOURCES"), "the log sources, in place of the registry's include (env WARDEN_LOG_SOURCES)")
	check := fl.Bool("check", false, "write nothing; exit 1 when a rule file is not what the registry gives, naming the rows")
	exprs := fl.Bool("exprs", false, "write nothing; print signal<TAB>expression, one line a rule")
	o := defaultOptions()
	retention := fl.String("retention", envOr("WARDEN_RULES_RETENTION", window(o.Retention)), "how long Prometheus keeps a series; a rule that would read further back is refused (env WARDEN_RULES_RETENTION)")
	fl.StringVar(&o.NodeJob, "node-job", envOr("WARDEN_RULES_NODE_JOB", o.NodeJob), "the node exporter's scrape job: its boot time says when a host was up (env WARDEN_RULES_NODE_JOB)")
	fl.StringVar(&o.StackJob, "stack-job", envOr("WARDEN_RULES_STACK_JOB", o.StackJob), "the scrape job of the Prometheus that evaluates the rules: a grace counts from its start (env WARDEN_RULES_STACK_JOB)")
	fl.StringVar(&o.LogJob, "log-job", envOr("WARDEN_RULES_LOG_JOB", o.LogJob), "the scrape job of the program that counts log lines (env WARDEN_RULES_LOG_JOB)")
	s := cmdline.Spec{
		Name:     "warden rules",
		Purpose:  "Write the Prometheus rules of the registry: one alert a row that a rule can judge.",
		Examples: []string{"warden rules", "warden rules --check", "warden rules --exprs"},
		Details:  "Writes " + rulesFile + " and, for a module's rows, " + fmt.Sprintf(moduleRules, "<name>") + ".\nExit codes: 0 done, 1 the registry does not hold or a file is stale, 2 usage.",
	}
	if code, exit := cmdline.ParseSet(fl, s, args, stdout, stderr); exit {
		return code
	}
	if *check && *exprs {
		return cmdline.ReportUsageError(stderr, s, "one of --check and --exprs")
	}
	d, err := expectations.ParseWindow(*retention)
	if err != nil {
		return cmdline.ReportUsageError(stderr, s, "--retention: %v", err)
	}
	o.Retention = d
	rel := filepath.ToSlash(filepath.Join("config", "monitoring", "expectations.yaml"))
	if *registry == "" {
		*registry = filepath.Join(*root, filepath.FromSlash(rel))
	} else {
		rel = filepath.ToSlash(*registry)
	}
	fail := func(errs ...error) int {
		for _, e := range errs {
			_, _ = fmt.Fprintln(stderr, "warden:", e)
		}
		return 1
	}
	f, err := expectations.Load(*registry, expectations.Options{Root: *root, LogSources: *sources})
	if err != nil {
		return fail(err)
	}
	t, err := readTree(*root)
	if err != nil {
		return fail(err)
	}
	b, errs := build(f, t, o)
	if len(errs) > 0 {
		return fail(errs...)
	}
	files := b.out
	if *exprs {
		for _, p := range sortedPaths(files) {
			for _, r := range files[p] {
				_, _ = fmt.Fprintf(stdout, "%s\t%s\n", r.Signal, strings.Join(strings.Fields(r.Expr), " "))
			}
		}
		return 0
	}
	// A module's file that no row asks for any more would still be loaded.
	left, _ := filepath.Glob(filepath.Join(*root, filepath.FromSlash(fmt.Sprintf(moduleRules, "*"))))
	if _, ok := files[rulesFile]; !ok {
		files[rulesFile] = nil
	}
	var old []string
	for _, p := range left {
		if r, err := filepath.Rel(*root, p); err == nil && files[filepath.ToSlash(r)] == nil {
			old = append(old, filepath.ToSlash(r))
		}
	}
	for _, p := range sortedPaths(files) {
		if err := readsBack(renderFile(files[p], rel), files[p]); err != nil {
			return fail(fmt.Errorf("%s: %w", p, err))
		}
	}
	// Each rule file has its test beside it, made from the same rows.
	tests := map[string][]byte{}
	for _, p := range sortedPaths(files) {
		if len(files[p]) == 0 {
			continue
		}
		text, err := renderTest(p, files[p], b.there[p], b.always[p], rel)
		if err != nil {
			return fail(err)
		}
		tests[ruleTestFile(p)] = text
	}
	dir, err := os.OpenRoot(*root)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = dir.Close() }()
	if *check {
		var out []string
		for _, p := range sortedPaths(files) {
			have, err := fs.ReadFile(dir.FS(), p)
			if err != nil {
				out = append(out, fmt.Sprintf("%s: %v", p, err))
				continue
			}
			out = append(out, stale(p, have, files[p], rel)...)
		}
		for _, p := range sortedPaths(tests) {
			have, err := fs.ReadFile(dir.FS(), p)
			if err != nil {
				out = append(out, fmt.Sprintf("%s: %v", p, err))
			} else if !bytes.Equal(have, tests[p]) {
				out = append(out, fmt.Sprintf("%s: not the test the registry gives for its rule file", p))
			}
		}
		for _, p := range old {
			out = append(out, fmt.Sprintf("%s: no row of the registry asks for this file any more", p))
		}
		if len(out) > 0 {
			for _, l := range out {
				_, _ = fmt.Fprintln(stderr, "warden:", l)
			}
			_, _ = fmt.Fprintln(stderr, "warden: stale: run go run ./cmd/warden rules, then scripts/gen-prom-keep-list.py")
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "warden: %d rules in %d files are what the registry gives\n", countRules(files), len(files))
		return 0
	}
	for _, p := range sortedPaths(files) {
		if err := writeIn(dir, p, renderFile(files[p], rel)); err != nil {
			return fail(err)
		}
	}
	for _, p := range sortedPaths(tests) {
		if err := dir.MkdirAll(path.Dir(p), 0o750); err != nil {
			return fail(err)
		}
		if err := writeIn(dir, p, tests[p]); err != nil {
			return fail(err)
		}
	}
	for _, p := range old {
		if err := dir.Remove(p); err != nil {
			return fail(err)
		}
		if err := dir.Remove(ruleTestFile(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fail(err)
		}
	}
	_, _ = fmt.Fprintf(stdout, "warden: %d rules in %d files; held back: %d rows\n", countRules(files), len(files), len(f.RuleHeld()))
	return 0
}

// ruleFileMode lets Prometheus read a rule file in its container, where it
// runs under an account of its own.
const ruleFileMode = 0o644

// writeIn replaces a file of the repository, never one a link leads to
// outside it.
func writeIn(dir *os.Root, name string, text []byte) error {
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, ruleFileMode)
	if err != nil {
		return err
	}
	if _, err := f.Write(text); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

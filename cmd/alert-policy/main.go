// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// alert-policy renders observability/alerting/policy.yaml (ADR-100) into the
// Prometheus SLO rules and the Alertmanager routing, and checks that every
// hand-written alert rule is urgency "none": only an SLO burning its error
// budget may notify anyone.
//
//	go run ./cmd/alert-policy           # write the generated files
//	go run ./cmd/alert-policy --check   # fail if they are stale or the policy is invalid
//	go run ./cmd/alert-policy -runbooks # fail unless every alert's runbook_url names a repo file
//	go run ./cmd/alert-policy -sync-well  # write the SLOs into the Well's slo_definitions (WELL_DB set)
//
// With WELL_DB set, --check also fails when slo_definitions differs from
// the policy (well.go).
package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/expectations"
	"unheaded/pkg/ports"
	"unheaded/pkg/repolink"
	"unheaded/pkg/sloguard"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
)

const (
	policyPath = "observability/alerting/policy.yaml"
	rulesDir   = "monitoring/prometheus/rules"
	// moduleRulesGlob is every optional module's hand-written rules
	// (ADR-149): checked like the platform's, loaded only while on.
	moduleRulesGlob = "modules/*/prometheus/rules/*.yml"
	sloRules        = "monitoring/prometheus/rules/slo.yml"
	amConfig        = "monitoring/alertmanager/alertmanager.yml"
	repoBlob        = repolink.BlobBase
	runbookURL      = repoBlob + "runbooks/observe/slo-error-budget-burn.yaml"
	// registryPath holds defaults.planned_stop_max, the longest planned-stop
	// mark; plannedSeries is the mark.
	registryPath  = "config/monitoring/expectations.yaml"
	plannedSeries = "unheaded_planned_stop_until_timestamp_seconds"
)

// Policy is observability/alerting/policy.yaml.
type Policy struct {
	Mailer struct {
		Mode       string `yaml:"mode"`
		MaxPerDay  int    `yaml:"max_per_day"`
		MaxPerHour int    `yaml:"max_per_hour"`
		DigestAt   string `yaml:"digest_at"`
		Timezone   string `yaml:"timezone"`
		// RunDays raises the caps on listed dates (ADR-147 decision 2). The
		// mailer alone reads it; the generated files do not change with it.
		RunDays *struct {
			MaxPerDay  int      `yaml:"max_per_day"`
			MaxPerHour int      `yaml:"max_per_hour"`
			Dates      []string `yaml:"dates"`
		} `yaml:"run_days,omitempty"`
		// Delivery and Immediate (Stevie, 2026-11-17): digest makes the daily
		// digest the only mail; Immediate names the promoted pages mailed at
		// once anyway. The mailer alone acts on them.
		Delivery  string   `yaml:"delivery,omitempty"`
		Immediate []string `yaml:"immediate,omitempty"`
		// ImmediateGroupWait and ImmediateGroupInterval shape the route the
		// immediate pages share (ADR-153 R5): how long a burst gathers into
		// one mail, and how long until the next. Defaults 10s and 1m.
		ImmediateGroupWait     string `yaml:"immediate_group_wait,omitempty"`
		ImmediateGroupInterval string `yaml:"immediate_group_interval,omitempty"`
		// ImmediateKeyLabels and ImmediateKeyWindow (ADR-154 D8, Kingdom
		// audit KA-10, Stevie 2026-12-07): the mailer tells one immediate
		// page from another by these labels as well as its name (a second
		// decoy touched while the first fires is news), and mails one key
		// at most once per window. The mailer alone acts on them.
		ImmediateKeyLabels []string `yaml:"immediate_key_labels,omitempty"`
		ImmediateKeyWindow string   `yaml:"immediate_key_window,omitempty"`
		// WebhookTokenFile is where Alertmanager reads its bearer token for
		// the mailer, inside its own container (Kingdom audit 2026-12-02,
		// KA-05). The mailer reads its copy from WEBHOOK_TOKEN_FILE. Empty:
		// the webhooks carry no token.
		WebhookTokenFile string `yaml:"webhook_token_file,omitempty"`
		// StandbyDelay (S-MONITOR-MONITORS D15, cmd/alert-mailer/standby.go):
		// with two mailers, how long after digest_at the standby's digest
		// waits; the primary gives the day up after half of it. The mailer
		// alone reads it.
		StandbyDelay string `yaml:"standby_delay,omitempty"`
		// ImmediatePastCap (review 2026-12-25, M1): how many mails of the
		// immediate list may go past a spent cap in one day, counted apart
		// from all other mail. Absent: 4. The mailer alone reads it.
		ImmediatePastCap *whole `yaml:"immediate_past_cap,omitempty"`
		// DailyLine (ADR-116 R8, cmd/alert-mailer/line.go): when-open puts the
		// line about the expected signals into a digest that goes anyway,
		// always sends the digest every day. Absent: when-open. The mailer alone
		// reads it.
		DailyLine string `yaml:"daily_line,omitempty"`
		// KnownGapsOn: the weekday whose digest names the logs known not to
		// arrive cause by cause; the others say their number. Absent: monday.
		KnownGapsOn string `yaml:"known_gaps_on,omitempty"`
	} `yaml:"mailer"`
	Page struct {
		GroupWait      string `yaml:"group_wait"`
		GroupInterval  string `yaml:"group_interval"`
		RepeatInterval string `yaml:"repeat_interval"`
	} `yaml:"page"`
	// Pipeline is the alert path's own receipt (ADR-116 R4, ADR-147 stage
	// 1): with SilentAfter set, AlertPipelineHeartbeat goes to the mailer
	// every 5 minutes and the mailer mails when none has come for that long.
	Pipeline struct {
		SilentAfter string `yaml:"silent_after"`
	} `yaml:"pipeline"`
	// Boot is the mailer's boot line (decision pack 2026-11-18 row 22,
	// cmd/alert-mailer/boot.go): StateMaxAge is how old host_state.prom may
	// be and still give the line the stack's state now. The mailer alone
	// reads it; the generated files do not change with it.
	Boot struct {
		StateMaxAge string `yaml:"state_max_age,omitempty"`
	} `yaml:"boot,omitempty"`
	// Beat is how a mailer judges a host by its warden's beats (ADR-116 R3,
	// cmd/alert-mailer/beat.go): SilentAfter is how long with no beat makes a
	// host silent, PlannedMax how long a host that said goodbye at a shutdown
	// is away and not silent, Immediate whether the loss of the alert path is
	// mailed at once: by a standby when the primary's host is silent or its
	// mailer does not answer, by the mailer that takes the alerts when its
	// Alertmanager is silent. The mailer alone reads it; the generated files
	// do not change with it.
	Beat struct {
		SilentAfter string `yaml:"silent_after,omitempty"`
		PlannedMax  string `yaml:"planned_max,omitempty"`
		Immediate   bool   `yaml:"immediate,omitempty"`
	} `yaml:"beat,omitempty"`
	// PlannedStop.ProbeMax: the alert-route compliance probe passes a link
	// that is down under a planned-stop mark ending within this long
	// (Stevie, 2026-11-22). compliance-evidence alone reads it
	// (collect.PlannedStopMax, the same bounds); no regeneration.
	PlannedStop struct {
		ProbeMax string `yaml:"probe_max,omitempty"`
	} `yaml:"planned_stop,omitempty"`
	// StartGrace: every SLO's minute counts as good while Prometheus has
	// judged for less than about this long (startTerm). Empty: a start of
	// the stack counts as an outage of everything in it.
	StartGrace string `yaml:"start_grace,omitempty"`
	// Canary is the delivery canary (canary.go): its rule is generated.
	Canary  Canary      `yaml:"canary,omitempty"`
	Promote []Promotion `yaml:"promote"`
	Window  string      `yaml:"window"`
	SLOs    []SLO       `yaml:"slos"`
}

// Promotion lets one hand-written (urgency none) alert notify anyway.
type Promotion struct {
	Alert   string `yaml:"alert"`
	Urgency string `yaml:"urgency"`
	Reason  string `yaml:"reason"`
	// NeverQuiet (S-POSTERN-GATE Phase 7): this one is a page and takes no
	// snooze. No maintenance silence reaches a promoted alert, whose urgency
	// label is "none", so with it nothing that announces work quiets one.
	NeverQuiet bool `yaml:"never_quiet,omitempty"`
	Snooze     `yaml:",inline"`
}

// Snooze mutes an item's alerts in Alertmanager through the end of
// SnoozeUntil (MM-DD-YYYY) in mailer.timezone (Stevie, 2026-11-22). Absent:
// no snooze. A past date is inactive. snooze.go renders it.
type Snooze struct {
	SnoozeUntil  string `yaml:"snooze_until,omitempty"`
	SnoozeReason string `yaml:"snooze_reason,omitempty"`
}

// SLO is one objective with a time-based SLI.
type SLO struct {
	Name        string  `yaml:"name"`
	Service     string  `yaml:"service"`
	Description string  `yaml:"description"`
	Objective   float64 `yaml:"objective"`
	Page        bool    `yaml:"page"`
	// Good may read $planned_<host>: 1 while a planned-stop mark of that host
	// for this SLO or for all runs, else 0.
	Good string `yaml:"good"`
	// Hosts are those whose planned-stop marks excuse the whole SLO: a mark
	// of any other host excuses nothing. Empty only where Good itself says
	// what each host's mark excuses.
	Hosts  []string `yaml:"hosts,omitempty"`
	Checks string   `yaml:"checks"`
	// Runbook is optional: a runbooks/<area>/<name>.yaml for this SLO's burn
	// alerts. Without it they link the shared slo-error-budget-burn runbook.
	Runbook string `yaml:"runbook,omitempty"`
	// Notify false records the SLO (slo:good, the budget) and renders no
	// ErrorBudgetBurn tiers, so it notifies nobody (ADR-147 decision 4).
	// Absent means true.
	Notify *bool `yaml:"notify,omitempty"`
	Snooze `yaml:",inline"`
}

// notifies reports whether the SLO renders burn alerts.
func (s SLO) notifies() bool { return s.Notify == nil || *s.Notify }

// tier is one multi-window burn-rate alert (SRE Workbook table 5-8).
type tier struct {
	name, long, short string
	burn              float64
	pages             bool // page urgency when the SLO pages; ticket otherwise
}

var tiers = []tier{
	{"fast", "1h", "5m", 14.4, true},
	{"medium", "6h", "30m", 6, true},
	{"slow", "1d", "2h", 3, false},
	{"steady", "3d", "6h", 1, false},
}

// windows are every range the tiers read, recorded once for all SLOs.
var windows = []string{"5m", "30m", "1h", "2h", "6h", "1d", "3d"}

var (
	nameRE       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	durationRE   = regexp.MustCompile(`^[0-9]+[smhdw]$`)
	clockRE      = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	runbookRE    = regexp.MustCompile(`^runbooks/[a-z]+/[a-z0-9][a-z0-9-]*\.yaml$`)
	startGraceRE = regexp.MustCompile(`^[0-9]+m$`)
	probeMaxRE   = regexp.MustCompile(`^[0-9]+[mh]$`)                  // collect.PlannedStopMax reads it with the same rule
	promLabelRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`) // a Prometheus label name (the mailer uses alertNameRE, the same rule)
)

func loadPolicy(path string) (*Policy, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- repo file
	if err != nil {
		return nil, err
	}
	var p Policy
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// What a second document says would be in no rule and no route.
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: more than one YAML document", path)
	}
	return &p, nil
}

// validate returns every problem, not just the first.
func (p *Policy) validate() []error {
	var errs []error
	bad := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }

	if f := p.Mailer.WebhookTokenFile; f != "" && (!strings.HasPrefix(f, "/") || filepath.Clean(f) != f) {
		bad("mailer.webhook_token_file %q: want an absolute, clean path inside Alertmanager's container", f)
	}
	switch p.Mailer.Mode {
	case "dry-run", "send":
	default:
		bad("mailer.mode %q: want dry-run or send", p.Mailer.Mode)
	}
	if p.Mailer.MaxPerDay < 1 || p.Mailer.MaxPerDay > 50 {
		bad("mailer.max_per_day %d: want 1..50 (the point is a handful)", p.Mailer.MaxPerDay)
	}
	if p.Mailer.MaxPerHour < 1 || p.Mailer.MaxPerHour > p.Mailer.MaxPerDay {
		bad("mailer.max_per_hour %d: want 1..max_per_day", p.Mailer.MaxPerHour)
	}
	// Same rules as cmd/alert-mailer's loadRunDays.
	if rd := p.Mailer.RunDays; rd != nil {
		if rd.MaxPerDay < 1 || rd.MaxPerDay > 50 {
			bad("mailer.run_days.max_per_day %d: want 1..50", rd.MaxPerDay)
		} else if rd.MaxPerDay < p.Mailer.MaxPerDay {
			bad("mailer.run_days.max_per_day %d: want at least mailer.max_per_day (%d)", rd.MaxPerDay, p.Mailer.MaxPerDay)
		}
		if rd.MaxPerHour < 1 || rd.MaxPerHour > rd.MaxPerDay {
			bad("mailer.run_days.max_per_hour %d: want 1..run_days.max_per_day", rd.MaxPerHour)
		} else if rd.MaxPerHour < p.Mailer.MaxPerHour {
			bad("mailer.run_days.max_per_hour %d: want at least mailer.max_per_hour (%d)", rd.MaxPerHour, p.Mailer.MaxPerHour)
		}
		for _, d := range rd.Dates {
			if _, err := time.Parse("2006-01-02", d); err != nil {
				bad("mailer.run_days.dates %q: want YYYY-MM-DD", d)
			}
		}
	}
	// The same rule as loadSettings in cmd/alert-mailer; the page check is
	// here only, where the promotions are known.
	switch p.Mailer.Delivery {
	case "", "immediate", "digest":
	default:
		bad("mailer.delivery %q: want digest or immediate", p.Mailer.Delivery)
	}
	for _, n := range p.Mailer.Immediate {
		paged := false
		for _, pr := range p.Promote {
			paged = paged || (pr.Alert == n && pr.Urgency == "page")
		}
		if !paged {
			bad("mailer.immediate: %s is not promoted with urgency page, so it never reaches the mailer as one (add it under promote: first)", n)
		}
	}
	for _, w := range []struct{ key, v string }{{"immediate_group_wait", p.Mailer.ImmediateGroupWait}, {"immediate_group_interval", p.Mailer.ImmediateGroupInterval}} {
		if w.v == "" {
			continue
		}
		if d, err := time.ParseDuration(w.v); err != nil || d < time.Second || d > 10*time.Minute {
			bad("mailer.%s %q: want 1s to 10m", w.key, w.v)
		}
	}
	// The same rules as loadSettings in cmd/alert-mailer.
	for _, l := range p.Mailer.ImmediateKeyLabels {
		if !promLabelRE.MatchString(l) || l == "alertname" {
			bad("mailer.immediate_key_labels %q: want a label name other than alertname", l)
		}
	}
	if v := p.Mailer.ImmediateKeyWindow; v != "" {
		if d, err := time.ParseDuration(v); err != nil || d < time.Minute || d > 24*time.Hour {
			bad("mailer.immediate_key_window %q: want 1m to 24h", v)
		}
	}
	if !clockRE.MatchString(p.Mailer.DigestAt) {
		bad("mailer.digest_at %q: want HH:MM", p.Mailer.DigestAt)
	}
	if _, err := time.LoadLocation(p.Mailer.Timezone); err != nil || p.Mailer.Timezone == "" {
		bad("mailer.timezone %q: not an IANA zone", p.Mailer.Timezone)
	}
	for k, v := range map[string]string{"page.group_wait": p.Page.GroupWait, "page.group_interval": p.Page.GroupInterval, "page.repeat_interval": p.Page.RepeatInterval, "window": p.Window} {
		if !durationRE.MatchString(v) {
			bad("%s %q: want a duration like 5m, 12h, 28d", k, v)
		}
	}
	seen := map[string]bool{}
	for i, s := range p.SLOs {
		where := fmt.Sprintf("slos[%d] %q", i, s.Name)
		if !nameRE.MatchString(s.Name) {
			bad("%s: name must match %s", where, nameRE)
		}
		if seen[s.Name] {
			bad("%s: duplicate name", where)
		}
		seen[s.Name] = true
		if s.Service == "" || s.Description == "" || s.Checks == "" || strings.TrimSpace(s.Good) == "" {
			bad("%s: service, description, good and checks are all required", where)
		}
		if len(s.Hosts) == 0 && !plannedMacroRE.MatchString(s.Good) {
			bad("%s: hosts: name the hosts whose planned stop excuses it, or read $planned_<host> in good", where)
		}
		if left := plannedMacroRE.ReplaceAllString(s.Good, ""); strings.Contains(left, "$") {
			bad("%s: good: $ stands only before planned_<host>", where)
		}
		// Below 14.4x(1-objective) >= 1 the fast tier could never fire.
		if s.Objective < 95 || s.Objective >= 100 {
			bad("%s: objective %v: want 95 <= objective < 100", where, s.Objective)
		}
		// The Well stores the fraction as numeric(6,4) (db/migrations/040).
		if math.Abs(s.Objective*100-math.Round(s.Objective*100)) > 1e-9 {
			bad("%s: objective %v: at most two decimals", where, s.Objective)
		}
		if s.Runbook != "" && !runbookRE.MatchString(s.Runbook) {
			bad("%s: runbook %q: want runbooks/<area>/<name>.yaml", where, s.Runbook)
		}
		p.validateSnooze(where, s.Snooze, bad)
		for _, t := range []string{s.Description, s.Checks, s.Service} {
			if strings.Contains(t, "{{") || strings.Contains(t, "}}") {
				bad("%s: text may not contain {{ or }} (it goes into an alert template)", where)
			}
		}
	}
	if v := p.Pipeline.SilentAfter; v != "" {
		if d, err := parsePromDuration(v); err != nil || d < 10*time.Minute {
			bad("pipeline.silent_after %q: want a duration of at least 10m (two missed 5-minute receipts)", v)
		}
	}
	if v := p.Boot.StateMaxAge; v != "" {
		if d, err := parsePromDuration(v); err != nil || d < time.Minute {
			bad("boot.state_max_age %q: want a duration of at least 1m (host_state.prom is written every 30 s)", v)
		}
	}
	// The same rules as loadSettings in cmd/alert-mailer. A window of
	// nothing is refused: a host silent after 0s is silent between any two
	// beats, and a standby that waits 0s writes while the primary does.
	if v := p.Beat.SilentAfter; v != "" {
		if d, err := parsePromDuration(v); err != nil || d < 2*time.Minute || d > 24*time.Hour {
			bad("beat.silent_after %q: want a duration from 2m to 24h (two beats of two minutes can be missed)", v)
		}
	}
	if v := p.Beat.PlannedMax; v != "" {
		if d, err := parsePromDuration(v); err != nil || d < time.Hour || d > 7*24*time.Hour {
			bad("beat.planned_max %q: want a duration from 1h to 7d (past it a host that was shut down in order and did not come back is mailed as silent)", v)
		}
	}
	silent, planned := 10*time.Minute, 24*time.Hour // the mailer's defaults
	if d, err := parsePromDuration(p.Beat.SilentAfter); err == nil {
		silent = d
	}
	if d, err := parsePromDuration(p.Beat.PlannedMax); err == nil {
		planned = d
	}
	if planned < silent {
		bad("beat.planned_max %s is under beat.silent_after %s: a host that was shut down would read as in order between the two", planned, silent)
	}
	if v := p.Mailer.StandbyDelay; v != "" {
		if d, err := parsePromDuration(v); err != nil || d < 10*time.Minute || d > 6*time.Hour {
			bad("mailer.standby_delay %q: want a duration from 10m to 6h (half of it is the primary's time, and must cover a beat and the hosts' clock difference)", v)
		}
	}
	if v := p.Mailer.ImmediatePastCap; v != nil && (*v < 0 || *v > 10) {
		bad("mailer.immediate_past_cap %d: want 0 to 10 (it is a way past the cap for an intrusion mail, and stays small)", *v)
	}
	switch p.Mailer.DailyLine {
	case "", "when-open", "always":
	default:
		bad("mailer.daily_line %q: want when-open or always", p.Mailer.DailyLine)
	}
	switch p.Mailer.KnownGapsOn {
	case "", "daily", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday":
	default:
		bad("mailer.known_gaps_on %q: want a weekday in lower case, or daily", p.Mailer.KnownGapsOn)
	}
	p.validateCanary(time.Now(), bad)
	if v := p.PlannedStop.ProbeMax; v != "" {
		if d, err := time.ParseDuration(v); !probeMaxRE.MatchString(v) || err != nil || d < time.Minute || d > 24*time.Hour {
			bad("planned_stop.probe_max %q: want <n>m or <n>h, 1m to 24h (past a day a stack stopped for days reads as planned)", v)
		}
	}
	if v := p.StartGrace; v != "" {
		if d, err := time.ParseDuration(v); !startGraceRE.MatchString(v) || err != nil || d < 5*time.Minute || d > time.Hour {
			bad("start_grace %q: want <n>m, 5m to 60m (past an hour an outage since the start goes unsaid)", v)
		}
	}
	if len(p.SLOs) == 0 {
		bad("no slos: nothing could ever notify")
	}
	for i, pr := range p.Promote {
		if pr.Urgency != "page" && pr.Urgency != "ticket" {
			bad("promote[%d] %q: urgency %q: want page or ticket", i, pr.Alert, pr.Urgency)
		}
		if strings.TrimSpace(pr.Reason) == "" {
			bad("promote[%d] %q: a reason is required", i, pr.Alert)
		}
		p.validateSnooze(fmt.Sprintf("promote[%d] %q", i, pr.Alert), pr.Snooze, bad)
		if pr.NeverQuiet && (pr.Urgency != "page" || pr.Snooze != (Snooze{})) {
			bad("promote[%d] %q: never_quiet: want urgency page and no snooze", i, pr.Alert)
		}
	}
	return errs
}

// parsePromDuration reads a duration in durationRE's form (5m, 12h, 2d, 1w).
func parsePromDuration(v string) (time.Duration, error) {
	if !durationRE.MatchString(v) {
		return 0, fmt.Errorf("%q: not a duration", v)
	}
	n, err := strconv.Atoi(v[:len(v)-1])
	if err != nil {
		return 0, err
	}
	unit := map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[v[len(v)-1]]
	return time.Duration(n) * unit, nil
}

func budget(s SLO) float64 { return (100 - s.Objective) / 100 }

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// --- Prometheus rules --------------------------------------------------------

// whole is a whole number: yaml.v3 puts 2.5 into an int as 2.
type whole int

func (w *whole) UnmarshalYAML(n *yaml.Node) error {
	if n.Tag != "!!int" {
		return fmt.Errorf("line %d: %q is not a whole number", n.Line, n.Value)
	}
	return n.Decode((*int)(w))
}

type ruleFile struct {
	Groups []ruleGroup `yaml:"groups"`
}

type ruleGroup struct {
	Name     string `yaml:"name"`
	Interval string `yaml:"interval,omitempty"`
	Rules    []rule `yaml:"rules"`
}

type rule struct {
	Record      string            `yaml:"record,omitempty"`
	Alert       string            `yaml:"alert,omitempty"`
	Expr        string            `yaml:"expr"`
	For         string            `yaml:"for,omitempty"`
	Labels      map[string]string `yaml:"labels,omitempty"`
	Annotations map[string]string `yaml:"annotations,omitempty"`
}

// startRecord counts the minutes this rule group has run. It is the group's
// first rule, so every rule after it reads this minute's too.
const startRecord = sloguard.Evaluated

// startTerm is what start_grace adds to every slo:good: 1 while the group has
// run for fewer than all but two of the last start_grace minutes. Not
// Prometheus' own start time: at the first evaluation nothing has been
// scraped, that time included, and that one minute, with every target
// missing, was the whole of a five-minute window: it paged on three starts of
// west in 30 days with nothing wrong. Two minutes less than the window: one
// late evaluation in a running Prometheus must not open the grace again.
func startTerm(grace string) string {
	d, err := time.ParseDuration(grace)
	if err != nil {
		return ""
	}
	return fmt.Sprintf(" + (count_over_time(%s[%s]) < bool %d)", startRecord, grace, sloguard.StartEvaluations(d))
}

// longestPlannedStop reads how long a planned-stop mark may be: the value
// planned-stop.sh and the rules made from the registry go by.
// It also refuses an SLO that names a host the registry does not have: that
// host's marks would never come, and a planned stop would burn the budget.
func longestPlannedStop(root string, p *Policy) (time.Duration, error) {
	f, err := expectations.Load(filepath.Join(root, registryPath), expectations.Options{LogSources: filepath.Join(root, "config/logging/sources.yaml")})
	if err != nil {
		return 0, err
	}
	for _, s := range p.SLOs {
		for _, h := range s.markHosts() {
			if _, ok := f.Hosts[h]; !ok {
				return 0, fmt.Errorf("slo %s: host %q is not in %s", s.Name, h, registryPath)
			}
		}
	}
	return f.Defaults.LongestPlannedStop(), nil
}

var plannedMacroRE = regexp.MustCompile(`\$planned_([a-z0-9]+)\b`)

// markHosts is every host whose marks the SLO reads.
func (s SLO) markHosts() []string {
	hosts := slices.Clone(s.Hosts)
	for _, m := range plannedMacroRE.FindAllStringSubmatch(s.Good, -1) {
		hosts = append(hosts, m[1])
	}
	return hosts
}

// marked is 1 while a mark of one of these hosts for the SLO or for all runs,
// if it is no longer than one may be, else 0. The host is huginn's label.
func (s SLO) marked(longest time.Duration, hosts ...string) string {
	return fmt.Sprintf(`((max(%s{host=~%q,scope=~"all|%s"}%s) > bool time()) or on() vector(0))`,
		plannedSeries, strings.Join(hosts, "|"), s.Name, markBound(longest))
}

// goodExpr is slo:good before the start's grace.
func (s SLO) goodExpr(longest time.Duration) string {
	good := plannedMacroRE.ReplaceAllStringFunc(oneLine(s.Good), func(m string) string {
		return s.marked(longest, strings.TrimPrefix(m, "$planned_"))
	})
	good = "((" + good + ") or on() vector(0))"
	if len(s.Hosts) > 0 {
		good += " + " + s.marked(longest, s.Hosts...)
	}
	return good
}

// markBound is what a rule adds to the mark's series: one that ends later than
// the longest mark there may be was not written by planned-stop.sh (a file
// edited by hand, a wrong clock) and excuses nothing.
func markBound(longest time.Duration) string {
	return fmt.Sprintf(" <= time() + %d", int64(longest/time.Second))
}

func renderRules(p *Policy, longest time.Duration) ([]byte, error) {
	var sli, budgetG, alerts ruleGroup
	start := startTerm(p.StartGrace)
	if start != "" {
		sli.Rules = append(sli.Rules, rule{Record: startRecord, Expr: "vector(1)"})
	}
	for _, s := range p.SLOs {
		ids := map[string]string{"slo": s.Name, "service": s.Service}
		// A missing result counts as bad: a target that disappears must not look healthy.
		sli.Rules = append(sli.Rules,
			// A minute under a planned-stop mark of the SLO's own hosts
			// counts as good (ADR-147 decision 4, scripts/monitoring/
			// planned-stop.sh); clamp_max keeps a good minute at 1.
			rule{Record: "slo:good", Expr: fmt.Sprintf("clamp_max(%s%s, 1)", s.goodExpr(longest), start), Labels: ids},
			rule{Record: "slo:objective", Expr: fmt.Sprintf("vector(%s)", num(s.Objective/100)), Labels: ids},
		)
		budgetG.Rules = append(budgetG.Rules, rule{
			Record: "slo:error_budget_remaining",
			Expr:   fmt.Sprintf(`1 - (1 - avg_over_time(slo:good{slo=%q}[%s])) / %s`, s.Name, p.Window, num(budget(s))),
			Labels: ids,
		})
		book := runbookURL
		if s.Runbook != "" {
			book = repoBlob + s.Runbook
		}
		if !s.notifies() {
			continue
		}
		for _, t := range tiers {
			urgency := "ticket"
			if t.pages && s.Page {
				urgency = "page"
			}
			sel := fmt.Sprintf(`{slo=%q}`, s.Name)
			alerts.Rules = append(alerts.Rules, rule{
				Alert: "ErrorBudgetBurn",
				// The value is the burn rate over the long window: 1 spends the
				// budget exactly over the SLO window.
				Expr: fmt.Sprintf("slo:error_ratio:%s%s / %s > %s and slo:error_ratio:%s%s / %s > %s",
					t.long, sel, num(budget(s)), num(t.burn), t.short, sel, num(budget(s)), num(t.burn)),
				For:    "2m",
				Labels: map[string]string{"slo": s.Name, "service": s.Service, "urgency": urgency, "tier": t.name},
				Annotations: map[string]string{
					"summary": fmt.Sprintf("SLO %s: %s", s.Name, s.Description),
					"description": fmt.Sprintf(`Burning the error budget (%s%% over %s) {{ $value | printf "%%.1f" }}x as fast as it allows, over the last %s; `+
						`{{ with query "100 * slo:error_budget_remaining{slo=\"%s\"}" }}{{ . | first | value | printf "%%.0f" }}%%{{ else }}an unknown share{{ end }} of it left. Check: %s`,
						num(s.Objective), p.Window, t.long, s.Name, oneLine(s.Checks)),
					"runbook_url": book,
				},
			})
		}
	}
	// One group: rules in a group run in order on the same tick, so each
	// window and alert reads this minute's SLI. Across groups the order is
	// not fixed and results drift by a sample between runs.
	all := ruleGroup{Name: "slo", Interval: "1m", Rules: sli.Rules}
	for _, w := range windows {
		all.Rules = append(all.Rules, rule{Record: "slo:error_ratio:" + w, Expr: fmt.Sprintf("1 - avg_over_time(slo:good[%s])", w)})
	}
	all.Rules = append(all.Rules, budgetG.Rules...)
	all.Rules = append(all.Rules, alerts.Rules...)
	var buf bytes.Buffer
	buf.WriteString("# GENERATED by go run ./cmd/alert-policy from " + policyPath + ". Do not edit.\n")
	buf.WriteString("# The only rules that notify anyone (ADR-100): error-budget burn per SLO.\n")
	buf.WriteString("# A planned stop (scripts/monitoring/planned-stop.sh) of an SLO's own host counts as good.\n")
	if start != "" {
		buf.WriteString("# So do the first minutes after Prometheus starts (start_grace).\n")
	}
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(ruleFile{Groups: []ruleGroup{all}}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// --- Alertmanager -------------------------------------------------------------

type amFile struct {
	Global       map[string]string `yaml:"global"`
	Route        amRoute           `yaml:"route"`
	InhibitRules []amInhibit       `yaml:"inhibit_rules"`
	Receivers    []amReceiver      `yaml:"receivers"`
	// TimeIntervals: one per snoozed item (snooze.go); none without a snooze.
	TimeIntervals []amTimeInterval `yaml:"time_intervals,omitempty"`
}

type amRoute struct {
	Receiver       string   `yaml:"receiver"`
	GroupBy        []string `yaml:"group_by,omitempty"`
	GroupWait      string   `yaml:"group_wait,omitempty"`
	GroupInterval  string   `yaml:"group_interval,omitempty"`
	RepeatInterval string   `yaml:"repeat_interval,omitempty"`
	Matchers       []string `yaml:"matchers,omitempty"`
	Continue       bool     `yaml:"continue,omitempty"`
	// MuteTimeIntervals: a snoozed item's own interval (snooze.go).
	MuteTimeIntervals []string  `yaml:"mute_time_intervals,omitempty"`
	Routes            []amRoute `yaml:"routes,omitempty"`
}

type amInhibit struct {
	SourceMatchers []string `yaml:"source_matchers"`
	TargetMatchers []string `yaml:"target_matchers"`
	Equal          []string `yaml:"equal"`
}

type amReceiver struct {
	Name           string      `yaml:"name"`
	WebhookConfigs []amWebhook `yaml:"webhook_configs,omitempty"`
}

type amWebhook struct {
	URL          string        `yaml:"url"`
	SendResolved bool          `yaml:"send_resolved"`
	MaxAlerts    int           `yaml:"max_alerts"`
	HTTPConfig   *amHTTPConfig `yaml:"http_config,omitempty"`
}

type amHTTPConfig struct {
	Authorization *amAuthorization `yaml:"authorization,omitempty"`
}

type amAuthorization struct {
	Type            string `yaml:"type"`
	CredentialsFile string `yaml:"credentials_file"`
}

func renderAlertmanager(p *Policy) ([]byte, error) {
	base := fmt.Sprintf("http://alert-mailer:%d/v1/alerts/", ports.AlertMailer)
	page := amRoute{Receiver: "page", Matchers: []string{`urgency="page"`},
		GroupWait: p.Page.GroupWait, GroupInterval: p.Page.GroupInterval, RepeatInterval: p.Page.RepeatInterval}
	// Tickets: Alertmanager just keeps the mailer's list current; the mailer
	// sends them as one digest a day.
	ticket := amRoute{Receiver: "ticket", Matchers: []string{`urgency="ticket"`},
		GroupWait: "1m", GroupInterval: "5m", RepeatInterval: "24h"}
	var routes []amRoute
	var intervals []amTimeInterval
	promos := append([]Promotion(nil), p.Promote...)
	sort.Slice(promos, func(i, j int) bool { return promos[i].Alert < promos[j].Alert })
	// The immediate pages share one route, ahead of the others: one mail per
	// burst, without the page route's wait. A snoozed one keeps its own,
	// muted route.
	var immediate []string
	for _, pr := range promos {
		if pr.Urgency == "page" && pr.SnoozeUntil == "" && slices.Contains(p.Mailer.Immediate, pr.Alert) {
			immediate = append(immediate, pr.Alert)
		}
	}
	if len(immediate) > 0 {
		r := page
		r.Matchers = []string{fmt.Sprintf("alertname=~%q", strings.Join(immediate, "|")), `urgency="none"`}
		r.GroupWait = cmp.Or(p.Mailer.ImmediateGroupWait, "10s")
		r.GroupInterval = cmp.Or(p.Mailer.ImmediateGroupInterval, "1m")
		routes = append(routes, r)
	}
	for _, pr := range promos {
		if slices.Contains(immediate, pr.Alert) {
			continue
		}
		r := ticket
		if pr.Urgency == "page" {
			r = page
		}
		r.Matchers = []string{fmt.Sprintf("alertname=%q", pr.Alert), `urgency="none"`}
		var ti []amTimeInterval
		r, ti = snoozeRoute(r, "promote-"+pr.Alert, pr.Snooze, p.Mailer.Timezone)
		intervals = append(intervals, ti...)
		routes = append(routes, r)
	}
	// A snoozed SLO: its own page and ticket routes, muted, ahead of the
	// shared ones (a route's mute reaches only the alerts it matches).
	for _, s := range p.SLOs {
		if s.SnoozeUntil == "" {
			continue
		}
		var ti []amTimeInterval
		for _, base := range []amRoute{page, ticket} {
			r := base
			r.Matchers = append(append([]string(nil), base.Matchers...), fmt.Sprintf("slo=%q", s.Name))
			r, ti = snoozeRoute(r, "slo-"+s.Name, s.Snooze, p.Mailer.Timezone)
			routes = append(routes, r)
		}
		intervals = append(intervals, ti...)
	}
	routes = append(routes, page, ticket)
	receivers := []amReceiver{
		{Name: "none"},
		// No cut (max_alerts: 0): what Alertmanager cuts from a hand-over it
		// counts as told, and an intrusion among it would be in no mail.
		{Name: "page", WebhookConfigs: []amWebhook{{URL: base + "page", SendResolved: true, MaxAlerts: 0}}},
		{Name: "ticket", WebhookConfigs: []amWebhook{{URL: base + "ticket", SendResolved: true, MaxAlerts: 50}}},
	}
	if p.Pipeline.SilentAfter != "" {
		// First, so no promotion or urgency route can take the heartbeat.
		routes = append([]amRoute{{Receiver: "pipeline", Matchers: []string{`alertname="AlertPipelineHeartbeat"`},
			GroupWait: "30s", GroupInterval: "1m", RepeatInterval: "5m"}}, routes...)
		receivers = append(receivers, amReceiver{Name: "pipeline",
			WebhookConfigs: []amWebhook{{URL: base + "pipeline", SendResolved: false, MaxAlerts: 1}}})
	}
	if p.Mailer.WebhookTokenFile != "" {
		hc := &amHTTPConfig{Authorization: &amAuthorization{Type: "Bearer", CredentialsFile: p.Mailer.WebhookTokenFile}}
		for i := range receivers {
			for j := range receivers[i].WebhookConfigs {
				receivers[i].WebhookConfigs[j].HTTPConfig = hc
			}
		}
	}
	f := amFile{
		Global: map[string]string{"resolve_timeout": "5m"},
		Route: amRoute{
			// urgency none (and anything unlabelled) goes nowhere.
			Receiver: "none",
			// All pages firing together are one mail; tickets are one digest.
			GroupBy:        []string{"urgency"},
			GroupWait:      "1m",
			GroupInterval:  "5m",
			RepeatInterval: "24h",
			Routes:         routes,
		},
		// A page for an SLO says everything its tickets would.
		InhibitRules:  []amInhibit{{SourceMatchers: []string{`urgency="page"`}, TargetMatchers: []string{`urgency="ticket"`}, Equal: []string{"slo"}}},
		Receivers:     receivers,
		TimeIntervals: intervals,
	}
	var buf bytes.Buffer
	buf.WriteString("# GENERATED by go run ./cmd/alert-policy from " + policyPath + ". Do not edit.\n")
	buf.WriteString("# No secrets here: Alertmanager hands page and ticket alerts to alert-mailer,\n")
	buf.WriteString("# which owns the SMTP login, the daily cap, the digest and dry-run.\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// --- hand-written rules ------------------------------------------------------

// checkHandRules: every alert outside the files this program makes carries
// urgency "none", every one that a planned-stop mark excuses bounds the mark
// (markBound), and every promotion names one of them.
func checkHandRules(root string, p *Policy, longest time.Duration) []error {
	var errs []error
	files := handRuleFiles(root)
	alerts := map[string]bool{}
	for _, f := range files {
		if b := filepath.Base(f); b == filepath.Base(sloRules) || b == filepath.Base(canaryRules) && filepath.Dir(f) == filepath.Join(root, rulesDir) {
			continue
		}
		data, err := os.ReadFile(f) // #nosec G304 -- repo file
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var rf ruleFile
		if err := yaml.Unmarshal(data, &rf); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f, err))
			continue
		}
		for _, g := range rf.Groups {
			for _, r := range g.Rules {
				if n := unboundMarks(r.Expr, longest); n > 0 {
					errs = append(errs, fmt.Errorf("%s: %s%s reads %s %d time(s) with no%s after it (defaults.planned_stop_max in %s): a mark of any length would excuse it",
						rel(root, f), r.Alert, r.Record, plannedSeries, n, markBound(longest), registryPath))
				}
				if r.Alert == "" {
					continue
				}
				alerts[r.Alert] = true
				if u := r.Labels["urgency"]; u != "none" {
					errs = append(errs, fmt.Errorf("%s: alert %s has urgency %q: hand-written rules are urgency \"none\"; "+
						"only SLOs notify (to notify anyway, add it to promote: in %s with a reason)", rel(root, f), r.Alert, u, policyPath))
				}
			}
		}
	}
	for _, pr := range p.Promote {
		if !alerts[pr.Alert] {
			errs = append(errs, fmt.Errorf("promote: %s is not an alert in %s or %s", pr.Alert, rulesDir, path.Dir(moduleRulesGlob)))
		}
	}
	return errs
}

var plannedRE = regexp.MustCompile(plannedSeries + `(?:\s*\{[^}]*\})?`)

// unboundMarks counts the places where an expression reads the mark's series
// and does not bound it by the longest mark.
func unboundMarks(expr string, longest time.Duration) int {
	n := 0
	bound := regexp.MustCompile(`^` + strings.ReplaceAll(regexp.QuoteMeta(markBound(longest)), " ", `\s*`) + `(?:[^0-9.a-z]|$)`)
	for _, at := range plannedRE.FindAllStringIndex(expr, -1) {
		if !bound.MatchString(expr[at[1]:]) {
			n++
		}
	}
	return n
}

// handRuleFiles is every hand-written rule file: the platform's, then each
// module's, each set sorted.
func handRuleFiles(root string) []string {
	platform, _ := filepath.Glob(filepath.Join(root, rulesDir, "*.yml"))
	mods, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(moduleRulesGlob)))
	sort.Strings(platform)
	sort.Strings(mods)
	return append(platform, mods...)
}

func rel(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil {
		return r
	}
	return p
}

// run generates (or with check, compares) everything; it returns every problem.
func run(root string, check bool) []error {
	p, err := loadPolicy(filepath.Join(root, policyPath))
	if err != nil {
		return []error{err}
	}
	longest, err := longestPlannedStop(root, p)
	if err != nil {
		return []error{err}
	}
	errs := p.validate()
	errs = append(errs, checkHandRules(root, p, longest)...)
	if len(errs) > 0 {
		return errs
	}
	rules, err := renderRules(p, longest)
	if err != nil {
		return []error{err}
	}
	am, err := renderAlertmanager(p)
	if err != nil {
		return []error{err}
	}
	canary, canaryCases, err := renderCanary(p)
	if err != nil {
		return []error{err}
	}
	for path, want := range map[string][]byte{sloRules: rules, amConfig: am, canaryRules: canary, canaryTest: canaryCases} {
		full := filepath.Join(root, path)
		if want == nil { // no canary: no rule of one either
			_, err := os.Stat(full)
			switch {
			case err != nil:
			case check:
				errs = append(errs, fmt.Errorf("%s is there and %s has no canary: run go run ./cmd/alert-policy", path, policyPath))
			default:
				errs = append(errs, os.Remove(full))
			}
			continue
		}
		if check {
			got, err := os.ReadFile(full) // #nosec G304 -- repo file
			if err != nil || !bytes.Equal(got, want) {
				errs = append(errs, fmt.Errorf("%s is out of date with %s: run go run ./cmd/alert-policy", path, policyPath))
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.WriteFile(full, want, 0o644); err != nil { // #nosec G306 -- config read by containers
			errs = append(errs, err)
		}
	}
	return slices.DeleteFunc(errs, func(err error) bool { return err == nil })
}

func main() {
	root := flag.String("root", ".", "repository root")
	check := flag.Bool("check", false, "fail if the generated files are stale or the policy is invalid")
	runbooks := flag.Bool("runbooks", false, "only check that every alert's runbook_url names a file in the repo")
	syncWellFlag := flag.Bool("sync-well", false, "write the policy's SLOs into the Well's slo_definitions (needs WELL_DB and WELL_PASSWORD)")
	cmdline.Parse(cmdline.Spec{
		Name:     "alert-policy",
		Purpose:  "Render observability/alerting/policy.yaml into Prometheus SLO rules and Alertmanager routing, and check hand-written rules (ADR-100).",
		Examples: []string{"alert-policy -check", "alert-policy -sync-well"},
	})
	if *runbooks {
		errs := checkRunbookURLs(*root)
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, "[FAIL] runbook_url:", e)
		}
		if len(errs) > 0 {
			fmt.Fprintf(os.Stderr, "[FAIL] %d alert(s) without a runbook in the repo (S-WELL-SPRING Appendix A6)\n", len(errs))
			os.Exit(1)
		}
		fmt.Println("[PASS] runbook_url: every alert names a runbook in the repo")
		return
	}
	if *syncWellFlag {
		os.Exit(runSyncWell(*root))
	}
	errs := run(*root, *check)
	well := *check && os.Getenv("WELL_DB") != ""
	if *check && len(errs) == 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		errs = runWellCheck(ctx, *root)
		cancel()
	}
	for _, e := range errs {
		fmt.Fprintln(os.Stderr, "[FAIL]", e)
	}
	if len(errs) > 0 {
		os.Exit(1)
	}
	if *check {
		fmt.Println("[PASS] alert policy: generated files current, every hand-written rule is urgency none")
		if well {
			fmt.Println("[PASS] alert policy: the Well's slo_definitions match the policy")
		}
	}
}

// runSyncWell is -sync-well; it returns the exit code.
func runSyncWell(root string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := syncWellEnv(ctx, root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[FAIL] sync-well:", err)
		return 1
	}
	fmt.Printf("[PASS] sync-well: inserted %v, updated %v, deleted %v, %d unchanged\n",
		res.Inserted, res.Updated, res.Deleted, len(res.Unchanged))
	return 0
}

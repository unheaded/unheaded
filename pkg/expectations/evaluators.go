// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"fmt"
	"path"
	"slices"
)

// Where an evaluator runs.
const (
	InStack  = "prometheus" // a rule in monitoring/prometheus/rules
	InWarden = "warden"     // cmd/warden on the row's host, outside the stack
	InMailer = "mailer"     // the other host's alert-mailer
	InCI     = "ci"         // a gate over the tree
)

// Evaluator is one thing that notices when a row's signal is missing.
type Evaluator struct {
	Where string
	// Name is the alert, the warden's test, the metric or the script that must
	// exist for Built to be true (TestBuiltIsTrue holds the two together).
	Name string
	// Phase of S-MONITOR-MONITORS that builds it.
	Phase int
	Built bool
}

// evaluators is who judges each kind. A phase that builds one sets Built in
// the same commit; until then the rows it would judge count as unwatched.
var evaluators = map[string][]Evaluator{
	KindScrape:    {{InStack, "ExpectedScrapeDown", 2, true}, {InWarden, "TestProvoke_Scrape", 4, true}},
	KindSeries:    {{InStack, "ExpectedSeriesAbsent", 2, true}, {InStack, "ExpectedSeriesStale", 2, true}, {InStack, "ExpectedSeriesOver", 2, true}},
	KindUnit:      {{InWarden, "TestProvoke_Unit", 4, true}},
	KindContainer: {{InWarden, "TestProvoke_Container", 4, true}},
	KindTimer:     {{InWarden, "TestProvoke_Timer", 4, true}},
	KindFile:      {{InStack, "ExpectedSeriesStale", 2, true}, {InWarden, "TestProvoke_File", 4, true}},
	KindArtifact:  {{InCI, "scripts/check-artifact-freshness.sh", 7, true}},
	KindReady:     {{InStack, "ServiceNotReady", 2, false}, {InWarden, "TestProvoke_Ready", 4, true}},
	KindPage:      {{InWarden, "TestProvoke_Page", 4, true}},
	KindLogSource: {{InStack, "ExpectedLogSourceSilent", 2, true}, {InWarden, "TestProvoke_LogSource", 4, true}},
	KindVolume:    {{InStack, "ExpectedVolumeDrop", 2, true}},
	KindJob:       {{InStack, "ExpectedJobLate", 2, false}, {InWarden, "TestProvoke_Job", 4, true}},
	KindWorkflow:  {{InStack, "ExpectedRunMissing", 2, false}},
	KindHeartbeat: {{InStack, "HeartbeatMissing", 0, true}, {InMailer, "unheaded_beat_state", 5, true}},
	KindDelivery:  {{InStack, "DeliveryReceiptMissing", 6, false}},
}

// whyNot says what is wrong with a row that no evaluator could judge.
func (f *File) whyNot(r Row) string {
	switch {
	case f.Hosts[r.Host].Warden == WardenNone && r.Kind != KindLogSource:
		return fmt.Sprintf("%s has no warden, and another host's cannot look at a %s there", r.Host, r.Kind)
	case r.Clock == ClockHostUp && (r.Kind == KindSeries || r.Kind == KindJob):
		return "its window counts only the hours its host was up, which only a warden keeps, and a warden reads no " + r.Kind + ": count by the wall clock, or say it on the row of the timer or the file that makes it"
	case r.Kind == KindReady:
		return "a ready row needs url: (the host's warden asks it) or job: and service: (the scrape that carries its gauge)"
	case r.Kind == KindPage:
		return "a page row needs url:, the front's own listener"
	case r.Kind == KindLogSource:
		return "no counter and no gauge carries a source of kind " + r.LogKind
	}
	return "no evaluator fits what the row says"
}

// EvaluatedBy names who judges a kind. It is never empty for a kind in Kinds.
func EvaluatedBy(kind string) []Evaluator {
	return slices.Clone(evaluators[kind])
}

// possible returns the evaluators that could judge this row, built or not:
// what the row itself leaves open, whatever its host runs today.
func (f *File) possible(r Row) []Evaluator {
	var out []Evaluator
	for _, e := range evaluators[r.Kind] {
		ok := true
		switch {
		case e.Where == InWarden && r.Kind != KindLogSource && f.Hosts[r.Host].Warden == WardenNone:
			ok = false // systemctl, stat and a loopback address mean the warden's own host
		case e.Where == InStack && r.Clock == ClockHostUp && r.Kind != KindLogSource:
			// A window of hours up is judged by who keeps the hours: the
			// host's warden. A rule that reads a time by the wall clock would
			// fire at every boot after a night off.
			ok = false
		case r.Kind == KindSeries:
			ok = e.Name == map[string]string{"present": "ExpectedSeriesAbsent", "timestamp": "ExpectedSeriesStale", "over": "ExpectedSeriesOver"}[r.Form]
		case r.Kind == KindScrape && e.Where == InWarden, r.Kind == KindReady && e.Where == InWarden, r.Kind == KindPage:
			ok = r.URL != ""
		case r.Kind == KindReady && e.Where == InStack:
			ok = r.Job != "" && r.Service != ""
		case r.Kind == KindFile && e.Where == InStack: // huginn exports the mtime of textfiles only
			ok = path.Ext(r.Match) == ".prom"
		case r.Match == AnySource && r.Kind == KindLogSource:
			ok = e.Where == InStack // the sum over the host's lines
		case r.Kind == KindLogSource && e.Where == InStack:
			ok = slices.Contains([]string{"journal-unit", "journal-container", "syslog-device"}, r.LogKind)
		case r.Kind == KindLogSource && e.Where == InWarden: // the relay's own gauge
			ok = r.LogKind == "syslog-device"
		case r.Kind == KindJob: // the stack knows the periods of the tree's jobs, the running scheduler all its jobs
			ok = (e.Where == InWarden) == (r.Match == AnyJob)
		}
		if ok {
			out = append(out, e)
		}
	}
	return out
}

// ForWarden reports whether a warden is among those that could judge this
// row, built or not, live or not: the rows cmd/warden must be able to look at
// on the host that watches the row's, or refuse to start.
func (f *File) ForWarden(r Row) bool {
	return slices.ContainsFunc(f.possible(r), func(e Evaluator) bool { return e.Where == InWarden })
}

// Evaluators returns who judges this row today: built, and for a warden live
// on the host that watches the row's.
func (f *File) Evaluators(r Row) []Evaluator {
	var out []Evaluator
	for _, e := range f.possible(r) {
		if e.Where == InStack && r.RuleHeld != "" {
			continue // no rule is made for it
		}
		if e.Built && (e.Where != InWarden || f.Hosts[f.watcher(r.Host)].Warden == WardenLive) {
			out = append(out, e)
		}
	}
	return out
}

// Possible returns who could judge this row, built or not, live or not: what
// the row itself leaves open. The rule generator asks it which rows a live
// warden answers for.
func (f *File) Possible(r Row) []Evaluator { return f.possible(r) }

// fromRegistry reports whether an alert is generated from the registry
// (cmd/warden, rules.go): those of phase 2 of S-MONITOR-MONITORS and the
// delivery receipt's of phase 6. The others in the stack are written by hand
// or made by another program.
func (e Evaluator) fromRegistry() bool {
	return e.Where == InStack && (e.Phase == 2 || e.Phase == 6)
}

// Rules names the generated alerts this row is owed, built or not: none for a
// row that is not expected or whose rule is held back. `warden rules` makes
// one rule at least for each name, or fails.
func (f *File) Rules(r Row) []string {
	if !r.Owed() || r.RuleHeld != "" {
		return nil
	}
	var out []string
	for _, e := range f.possible(r) {
		if e.fromRegistry() {
			out = append(out, e.Name)
		}
	}
	return out
}

// The states a row is counted under.
const (
	StateExpected = "expected"
	StatePlanned  = "planned"
	StateWaived   = "waived"
	StateGap      = "gap"
)

// State is what the row's own status says.
func (r Row) State() string {
	for _, s := range []string{StatePlanned, StateWaived, StateGap} {
		if len(r.Status) > len(s) && r.Status[:len(s)+1] == s+":" {
			return s
		}
	}
	return StateExpected
}

// Count is how the rows of one host and kind stand. Covered are the ones
// something evaluates; a row that is expected and that nothing evaluates yet
// is Unwatched, never Covered; Planned are those whose own status says so.
type Count struct {
	Covered, Unwatched, Planned, Waived, Gap int
}

// Total is every row counted.
func (c Count) Total() int { return c.Covered + c.Unwatched + c.Planned + c.Waived + c.Gap }

// Add returns the sum of two counts.
func (c Count) Add(o Count) Count {
	return Count{c.Covered + o.Covered, c.Unwatched + o.Unwatched, c.Planned + o.Planned, c.Waived + o.Waived, c.Gap + o.Gap}
}

// Counts returns the count of every host and kind that has a row.
func (f *File) Counts() map[string]map[string]Count {
	out := map[string]map[string]Count{}
	for _, r := range f.Rows {
		if out[r.Host] == nil {
			out[r.Host] = map[string]Count{}
		}
		c := out[r.Host][r.Kind]
		switch r.State() {
		case StateWaived:
			c.Waived++
		case StateGap:
			c.Gap++
		case StatePlanned:
			c.Planned++
		default:
			if len(f.Evaluators(r)) > 0 {
				c.Covered++
			} else {
				c.Unwatched++
			}
		}
		out[r.Host][r.Kind] = c
	}
	return out
}

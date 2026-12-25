// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/compliance/crosswalk"
	"unheaded/pkg/expectations"
)

// The probe expectations-present (ADR-116 R9, S-MONITOR-MONITORS Phase 7):
// what a host's warden last wrote into its status file, held against the
// registry of expected signals the collector reads from the repository.
//
//	pass       the file is fresh, the warden looked at every row the registry
//	           gives it, and nothing it found missing has been missing for
//	           longer than its own row's max_silence
//	fail       a signal has outlived its window (named, oldest first), or a
//	           row of the registry is not among those the warden looked at
//	no record  the file is missing, unreadable, another host's or older than
//	           three of the warden's intervals; or first-seen times began anew
//	           at the warden's last start while something is missing. Nothing
//	           is known then, and that is never a pass: the control stays
//	           not assessed, and a pass on record grows stale
//
// Of the file, only each row's signal, kind, state and first-seen time leave
// the host: the command cuts every reason away, because a reason may hold
// what a unit or a service said. A detail, and a record made from a reading,
// hold signal ids, the registry's own sentences, times and counts.
//
// Central only, like the crypto probes: time-driven, and judged with the
// collector's registry. The path is the unit's (StateDirectory=); a host
// that moves --status-file has no file where this looks, and no record.
const (
	wardenStatusFile = "/var/lib/unheaded/warden/status.json"
	// wardenStatusBytes is the most of the file a probe carries: west's is
	// under 40 kB with the reasons in it.
	wardenStatusBytes = 2 << 20
	// DefaultWardenStatusMaxAge is three of the warden's default intervals
	// (WARDEN_INTERVAL, 1m): older than that the file says nothing of now.
	DefaultWardenStatusMaxAge = 3 * time.Minute
	// wardenClockSlack: a time this far after the host's own clock says the
	// clock or the file is wrong, and nothing is judged.
	wardenClockSlack = 5 * time.Minute
	// expectationsNamed bounds the signal ids one detail names.
	expectationsNamed = 10
)

// expectationsCommand prints the host's clock and the status file without
// its reasons. A reason is a JSON string: inside it a quote is always behind
// a backslash, so the pattern ends at the string's own closing quote and
// nothing a reason holds can pass for a row.
var expectationsCommand = fmt.Sprintf(`echo "now=$(date +%%s)"; $UH_PRIV head -c %d %s | sed -E 's/,"reason":"([^"\\]|\\.)*"//g'; echo`,
	wardenStatusBytes+1, wardenStatusFile)

func init() {
	Probes["expectations-present"] = Probe{
		Command: expectationsCommand,
		// With no host and no registry the strictest judgement holds, and
		// what gives no record is a fail: this path never passes on nothing.
		Judge: func(out string) (bool, string) {
			a := assessExpectations("", out, ProbeEnv{})
			return a.Verdict == crosswalk.VerdictPass, a.Detail
		},
		Assess: assessExpectations,
	}
}

// ExpectedSignal is what the registry says of one row a host's warden
// answers for.
type ExpectedSignal struct {
	Kind    string
	Window  time.Duration // max_silence: how long it may be missing
	Absence string        // the registry's sentence
	// Judged: the row is expected and a warden is among those that judge
	// it, so the host's warden must have looked at it.
	Judged bool
}

// ExpectedSignals is the registry as the probe needs it.
type ExpectedSignals struct {
	// MaxAge: a status file older than this is stale. Zero: the default.
	MaxAge time.Duration
	// Hosts: for each host with a warden, the rows it answers for, by signal.
	Hosts map[string]map[string]ExpectedSignal
}

// LoadExpectedSignals reads the registry of the repository at repoDir.
func LoadExpectedSignals(repoDir string, maxAge time.Duration) (*ExpectedSignals, error) {
	f, err := expectations.Load(filepath.Join(repoDir, "config", "monitoring", "expectations.yaml"), expectations.Options{Root: repoDir})
	if err != nil {
		return nil, err
	}
	e := &ExpectedSignals{MaxAge: maxAge, Hosts: map[string]map[string]ExpectedSignal{}}
	for host, h := range f.Hosts {
		if h.Warden == expectations.WardenNone {
			continue
		}
		rows := map[string]ExpectedSignal{}
		for _, r := range f.WatchedFrom(host) {
			rows[r.Signal] = ExpectedSignal{Kind: r.Kind, Window: r.MaxSilence.Duration(), Absence: r.Absence, Judged: r.Owed() && f.ForWarden(r)}
		}
		e.Hosts[host] = rows
	}
	return e, nil
}

// LastingFinding is one signal a warden has found missing for longer than
// its row allows: what a record of it holds, and nothing more.
type LastingFinding struct {
	Signal    string
	Kind      string
	FirstSeen time.Time     // when the warden first saw it missing
	Window    time.Duration // the row's max_silence; 0 for a row the registry does not hold
	Absence   string        // the registry's sentence
}

// ExpectationsReading is one fresh, whole look at a host's status file.
type ExpectationsReading struct {
	Host string
	// SeenAt is when the warden's cycle ended.
	SeenAt time.Time
	// Lasting: what has outlived its window, oldest first.
	Lasting []LastingFinding
	// States: every row of the file, by signal.
	States map[string]string
	// SinceKnown: the warden carried its first-seen times over its last
	// start. When false a finding may be older than the file says.
	SinceKnown bool
}

// Assessment is what a probe with an Assess says: a verdict, or none.
type Assessment struct {
	// Verdict is pass, fail, or empty: no record, with Detail the reason.
	Verdict crosswalk.Verdict
	Detail  string
	// Reading, when a verdict was given, is what the probe read, for a
	// caller that keeps it (HostProbes.Readings).
	Reading any
}

func noRecord(format string, a ...any) Assessment {
	return Assessment{Detail: fmt.Sprintf(format, a...)}
}

// wardenStates is every state a row of the status file may have; the first
// four are rows the warden looked at (cmd/warden/eval.go; a test holds the
// two lists together).
var wardenStates = map[string]bool{
	"present": true, "missing": true, "unknown": true, "manual": true,
	"planned": false, "waived": false, "gap": false, "off": false, "elsewhere": false,
}

type wardenRow struct {
	signal, kind, state string
	since               int64
}

type wardenStatus struct {
	now, ended    int64
	host          string
	found, refuse bool
	rows          []wardenRow
}

// parseWardenStatus reads the command's output. The second value says why
// it does not read.
func parseWardenStatus(out string) (wardenStatus, string) {
	var s wardenStatus
	first, rest, _ := strings.Cut(out, "\n")
	v, ok := strings.CutPrefix(strings.TrimSpace(first), "now=")
	now, err := strconv.ParseInt(v, 10, 64)
	if !ok || err != nil || now <= 0 {
		return s, "the host gave no clock: nothing was read"
	}
	s.now = now
	if strings.TrimSpace(rest) == "" {
		return s, "no status file read at " + wardenStatusFile + ": the warden is not installed, has not finished a cycle, keeps its file elsewhere, or the collector may not read it"
	}
	if len(rest) > wardenStatusBytes {
		return s, fmt.Sprintf("the status file does not read: larger than %d bytes", wardenStatusBytes)
	}
	var doc struct {
		Host    string                       `json:"host"`
		Ended   int64                        `json:"ended"`
		Found   bool                         `json:"state_found"`
		Refused bool                         `json:"state_refused"`
		Rows    []map[string]json.RawMessage `json:"rows"`
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(rest)))
	if err := dec.Decode(&doc); err != nil {
		return s, "the status file does not read: not one JSON document"
	}
	if _, err := dec.Token(); err != io.EOF {
		return s, "the status file does not read: something follows the document"
	}
	s.host, s.ended, s.found, s.refuse = doc.Host, doc.Ended, doc.Found, doc.Refused
	if len(doc.Rows) == 0 {
		return s, "the status file holds no rows: a warden that looked at nothing says nothing"
	}
	seen := map[string]bool{}
	for i, m := range doc.Rows {
		var r wardenRow
		for k, raw := range m {
			var err error
			switch k {
			case "signal":
				err = json.Unmarshal(raw, &r.signal)
			case "kind":
				err = json.Unmarshal(raw, &r.kind)
			case "state":
				err = json.Unmarshal(raw, &r.state)
			case "since":
				err = json.Unmarshal(raw, &r.since)
			default:
				// A reason that was not cut away, or a field of a newer
				// warden: what it holds is not this probe's to carry.
				return s, fmt.Sprintf("row %d of the status file has a field this probe does not know: nothing of the file was taken", i+1)
			}
			if err != nil {
				return s, fmt.Sprintf("the status file does not read: row %d", i+1)
			}
		}
		switch {
		case !expectations.ValidSignal(r.signal):
			return s, fmt.Sprintf("row %d of the status file is no signal of a registry", i+1)
		case !slices.Contains(expectations.Kinds, r.kind):
			return s, fmt.Sprintf("%s: its kind in the status file is no kind of the registry", r.signal)
		case seen[r.signal]:
			return s, fmt.Sprintf("%s is in the status file twice", r.signal)
		}
		if _, ok := wardenStates[r.state]; !ok {
			return s, fmt.Sprintf("%s: its state in the status file is no state a warden writes", r.signal)
		}
		seen[r.signal] = true
		s.rows = append(s.rows, r)
	}
	return s, ""
}

// assessExpectations judges one host's status file. host is the host the
// probe ran on, empty for a caller that does not know it.
func assessExpectations(host, out string, env ProbeEnv) Assessment {
	s, why := parseWardenStatus(out)
	if why != "" {
		return noRecord("%s", why)
	}
	maxAge := DefaultWardenStatusMaxAge
	var registry map[string]ExpectedSignal
	if env.Expected != nil {
		if env.Expected.MaxAge > 0 {
			maxAge = env.Expected.MaxAge
		}
		var ok bool
		if registry, ok = env.Expected.Hosts[host]; !ok {
			return noRecord("the registry gives %q no warden: there is nothing to hold its status file against", host)
		}
	}
	slack := int64(wardenClockSlack / time.Second)
	switch {
	case host != "" && s.host != host:
		return noRecord("the status file is %s's, not this host's", safeHost(s.host))
	case s.ended <= 0:
		return noRecord("the status file names no finished cycle")
	case s.ended > s.now+slack:
		return noRecord("the status file's cycle ended in time to come, by the host's own clock")
	case time.Duration(s.now-s.ended)*time.Second > maxAge:
		return noRecord("the status file is %s old; it may be %s: the warden has stopped, or cannot write", time.Duration(s.now-s.ended)*time.Second, maxAge)
	}

	reading := &ExpectationsReading{Host: s.host, SeenAt: time.Unix(s.ended, 0).UTC(), States: map[string]string{}, SinceKnown: s.found && !s.refuse}
	counts := map[string]int{}
	young := 0
	for _, r := range s.rows {
		reading.States[r.signal] = r.state
		if looked := wardenStates[r.state]; looked {
			counts[r.state]++
		}
		if r.state != "missing" {
			continue
		}
		switch {
		case r.since <= 0:
			return noRecord("%s is missing with no first-seen time: not a status a warden writes", r.signal)
		case r.since > s.ended:
			return noRecord("%s was first seen missing after the cycle that says so: time to come", r.signal)
		}
		e, known := registry[r.signal]
		if !known {
			e = ExpectedSignal{Kind: r.kind, Absence: "not in the registry the collector reads: no window is known for it"}
		}
		// By the cycle's own time, not the probe's: the file says what was
		// missing when the warden last looked.
		if time.Duration(s.ended-r.since)*time.Second <= e.Window {
			young++
			continue
		}
		reading.Lasting = append(reading.Lasting, LastingFinding{Signal: r.signal, Kind: r.kind, FirstSeen: time.Unix(r.since, 0).UTC(), Window: e.Window, Absence: e.Absence})
	}
	sort.SliceStable(reading.Lasting, func(i, j int) bool {
		a, b := reading.Lasting[i], reading.Lasting[j]
		if !a.FirstSeen.Equal(b.FirstSeen) {
			return a.FirstSeen.Before(b.FirstSeen)
		}
		return a.Signal < b.Signal
	})
	// Every row the registry gives this warden has to be among those it
	// looked at: a host's copy of the registry that is behind hides the rest.
	var notLooked []string
	for signal, e := range registry {
		if e.Judged && !wardenStates[reading.States[signal]] {
			notLooked = append(notLooked, signal)
		}
	}
	sort.Strings(notLooked)
	looked := counts["present"] + counts["missing"] + counts["unknown"] + counts["manual"]

	if len(reading.Lasting) > 0 || len(notLooked) > 0 {
		var parts []string
		if n := len(reading.Lasting); n > 0 {
			var named []string
			for _, l := range reading.Lasting[:min(n, expectationsNamed)] {
				what := fmt.Sprintf("may be missing %s", l.Window)
				if _, known := registry[l.Signal]; !known {
					what = "not in the registry"
				}
				named = append(named, fmt.Sprintf("%s (since %s, %s)", l.Signal, l.FirstSeen.Format(time.RFC3339), what))
			}
			parts = append(parts, fmt.Sprintf("%d of %d expected signals missing past %s window: %s%s", n, looked, plural(n, "its", "their"), strings.Join(named, "; "), more(n)))
		}
		if n := len(notLooked); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s of the registry not looked at by %s's warden (its copy of the registry is behind, or it leaves them to somebody else): %s%s",
				n, plural(n, "row", "rows"), safeHost(s.host), strings.Join(notLooked[:min(n, expectationsNamed)], ", "), more(n)))
		}
		return Assessment{Verdict: crosswalk.VerdictFail, Detail: strings.Join(parts, ". "), Reading: reading}
	}
	if registry == nil {
		return noRecord("nothing is missing by the status file, and there is no registry to hold its rows against: not a pass")
	}
	if young > 0 && !reading.SinceKnown {
		return noRecord("how long %d missing %s been missing is not known: the warden's first-seen times began anew at its last start", young, plural(young, "signal has", "signals have"))
	}
	detail := fmt.Sprintf("%d signals looked at by the warden, cycle ended %s before the probe: none missing past its window; %d present, %d waiting for a manual start, %d could not be read, %d missing inside its window",
		looked, time.Duration(s.now-s.ended)*time.Second, counts["present"], counts["manual"], counts["unknown"], young)
	if !reading.SinceKnown {
		detail += "; first-seen times began anew at the warden's last start"
	}
	return Assessment{Verdict: crosswalk.VerdictPass, Detail: detail, Reading: reading}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func more(n int) string {
	if n > expectationsNamed {
		return fmt.Sprintf(" and %d more", n-expectationsNamed)
	}
	return ""
}

// safeHost is a host name out of a file, fit for a detail: a registry's
// host, or a word that says it was none.
func safeHost(h string) string {
	if probeRefRe.MatchString(h) {
		return h
	}
	return "another host"
}

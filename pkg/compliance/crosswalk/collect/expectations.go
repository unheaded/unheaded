// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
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
// A row of a module whose switch is off on the host is neither: the warden
// leaves it out and names the module in the row, and such rows are counted
// apart. Off with no module named, or on a row the registry gives no module,
// is a row nobody looked at.
//
// Of the file, only each row's signal, kind, state, first-seen time and
// module leave the host: the command cuts every reason away, because a
// reason may hold what a unit or a service said. A detail, and a record made
// from a reading, hold signal ids, the registry's own sentences, times and
// counts. The one text of the file that can reach either is a signal id the
// registry does not hold; a reading carries ten of those at most.
//
// No privilege: the warden writes the file 0640 into a directory its group
// may enter, and the collector's account is in that group (wiki/Expectations.md,
// "The record"). The command never opens what is not a regular file owned by
// the warden's account (a link, a named pipe and a directory are named by
// their kind and left alone), opens it without waiting and without
// following a link, reads at most the cap and is cut after ten seconds.
//
// Central only, like the crypto probes: time-driven, and judged with the
// collector's registry. The path and the account are the unit's unless the
// collector is told others (EXPECTATIONS_STATUS_FILE,
// EXPECTATIONS_WARDEN_ACCOUNT); a host whose file is elsewhere has no record.
const (
	wardenStatusFile = "/var/lib/unheaded/warden/status.json"
	// wardenStatusBytes is the most of the file a probe carries: west's is
	// under 40 kB with the reasons in it.
	wardenStatusBytes = 2 << 20
	// DefaultWardenStatusMaxAge is three of the warden's default intervals
	// (WARDEN_INTERVAL, 1m): older than that the file says nothing of now.
	DefaultWardenStatusMaxAge = 3 * time.Minute
	// wardenClockSlack: the clock the command prints is the host's own, read
	// a moment before the file. A cycle that ended further after it than
	// this says the clock or the file is wrong, and nothing is judged.
	wardenClockSlack = 10 * time.Second
	// wardenReadSeconds is the time limit of the command's one read.
	wardenReadSeconds = 10
	// expectationsNamed bounds the signal ids one detail names.
	expectationsNamed = 10
	// maxUnknownSignals bounds the missing signals a reading carries that
	// the registry does not hold.
	maxUnknownSignals = 10
	// DefaultWardenAccount is the account of deploy/systemd/unheaded-warden.service.
	DefaultWardenAccount = "unheaded-warden"
)

// cutReasons is the sed that takes every reason out of the status file. A
// reason is a JSON string: inside it a quote is always behind a backslash,
// so the pattern ends at the string's own closing quote and nothing a reason
// holds can pass for a row.
const cutReasons = `sed -E 's/,"reason":"([^"\\]|\\.)*"//g'`

var (
	statusPathRe = regexp.MustCompile(`^/[A-Za-z0-9._@+-]+(/[A-Za-z0-9._@+-]+)*$`)
	accountRe    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	moduleRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	// statSaidRe: what `stat -c '%F %U'` prints for something that is there.
	statSaidRe = regexp.MustCompile(`^([a-z][a-z ]{1,40}) ([a-z_][a-z0-9_-]{0,31}|[0-9]{1,10})$`)
)

// ValidStatusSettings reports whether a status file's path and an account's
// name may go into the probe's command.
func ValidStatusSettings(file, account string) bool {
	return statusPathRe.MatchString(file) && !strings.Contains(file, "..") && accountRe.MatchString(account)
}

// expectationsCommandFor is the probe's command for one status file and the
// account that must own it. It prints the host's clock; then, for a regular
// file of that account, the file without its reasons; for anything else that
// stands at the path, one line "found=<what stat said>" and nothing of it.
// stat does not follow a link and opens nothing. dd opens without waiting
// (a named pipe put there after the stat gives no byte) and without
// following a link, reads the cap at most, and timeout ends it whatever it
// met. Nothing here needs a privilege.
func expectationsCommandFor(file, account string) string {
	blocks := wardenStatusBytes/65536 + 1
	return fmt.Sprintf(`echo "now=$(date +%%s)"; f=%s; s=$(stat -c '%%F %%U' -- "$f" 2>/dev/null); `+
		`if [ "$s" = "regular file "%s ]; then timeout %d dd if="$f" iflag=nonblock,nofollow bs=65536 count=%d 2>/dev/null | %s; `+
		`elif [ -n "$s" ]; then echo "found=$s"; fi; echo`,
		shQuote(file), shQuote(account), wardenReadSeconds, blocks, cutReasons)
}

// expectationsCommand is the command with the unit's own path and account.
var expectationsCommand = expectationsCommandFor(wardenStatusFile, DefaultWardenAccount)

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
		CommandFor: func(env ProbeEnv) string {
			file, account := wardenStatusFile, DefaultWardenAccount
			if e := env.Expected; e != nil {
				if e.StatusFile != "" {
					file = e.StatusFile
				}
				if e.Account != "" {
					account = e.Account
				}
			}
			if !ValidStatusSettings(file, account) {
				return expectationsCommand // LoadExpectedSignals refuses such settings; this is the last line
			}
			return expectationsCommandFor(file, account)
		},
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
	// Module is the optional module the row belongs to (modules/<name>).
	// While its switch is off on the host the warden leaves the row out and
	// says so; that is a choice of the host's, not a row nobody looked at.
	Module string
}

// ExpectedSignals is the registry as the probe needs it.
type ExpectedSignals struct {
	// MaxAge: a status file older than this is stale. Zero: the default.
	MaxAge time.Duration
	// Hosts: for each host with a warden, the rows it answers for, by signal.
	Hosts map[string]map[string]ExpectedSignal
	// StatusFile and Account: where a host's warden keeps its status file
	// and the account that must own it. Empty: the unit's own.
	StatusFile, Account string
}

// StatusSettings is what the collector may be told about the hosts' wardens:
// how old a status file may be, where it is and whose it must be. Zero
// values are the unit's own.
type StatusSettings struct {
	MaxAge        time.Duration
	File, Account string
}

// LoadExpectedSignals reads the registry of the repository at repoDir. A
// path or an account that could not stand in the probe's command is refused.
func LoadExpectedSignals(repoDir string, set StatusSettings) (*ExpectedSignals, error) {
	if set.File == "" {
		set.File = wardenStatusFile
	}
	if set.Account == "" {
		set.Account = DefaultWardenAccount
	}
	if !ValidStatusSettings(set.File, set.Account) {
		return nil, fmt.Errorf("status file %q of account %q: the path must be absolute and plain, the account an account's name", set.File, set.Account)
	}
	f, err := expectations.Load(filepath.Join(repoDir, "config", "monitoring", "expectations.yaml"), expectations.Options{Root: repoDir})
	if err != nil {
		return nil, err
	}
	e := &ExpectedSignals{MaxAge: set.MaxAge, StatusFile: set.File, Account: set.Account, Hosts: map[string]map[string]ExpectedSignal{}}
	for host, h := range f.Hosts {
		if h.Warden == expectations.WardenNone {
			continue
		}
		rows := map[string]ExpectedSignal{}
		for _, r := range f.WatchedFrom(host) {
			rows[r.Signal] = ExpectedSignal{Kind: r.Kind, Window: r.MaxSilence.Duration(), Absence: r.Absence, Judged: r.Owed() && f.ForWarden(r), Module: r.Module}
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
	// UnknownLeftOut: missing signals the registry does not hold, beyond
	// the few a reading carries. They are counted, never recorded.
	UnknownLeftOut int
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
	module              string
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
	if said, ok := strings.CutPrefix(strings.TrimSpace(rest), "found="); ok {
		// Something stands at the path that the command did not open. What
		// stat said of it is the host's text: it is taken only in stat's form.
		m := statSaidRe.FindStringSubmatch(said)
		switch {
		case m == nil:
			return s, "what stands at the status file's path is no regular file of the warden's account: it was not opened"
		case m[1] != "regular file":
			return s, "what stands at the status file's path is no regular file (" + m[1] + "): it was not opened"
		}
		return s, "the status file is not the warden's account's (it is " + m[2] + "'s): it was not opened"
	}
	if strings.TrimSpace(rest) == "" {
		return s, "no status file read: the warden is not installed, has not finished a cycle, keeps its file elsewhere, or the collector's account is not in the warden's group"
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
			case "module":
				err = json.Unmarshal(raw, &r.module)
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
		switch {
		case r.module == "":
		case !moduleRe.MatchString(r.module):
			return s, fmt.Sprintf("%s: what the status file names as its module is no module's name", r.signal)
		case r.state != "off":
			return s, fmt.Sprintf("%s names a module and is not off: not a status a warden writes", r.signal)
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
	young, unknownSignals := 0, 0
	// offWith: the rows the warden left out because their module is off, by
	// module, where the registry gives the row that very module.
	offWith := map[string]int{}
	offOK := map[string]bool{}
	for _, r := range s.rows {
		reading.States[r.signal] = r.state
		if e, ok := registry[r.signal]; ok && r.state == "off" && r.module != "" && r.module == e.Module {
			offWith[r.module]++
			offOK[r.signal] = true
		}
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
			// The one text of the file that can reach a record. A reading
			// carries a few and counts the rest: whoever writes the file
			// cannot fill a table that nobody may empty.
			if unknownSignals++; unknownSignals > maxUnknownSignals {
				reading.UnknownLeftOut++
				continue
			}
			e = ExpectedSignal{Kind: r.kind, Absence: "not in the registry the collector reads: no window is known for it"}
		}
		// By the cycle's own time, not the probe's: the file says what was
		// missing when the warden last looked.
		if time.Duration(s.ended-r.since)*time.Second <= e.Window {
			young++
			continue
		}
		// The kind is the registry's for a signal it holds, never the file's.
		reading.Lasting = append(reading.Lasting, LastingFinding{Signal: r.signal, Kind: e.Kind, FirstSeen: time.Unix(r.since, 0).UTC(), Window: e.Window, Absence: e.Absence})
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
		if e.Judged && !wardenStates[reading.States[signal]] && !offOK[signal] {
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
		if n := reading.UnknownLeftOut; n > 0 {
			parts = append(parts, fmt.Sprintf("%d more that the registry does not hold are counted and not recorded", n))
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
		looked, time.Duration(max(s.now-s.ended, 0))*time.Second, counts["present"], counts["manual"], counts["unknown"], young)
	if len(offWith) > 0 {
		var mods []string
		n := 0
		for m, c := range offWith {
			mods = append(mods, m)
			n += c
		}
		sort.Strings(mods)
		detail += fmt.Sprintf("; %d off with %s module (%s)", n, plural(n, "its", "their"), strings.Join(mods, ", "))
	}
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

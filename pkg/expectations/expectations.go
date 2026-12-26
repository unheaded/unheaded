// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package expectations reads config/monitoring/expectations.yaml, the registry
// of every signal the Kingdom expects to see (ADR-116 R2): each row says what
// is expected on which host, how long it may be silent, and what its absence
// means. The package refuses a bad file, fills the defaults in, takes the log
// sources in by inclusion, and says who evaluates each row (evaluators.go).
//
// coverage.go holds the gate: a unit, timer, container, scrape job, workflow,
// generated document, page, listener, backup or scheduler job with no row
// fails, and so does a row that names nothing in the tree. beat.go holds the
// wire type a warden sends. The fields are explained in wiki/Expectations.md.
package expectations

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"net/url"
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

	"unheaded/pkg/logsources"
)

// Schema is the only schema this package reads.
const Schema = "unheaded.monitoring.expectations/v1"

// The kinds a row may have.
const (
	KindScrape    = "scrape"
	KindSeries    = "series"
	KindUnit      = "unit"
	KindContainer = "container"
	KindTimer     = "timer"
	KindFile      = "file"
	KindArtifact  = "artifact"
	KindReady     = "ready"
	KindPage      = "page"
	KindLogSource = "log-source"
	KindVolume    = "volume"
	KindJob       = "job"
	KindWorkflow  = "workflow"
	KindHeartbeat = "heartbeat"
	KindDelivery  = "delivery"
)

// Kinds lists every kind.
var Kinds = []string{
	KindScrape, KindSeries, KindUnit, KindContainer, KindTimer, KindFile, KindArtifact, KindReady,
	KindPage, KindLogSource, KindVolume, KindJob, KindWorkflow, KindHeartbeat, KindDelivery,
}

// Window is a length of time in the registry's own form, <n>m, <n>h or <n>d,
// which PromQL reads as it stands.
type Window string

var windowRe = regexp.MustCompile(`^([0-9]{1,6})([mhd])$`)

// maxWindow bounds a window: a signal that may be silent for longer than a
// year and a bit is not expected.
const maxWindow = 400 * 24 * time.Hour

// maxPeriods bounds a window against the row's own cadence: a daily job that
// may be silent for a year satisfies the gate and can never be missing. A
// window of up to a day is let through whatever the cadence.
const maxPeriods = 10

// ParseWindow reads a window; zero, a sign and any other unit are refused.
func ParseWindow(s string) (time.Duration, error) {
	m := windowRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("%q is not <n>m, <n>h or <n>d", s)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, err
	}
	unit := map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	d := time.Duration(n) * unit
	if d <= 0 {
		return 0, fmt.Errorf("%q is zero", s)
	}
	if d > maxWindow {
		return 0, fmt.Errorf("%q is longer than 400d", s)
	}
	return d, nil
}

// Duration is the window's length, or 0 for an empty or malformed one. Every
// window of a loaded File is well formed.
func (w Window) Duration() time.Duration {
	d, err := ParseWindow(string(w))
	if err != nil {
		return 0
	}
	return d
}

func windowOf(d time.Duration) Window {
	switch {
	case d%(24*time.Hour) == 0:
		return Window(fmt.Sprintf("%dd", d/(24*time.Hour)))
	case d%time.Hour == 0:
		return Window(fmt.Sprintf("%dh", d/time.Hour))
	default:
		return Window(fmt.Sprintf("%dm", d/time.Minute))
	}
}

// VolumeRule is the baseline a volume row is held against: missing when the
// last hour is below Below times the median of the same hour over Over, once
// MinDays days of history exist.
type VolumeRule struct {
	Below   float64 `yaml:"below"`
	Of      string  `yaml:"of"`
	Over    Window  `yaml:"over"`
	MinDays int     `yaml:"min_days"`
}

// Defaults are the windows of a row that names none (Stevie, 2026-11-03,
// answer 4). Every one must be set in the file, none is assumed here, but for
// PlannedStopMax, which came later: a registry without it still loads.
type Defaults struct {
	HeartbeatMaxSilence Window `yaml:"heartbeat_max_silence"`
	TimerFactor         int    `yaml:"timer_factor"`
	DailyMaxSilence     Window `yaml:"daily_max_silence"`
	ReadyMaxSilence     Window `yaml:"ready_max_silence"`
	GapMaxAge           Window `yaml:"gap_max_age"`
	// ReviewAfter is how long a row may stay planned or waived before it is
	// named again.
	ReviewAfter Window `yaml:"review_after"`
	// HostUpLimit ends a window that counts host-up hours, by the wall clock.
	HostUpLimit Window `yaml:"host_up_limit"`
	// BootGrace is how long after a boot a rule does not call a host's whole
	// log silent: right after a boot nothing has been shipped yet. It may be
	// left out by a registry no rule is made from; `warden rules` refuses to
	// guess it.
	BootGrace Window `yaml:"boot_grace"`
	// PlannedStopMax is the longest planned-stop mark. planned-stop.sh reads
	// the same key and writes none that is longer; a generated rule honours
	// none. Read it with LongestPlannedStop.
	PlannedStopMax Window `yaml:"planned_stop_max"`
	// Ceilings bound max_silence by kind, for a row that has no cadence to be
	// held against: a unit that may be down for a year is never missing.
	// The entry "stated" is for a cadence that the tree does not show.
	Ceilings map[string]Window `yaml:"ceilings"`
	Volume   VolumeRule        `yaml:"volume"`
}

// LongestPlannedStop is PlannedStopMax, or 30 days for a registry without it
// (scripts/monitoring/planned-stop.sh assumes the same).
func (d Defaults) LongestPlannedStop() time.Duration {
	if d.PlannedStopMax == "" {
		return defaultPlannedStop
	}
	return d.PlannedStopMax.Duration()
}

// The states of a host's warden.
const (
	WardenPlanned = "planned" // no rule reads its series yet (D9)
	WardenLive    = "live"
	WardenNone    = "none" // the host has none; WatchedBy names who looks
)

// ceilingKinds are the kinds whose rows may have no cadence.
var ceilingKinds = []string{
	KindScrape, KindSeries, KindUnit, KindContainer, KindArtifact, KindReady, KindPage,
	KindLogSource, KindVolume, KindJob, KindHeartbeat, KindDelivery, statedCeiling,
}

const statedCeiling = "stated"

// A header value past these bounds would switch off what it stands for: no row
// would ever be missing, or none ever looked at again.
const (
	maxCeiling = 30 * 24 * time.Hour
	maxReview  = 180 * 24 * time.Hour
	maxHostUp  = 60 * 24 * time.Hour
	maxGrace   = 6 * time.Hour
	// A forgotten mark for "all" mutes a host until it ends.
	// planned-stop.sh has the same bound.
	maxPlannedStop = 90 * 24 * time.Hour
)

const defaultPlannedStop = 30 * 24 * time.Hour

// Day is a date, YYYY-MM-DD.
type Day string

// Time is the start of the day, UTC, or the zero time for no day.
func (d Day) Time() time.Time {
	t, err := time.Parse(time.DateOnly, string(d))
	if err != nil {
		return time.Time{}
	}
	return t
}

// check refuses what is not a day. Whether it has come yet is the gate's to say
// (Coverage): a host with a slow clock must still be able to read the file.
func (d Day) check() error {
	if _, err := time.Parse(time.DateOnly, string(d)); err != nil {
		return fmt.Errorf("since %q is not a day, YYYY-MM-DD", string(d))
	}
	return nil
}

// Host is one entry under hosts:.
type Host struct {
	Warden    string `yaml:"warden"`
	WatchedBy string `yaml:"watched_by"`
}

// Include names the lists the registry takes in instead of copying.
type Include struct {
	LogSources string `yaml:"log_sources"`
}

// Row is one expected signal on one host.
type Row struct {
	Signal string `yaml:"signal"` // <host>/<kind>/<name>, unique
	Host   string `yaml:"host"`
	Kind   string `yaml:"kind"`
	// Match is what to look for, by kind: a unit, a container, a scrape job, a
	// series selector, a path, a program's directory, a workflow file.
	Match   string `yaml:"match"`
	Cadence Window `yaml:"cadence"` // how often it is due
	// CadenceFrom says where a cadence comes from that no timer, cron line or
	// schedule file of the tree shows; max_silence then has a ceiling again.
	CadenceFrom string `yaml:"cadence_from"`
	MaxSilence  Window `yaml:"max_silence"` // how long it may be missing
	Absence     string `yaml:"absence"`     // what it means for a person
	Owner       string `yaml:"owner"`
	Runbook     string `yaml:"runbook"`
	Urgency     string `yaml:"urgency"` // none | ticket
	Status      string `yaml:"status"`  // expected | planned: <why> | waived: <why>
	Since       Day    `yaml:"since"`   // planned, waived: the day that was last decided; a gap: first known
	Decided     string `yaml:"decided"`
	Note        string `yaml:"note"`
	// Module is the optional module the row belongs to (modules/<name>,
	// ADR-149): nothing is owed while its switch is off.
	Module string `yaml:"module"`
	// Clock is what max_silence counts: wall (every hour) or host-up (only the
	// hours the host was up: File.ClockHost, Seen).
	Clock string `yaml:"clock"`
	// RuleHeld says why no rule is made for an expected row that a rule could
	// judge: what the rule would read is not on the host yet, so it would fire
	// from its first minute. The row stays owed, a warden still answers for
	// it, and it is named again after defaults.review_after, by RuleHeldSince.
	RuleHeld      string `yaml:"rule_held"`
	RuleHeldSince Day    `yaml:"rule_held_since"`

	Boot       string      `yaml:"boot"`        // unit, container: enabled | manual
	Scope      string      `yaml:"scope"`       // unit, timer: system (default) | user
	Outside    string      `yaml:"outside"`     // unit, timer, container: why the tree holds no file for it
	Runtime    string      `yaml:"runtime"`     // container: docker (default) | lxd
	Form       string      `yaml:"form"`        // series: present | timestamp | over; volume: counter | gauge
	Over       string      `yaml:"over"`        // series, form over: the PromQL that is true when there is too much
	ProducedBy string      `yaml:"produced_by"` // series, volume, file: the unit or container that makes it; scrape: the container that answers
	MinVolume  float64     `yaml:"min_volume"`  // file: bytes; volume: the least median worth judging
	Account    string      `yaml:"account"`     // file: the account that must own it, a name of the host's or a number
	Volume     *VolumeRule `yaml:"volume"`      // volume: this row's own baseline
	Series     string      `yaml:"series"`      // job: the scheduler's last-success series
	Refused    string      `yaml:"refused"`     // job "*": the series that is there for every job, 1 for a refused one

	URL          string `yaml:"url"`           // scrape, ready, page, job "*": what the host's warden asks
	TLSName      string `yaml:"tls_name"`      // ... and the name its certificate must carry, when not the address
	ExpectStatus []int  `yaml:"expect_status"` // page: statuses that mean present, besides the kind's own
	DependsOn    string `yaml:"depends_on"`    // ready: a unit started by hand; the row waits while it is not
	// WaitsFor is the scrape row of what the program cannot work without
	// (ready), or of what answers at the same address (scrape): while that
	// target is down or gone its own row says so, and this row's rule does not.
	WaitsFor string `yaml:"waits_for"`
	Behind   string `yaml:"behind"`   // page: a row started by hand; while it is not, the page is named as waiting for it
	HandWhy  string `yaml:"hand_why"` // ... and why it hangs on a unit that starts another program
	Service  string `yaml:"service"`  // ready: the service label of its readiness gauge
	Job      string `yaml:"job"`      // ready: the scrape job that carries the gauge
	Instance string `yaml:"instance"` // scrape, ready: one target of a job that has several

	Generator string   `yaml:"generator"` // artifact: the script that writes it
	Inputs    []string `yaml:"inputs"`    // artifact: what it is made from
	Mirrors   string   `yaml:"mirrors"`   // artifact: the document it is a copy of
	// Compare is the command of the repository that judges the document by
	// what it and its inputs hold, and writes nothing: a script under
	// scripts/ and its flags, which the gate runs, so a changed one is read
	// as code (scripts/check-artifact-freshness.sh).
	Compare string `yaml:"compare"`
	// AgeOnly says why a document with inputs has no compare: it is kept by
	// hand, or what makes it cannot be told apart from everything else. Such
	// a row is judged by its age alone (it may not be older than its window
	// while its inputs have changed since), which is the weak kind: its
	// window is to be one that a normal month does not break.
	AgeOnly string `yaml:"age_only"`

	// Set for a row taken in from the log sources.
	LogKind string `yaml:"-"` // journal-unit, syslog-device, ...
	LogID   string `yaml:"-"` // the id in sources.yaml, which the relay's gauge carries
	Cause   string `yaml:"-"` // a gap: why it does not arrive, the same words on every row of one cause
}

// File is the registry.
type File struct {
	Schema   string          `yaml:"schema"`
	Defaults Defaults        `yaml:"defaults"`
	Hosts    map[string]Host `yaml:"hosts"`
	Include  Include         `yaml:"include"`
	// OnHosts names, for every <kind>/<name> on more than one host and every
	// instance of a template unit, the hosts that must have the row: the tree
	// cannot tell where a unit is installed.
	OnHosts map[string][]string `yaml:"on_hosts"`
	Rows    []Row               `yaml:"expectations"`
}

// Options says where a registry is being read.
type Options struct {
	// Root is the repository. Empty means an installed copy on a host, where
	// the runbooks and the tree are not there to be looked at.
	Root string
	// LogSources replaces include.log_sources, whose path is the repository's.
	LogSources string
}

// maxFile bounds what Load reads.
const maxFile = 4 << 20

// Load reads, completes and validates a registry. The error joins every
// finding, so one run names every problem.
func Load(file string, opt Options) (*File, error) {
	raw, err := readBounded(file)
	if err != nil {
		return nil, err
	}
	f := &File{}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(f); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := dec.Decode(&yaml.Node{}); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: more than one document; only the first would be read", file)
	}
	if f.Schema != Schema {
		return nil, fmt.Errorf("%s: schema %q, want %q", file, f.Schema, Schema)
	}
	if len(f.Rows) == 0 {
		return nil, fmt.Errorf("%s: no expectations; refusing to pass vacuously", file)
	}
	errs := f.validateHead()
	for i := range f.Rows {
		f.fill(&f.Rows[i])
	}
	errs = append(errs, f.Validate(opt.Root)...)

	src := opt.LogSources
	if src == "" {
		src = f.Include.LogSources
		if src != "" && opt.Root != "" {
			src = filepath.Join(opt.Root, src)
		}
	}
	if src == "" {
		errs = append(errs, errors.New("include.log_sources is empty: the log sources would be missing without a word"))
	} else if sources, err := logsources.Load(src); err != nil {
		errs = append(errs, fmt.Errorf("include.log_sources: %w", err))
	} else {
		errs = append(errs, f.includeLogSources(sources)...)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s: %w", file, errors.Join(errs...))
	}
	return f, nil
}

// readBounded reads one file whole, through os.Root, so that a link in a
// directory cannot lead out of it.
func readBounded(file string) ([]byte, error) {
	return readIn(filepath.Dir(file), filepath.Base(file))
}

func readIn(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	r, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	raw, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxFile {
		return nil, fmt.Errorf("%s: larger than %d bytes", name, maxFile)
	}
	return raw, nil
}

// fill gives a row the values it leaves out: its window from the defaults and
// its own cadence. A value the row states is never touched.
func (f *File) fill(r *Row) {
	if r.Urgency == "" {
		r.Urgency = "none"
	}
	if r.Status == "" {
		r.Status = StatusExpected
	}
	if r.Kind == KindVolume && r.Volume == nil {
		v := f.Defaults.Volume
		r.Volume = &v
	}
	if (r.Kind == KindUnit || r.Kind == KindTimer) && r.Scope == "" {
		r.Scope = "system"
	}
	if r.Kind == KindContainer && r.Runtime == "" {
		r.Runtime = "docker"
	}
	if r.Clock == "" {
		r.Clock = ClockWall
	}
	if r.MaxSilence != "" {
		return
	}
	switch r.Kind {
	case KindHeartbeat:
		r.MaxSilence = f.Defaults.HeartbeatMaxSilence
	case KindDelivery:
		r.MaxSilence = f.Defaults.DailyMaxSilence
	case KindScrape, KindUnit, KindContainer, KindReady, KindPage:
		r.MaxSilence = f.Defaults.ReadyMaxSilence
	case KindTimer, KindFile, KindSeries, KindArtifact:
		c := r.Cadence.Duration()
		switch c {
		case 0: // Validate names it
		case 24 * time.Hour:
			r.MaxSilence = f.Defaults.DailyMaxSilence
		default:
			r.MaxSilence = windowOf(c * time.Duration(f.Defaults.TimerFactor))
		}
	case KindJob, KindWorkflow: // twice the period, daily ones too: a slot may be skipped once
		if c := r.Cadence.Duration(); c > 0 {
			r.MaxSilence = windowOf(2 * c)
		}
	}
}

// The values of clock.
const (
	ClockWall   = "wall"
	ClockHostUp = "host-up"
)

// StatusExpected is the status of a row that is owed.
const StatusExpected = "expected"

var (
	hostRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	signalRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}/[a-z][a-z-]{0,15}/[A-Za-z0-9][A-Za-z0-9@._-]{0,63}$`)
	dottedQuad  = regexp.MustCompile(`[0-9]{1,3}(\.[0-9]{1,3}){3}`)
	unitRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@:._-]*\.(service|path|socket|target|slice|mount)$`)
	timerRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@:._-]*\.timer$`)
	containerRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	seriesRe    = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*(\{[^{}]*\})?$`)
	programRe   = regexp.MustCompile(`^(cmd|services)/[a-z0-9][a-z0-9-]*$`)
	nameRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]*$`)
	accountRe   = regexp.MustCompile(`^([a-z_][a-z0-9_-]{0,31}|[0-9]{1,10})$`)
	// artifactCompareRe: what an artifact's compare may be. No "..", nothing a shell
	// would read: the gate runs the words as they stand.
	artifactCompareRe = regexp.MustCompile(`^scripts/[A-Za-z0-9][A-Za-z0-9_-]*(/[A-Za-z0-9][A-Za-z0-9_-]*)*(\.[a-z]{1,4})?( --[a-z][a-z0-9-]*){0,4}$`)
)

// ValidSignal reports whether s has the form <host>/<kind>/<name>, short
// enough for a beat and with no address in it: a signal id is a label, a line
// of the daily mail and part of what one host tells the other.
func ValidSignal(s string) bool {
	return signalRe.MatchString(s) && !dottedQuad.MatchString(s)
}

// OneLine reports whether s is text of one line: valid UTF-8 with no control
// character and none of the line breaks YAML knows beside the newline (U+0085,
// U+2028, U+2029). A registry string goes into a generated rule file; one of
// those in it would end a scalar there, and a file that does not parse
// silences every rule in it.
func OneLine(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(c rune) bool {
		return unicode.IsControl(c) || c == 0x2028 || c == 0x2029
	})
}

// forKinds says which kinds may carry a field that is not every row's.
var forKinds = []struct {
	field string
	set   func(Row) bool
	kinds []string
}{
	{"cadence", func(r Row) bool { return r.Cadence != "" }, []string{KindTimer, KindFile, KindSeries, KindJob, KindWorkflow}},
	{"boot", func(r Row) bool { return r.Boot != "" }, []string{KindUnit, KindContainer}},
	{"scope", func(r Row) bool { return r.Scope != "" }, []string{KindUnit, KindTimer}},
	{"runtime", func(r Row) bool { return r.Runtime != "" }, []string{KindContainer}},
	{"clock host-up", func(r Row) bool { return r.Clock == ClockHostUp }, []string{KindTimer, KindSeries, KindFile, KindJob, KindLogSource}},
	{"outside", func(r Row) bool { return r.Outside != "" }, []string{KindUnit, KindTimer, KindContainer}},
	{"form", func(r Row) bool { return r.Form != "" }, []string{KindSeries, KindVolume}},
	{"over", func(r Row) bool { return r.Over != "" }, []string{KindSeries}},
	{"produced_by", func(r Row) bool { return r.ProducedBy != "" }, []string{KindSeries, KindVolume, KindFile, KindScrape}},
	{"min_volume", func(r Row) bool { return r.MinVolume != 0 }, []string{KindFile, KindVolume}},
	{"account", func(r Row) bool { return r.Account != "" }, []string{KindFile}},
	{"volume", func(r Row) bool { return r.Volume != nil }, []string{KindVolume}},
	{"series", func(r Row) bool { return r.Series != "" }, []string{KindJob}},
	{"refused", func(r Row) bool { return r.Refused != "" }, []string{KindJob}},
	{"url", func(r Row) bool { return r.URL != "" }, []string{KindScrape, KindReady, KindPage, KindJob}},
	{"tls_name", func(r Row) bool { return r.TLSName != "" }, []string{KindScrape, KindReady, KindPage}},
	{"expect_status", func(r Row) bool { return len(r.ExpectStatus) > 0 }, []string{KindPage}},
	{"depends_on", func(r Row) bool { return r.DependsOn != "" }, []string{KindReady}},
	{"waits_for", func(r Row) bool { return r.WaitsFor != "" }, []string{KindReady, KindScrape}},
	{"behind", func(r Row) bool { return r.Behind != "" }, []string{KindPage}},
	{"service", func(r Row) bool { return r.Service != "" }, []string{KindReady}},
	{"job", func(r Row) bool { return r.Job != "" }, []string{KindReady}},
	{"instance", func(r Row) bool { return r.Instance != "" }, []string{KindScrape, KindReady}},
	{"generator", func(r Row) bool { return r.Generator != "" }, []string{KindArtifact}},
	{"inputs", func(r Row) bool { return len(r.Inputs) > 0 }, []string{KindArtifact}},
	{"mirrors", func(r Row) bool { return r.Mirrors != "" }, []string{KindArtifact}},
	{"compare", func(r Row) bool { return r.Compare != "" }, []string{KindArtifact}},
	{"age_only", func(r Row) bool { return r.AgeOnly != "" }, []string{KindArtifact}},
}

func (f *File) validateHead() []error {
	var errs []error
	d := f.Defaults
	for _, w := range []struct {
		name string
		v    Window
	}{
		{"heartbeat_max_silence", d.HeartbeatMaxSilence}, {"daily_max_silence", d.DailyMaxSilence},
		{"ready_max_silence", d.ReadyMaxSilence}, {"gap_max_age", d.GapMaxAge},
		{"review_after", d.ReviewAfter}, {"host_up_limit", d.HostUpLimit},
	} {
		if _, err := ParseWindow(string(w.v)); err != nil {
			errs = append(errs, fmt.Errorf("defaults.%s: %w", w.name, err))
		}
	}
	atMost := func(name string, v Window, most time.Duration) {
		if v.Duration() > most {
			errs = append(errs, fmt.Errorf("defaults.%s: %s, at most %s", name, v, windowOf(most)))
		}
	}
	atMost("gap_max_age", d.GapMaxAge, maxReview)
	atMost("review_after", d.ReviewAfter, maxReview)
	atMost("host_up_limit", d.HostUpLimit, maxHostUp)
	if d.BootGrace != "" {
		if _, err := ParseWindow(string(d.BootGrace)); err != nil {
			errs = append(errs, fmt.Errorf("defaults.boot_grace: %w", err))
		}
		atMost("boot_grace", d.BootGrace, maxGrace)
	}
	if d.PlannedStopMax != "" {
		if _, err := ParseWindow(string(d.PlannedStopMax)); err != nil {
			errs = append(errs, fmt.Errorf("defaults.planned_stop_max: %w", err))
		}
		atMost("planned_stop_max", d.PlannedStopMax, maxPlannedStop)
	}
	for _, k := range ceilingKinds {
		if _, err := ParseWindow(string(d.Ceilings[k])); err != nil {
			errs = append(errs, fmt.Errorf("defaults.ceilings.%s: %w", k, err))
		}
		atMost("ceilings."+k, d.Ceilings[k], maxCeiling)
	}
	for _, k := range sortedKeys(d.Ceilings) {
		if !slices.Contains(ceilingKinds, k) {
			errs = append(errs, fmt.Errorf("defaults.ceilings: %q is no kind that takes one", k))
		}
	}
	if d.TimerFactor < 1 || d.TimerFactor > 10 {
		errs = append(errs, fmt.Errorf("defaults.timer_factor: %d is not 1 to 10", d.TimerFactor))
	}
	if err := d.Volume.validate(); err != nil {
		errs = append(errs, fmt.Errorf("defaults.volume: %w", err))
	}
	if len(f.Hosts) == 0 {
		errs = append(errs, errors.New("hosts: is empty"))
	}
	for _, name := range sortedKeys(f.Hosts) {
		h := f.Hosts[name]
		if !hostRe.MatchString(name) {
			errs = append(errs, fmt.Errorf("hosts: %q is not a host name", name))
		}
		switch h.Warden {
		case WardenPlanned, WardenLive:
			if h.WatchedBy != "" {
				errs = append(errs, fmt.Errorf("hosts.%s: a host with a warden of its own takes no watched_by", name))
			}
		case WardenNone:
			if w, ok := f.Hosts[h.WatchedBy]; !ok || w.Warden == WardenNone {
				errs = append(errs, fmt.Errorf("hosts.%s: warden none needs watched_by, a host that has a warden", name))
			}
		default:
			errs = append(errs, fmt.Errorf("hosts.%s: warden %q is not planned, live or none", name, h.Warden))
		}
	}
	return errs
}

func (v VolumeRule) validate() error {
	var errs []error
	if !(v.Below > 0 && v.Below < 1) { // written so that NaN fails too
		errs = append(errs, fmt.Errorf("below %v is not between 0 and 1", v.Below))
	}
	if v.Of != "median" {
		errs = append(errs, fmt.Errorf("of %q is not median", v.Of))
	}
	d, err := ParseWindow(string(v.Over))
	if err != nil {
		errs = append(errs, fmt.Errorf("over: %w", err))
	} else if v.MinDays < 1 || time.Duration(v.MinDays)*24*time.Hour > d {
		errs = append(errs, fmt.Errorf("min_days %d is not 1 to the days of over (%s)", v.MinDays, v.Over))
	}
	return errors.Join(errs...)
}

// Validate checks every row on its own and the signals across rows. root is
// the repository, for the runbook links; empty skips those.
func (f *File) Validate(root string) []error {
	var errs []error
	seen := map[string]bool{}
	links := map[string]error{}
	first := map[string]string{} // what a series row reads: the row that reads it
	for i, r := range f.Rows {
		where := fmt.Sprintf("row %d (%s)", i+1, r.Signal)
		for _, err := range f.validateRow(r) {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
		if seen[r.Signal] {
			errs = append(errs, fmt.Errorf("%s: duplicate signal", where))
		}
		seen[r.Signal] = true
		for _, l := range []struct{ field, signal string }{{"depends_on", r.DependsOn}, {"behind", r.Behind}} {
			if l.signal == "" {
				continue
			}
			d, ok := f.Row(l.signal)
			if !ok || d.Kind != KindUnit || d.Host != r.Host || d.Boot != BootManual || !d.Owed() {
				errs = append(errs, fmt.Errorf("%s: %s %q is not an expected unit row of the same host with boot: manual; nothing else explains an absence", where, l.field, l.signal))
			}
		}
		if err := f.checkWaitsFor(r); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
		if r.Kind == KindScrape && r.ProducedBy != "" {
			if _, ok := f.Container(r.Host, r.ProducedBy); !ok {
				errs = append(errs, fmt.Errorf("%s: produced_by %q is not an expected container row of the same host; a planned stop names a container, and nothing else ties one to a target", where, r.ProducedBy))
			}
		}
		if r.Kind == KindSeries || r.Kind == KindVolume {
			key := strings.Join([]string{r.Kind, r.Form, r.Match}, " ")
			if other, ok := first[key]; ok {
				errs = append(errs, fmt.Errorf("%s: same match as %s: one of the two reads the wrong host, or is one too many", where, other))
			} else {
				first[key] = r.Signal
			}
		}
		if root != "" {
			err, done := links[r.Runbook]
			if !done {
				err = checkRunbook(root, r.Runbook)
				links[r.Runbook] = err
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: runbook: %w", where, err))
			}
		}
	}
	return errs
}

// checkWaitsFor holds waits_for to a row that speaks for itself: an expected
// scrape row of the same host whose rule is made and loaded wherever this
// row's is, and that waits for nothing in its turn. Else both would be quiet.
func (f *File) checkWaitsFor(r Row) error {
	if r.WaitsFor == "" {
		return nil
	}
	d, ok := f.Row(r.WaitsFor)
	switch {
	case !ok || d.Kind != KindScrape || d.Host != r.Host || !d.Owed():
		return fmt.Errorf("waits_for %q is not an expected scrape row of the same host; nothing else says that it is away", r.WaitsFor)
	case d.Signal == r.Signal || (r.Kind == KindReady && d.Match == r.Job):
		return fmt.Errorf("waits_for %q is the row's own target", r.WaitsFor)
	case d.RuleHeld != "":
		return fmt.Errorf("waits_for %q has its rule held back (rule_held): nobody would say that it is away", r.WaitsFor)
	case d.Module != "" && d.Module != r.Module:
		return fmt.Errorf("waits_for %q belongs to module %s: with its switch off nobody would say that it is away", r.WaitsFor, d.Module)
	case d.WaitsFor != "":
		return fmt.Errorf("waits_for %q waits for %q itself: name that one", r.WaitsFor, d.WaitsFor)
	case r.Kind == KindReady && r.Service == "":
		return errors.New("waits_for is read by the rule on the readiness gauge: it needs service and job")
	}
	return nil
}

// Container returns the expected container row of a host by the container's
// name: the name a planned stop is marked with (scripts/monitoring/planned-stop.sh).
func (f *File) Container(host, name string) (Row, bool) {
	for _, r := range f.Rows {
		if r.Kind == KindContainer && r.Host == host && r.Match == name && r.Owed() {
			return r, true
		}
	}
	return Row{}, false
}

// The values of boot.
const (
	BootEnabled = "enabled"
	BootManual  = "manual" // started by hand, by a ruling: not started is said, not reported missing
)

func (f *File) validateRow(r Row) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if !slices.Contains(Kinds, r.Kind) {
		bad("kind %q is not one of %s", r.Kind, strings.Join(Kinds, ", "))
	}
	if r.Kind == KindLogSource && r.Match != AnySource {
		bad("a log source is a row of %s, not of this file: one list, not two", f.Include.LogSources)
	}
	if _, ok := f.Hosts[r.Host]; !ok {
		bad("host %q is not under hosts:", r.Host)
	}
	if !ValidSignal(r.Signal) {
		bad("signal %q is not <host>/<kind>/<name>, at most 64 letters, digits and @._- in the name and no address", r.Signal)
	} else if !strings.HasPrefix(r.Signal, r.Host+"/"+r.Kind+"/") {
		bad("signal %q does not start with its own host and kind, %s/%s/", r.Signal, r.Host, r.Kind)
	}
	// Every string of a row ends up in a label, an annotation or an
	// expression of a generated rule file, and in a line of a mail.
	texts := []struct {
		name, v string
		max     int
	}{
		{"match", r.Match, 300}, {"absence", r.Absence, 300}, {"owner", r.Owner, 64}, {"status", r.Status, 300}, {"note", r.Note, 600},
		{"over", r.Over, 600}, {"decided", r.Decided, 200}, {"cadence_from", r.CadenceFrom, 200}, {"hand_why", r.HandWhy, 200},
		{"rule_held", r.RuleHeld, 300}, {"runbook", r.Runbook, 200}, {"outside", r.Outside, 300}, {"produced_by", r.ProducedBy, 200},
		{"series", r.Series, 300}, {"refused", r.Refused, 300}, {"url", r.URL, 300}, {"tls_name", r.TLSName, 200},
		{"depends_on", r.DependsOn, 200}, {"waits_for", r.WaitsFor, 200}, {"behind", r.Behind, 200}, {"service", r.Service, 200}, {"job", r.Job, 200},
		{"instance", r.Instance, 200}, {"generator", r.Generator, 300}, {"mirrors", r.Mirrors, 300},
		{"compare", r.Compare, 300}, {"age_only", r.AgeOnly, 300},
	}
	for _, in := range r.Inputs {
		texts = append(texts, struct {
			name, v string
			max     int
		}{"inputs", in, 300})
	}
	for _, t := range texts {
		if len(t.v) > t.max || !OneLine(t.v) {
			bad("%s is longer than %d bytes or not one line", t.name, t.max)
		}
	}
	name := r.Signal[strings.LastIndex(r.Signal, "/")+1:]
	if a := strings.TrimSpace(r.Absence); len(a) < 20 || a == r.Signal || a == name || a == r.Match {
		bad("absence must say in plain words what it means that this is missing (20 characters at least)")
	}
	if strings.TrimSpace(r.Owner) == "" {
		bad("owner is empty")
	}
	switch r.Urgency {
	case "none", "ticket":
	case "page":
		bad("urgency page takes Stevie's word and a change to this check (ADR-100)")
	default:
		bad("urgency %q is not none or ticket", r.Urgency)
	}
	if err := checkStatus(r.Status, r.Since); err != nil {
		errs = append(errs, err)
	}
	if r.Clock != ClockWall && r.Clock != ClockHostUp {
		bad("clock %q is not wall or host-up", r.Clock)
	}
	for _, k := range forKinds {
		if k.set(r) && !slices.Contains(k.kinds, r.Kind) {
			bad("%s means nothing for a %s row", k.field, r.Kind)
		}
	}
	if r.Module != "" && !hostRe.MatchString(r.Module) {
		bad("module %q is not a module's name", r.Module)
	}
	errs = append(errs, r.validateWindows(f.Defaults.Ceilings)...)
	errs = append(errs, r.validateByKind()...)
	if len(errs) == 0 && r.Owed() && len(f.possible(r)) == 0 {
		bad("nothing could ever evaluate it: %s", f.whyNot(r))
	}
	errs = append(errs, f.validateHeld(r)...)
	return errs
}

// validateHeld holds rule_held to what it is for: an expected row, a rule
// that could judge it, a reason, and the day, so that it is looked at again.
func (f *File) validateHeld(r Row) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if r.RuleHeld == "" {
		if r.RuleHeldSince != "" {
			bad("rule_held_since means nothing without rule_held")
		}
		return errs
	}
	if len(strings.TrimSpace(r.RuleHeld)) < 8 {
		bad("rule_held must say why no rule is made for the row (8 characters at least)")
	}
	if !r.Owed() {
		bad("rule_held on a row that is not expected: its status already says that nothing judges it")
	} else if !slices.ContainsFunc(f.possible(r), func(e Evaluator) bool { return e.Where == InStack }) {
		bad("rule_held where no rule could judge the row")
	}
	if r.RuleHeldSince == "" {
		bad("rule_held needs rule_held_since: <YYYY-MM-DD>, the day it was decided, or it is never looked at again")
	} else if err := r.RuleHeldSince.check(); err != nil {
		bad("rule_held_%w", err)
	}
	return errs
}

func checkStatus(s string, since Day) error {
	if s == StatusExpected {
		if since != "" {
			return errors.New("since means nothing for an expected row")
		}
		return nil
	}
	word, why, ok := strings.Cut(s, ":")
	if !ok || (word != "planned" && word != "waived") {
		return fmt.Errorf("status %q is not expected, \"planned: <why>\" or \"waived: <why>\"", s)
	}
	if len(strings.TrimSpace(why)) < 8 {
		return fmt.Errorf("status %q needs a reason: a waiver stays in sight", s)
	}
	if since == "" {
		return fmt.Errorf("status %s needs since: <YYYY-MM-DD>, the day it was decided, or it is never looked at again", word)
	}
	return since.check()
}

// needCadence are the kinds judged by a time of last success or of last
// change: without a period nothing says which age is too old.
func (r Row) needCadence() bool {
	switch r.Kind {
	case KindTimer, KindFile, KindWorkflow:
		return true
	case KindJob:
		return r.Match != AnyJob
	case KindSeries:
		return r.Form == "timestamp"
	}
	return false
}

func (r Row) validateWindows(ceilings map[string]Window) []error {
	var errs []error
	cad, cadErr := time.Duration(0), error(nil)
	if r.Cadence != "" {
		if cad, cadErr = ParseWindow(string(r.Cadence)); cadErr != nil {
			errs = append(errs, fmt.Errorf("cadence: %w", cadErr))
		}
	}
	if r.Cadence == "" && r.Owed() && r.needCadence() {
		return []error{fmt.Errorf("a %s row needs its cadence", strings.TrimSpace(r.Kind+" "+r.Form))}
	}
	if r.MaxSilence == "" {
		switch {
		case !r.Owed(): // nothing is timed
		default:
			errs = append(errs, errors.New("max_silence is empty and no default fits: give it, or a cadence"))
		}
		return errs
	}
	sil, err := ParseWindow(string(r.MaxSilence))
	if err != nil {
		return append(errs, fmt.Errorf("max_silence: %w", err))
	}
	if cad > 0 && sil < cad {
		errs = append(errs, fmt.Errorf("max_silence %s is shorter than its cadence %s: it would be missing between two good runs", r.MaxSilence, r.Cadence))
	}
	if cad > 0 && sil > max(maxPeriods*cad, 24*time.Hour) {
		errs = append(errs, fmt.Errorf("max_silence %s is more than %d times its cadence %s: it could hardly ever be missing", r.MaxSilence, maxPeriods, r.Cadence))
	}
	name := r.Kind
	if r.CadenceFrom != "" {
		name = statedCeiling
	}
	// validateHead names a ceiling left out.
	if ceiling := ceilings[name].Duration(); (cad == 0 || r.CadenceFrom != "") && ceiling > 0 && sil > ceiling {
		errs = append(errs, fmt.Errorf("max_silence %s is over the ceiling %s, %s (defaults.ceilings): it could hardly ever be missing", r.MaxSilence, name, windowOf(ceiling)))
	}
	return errs
}

func (r Row) validateByKind() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	matches := func(re *regexp.Regexp, what string) {
		if !re.MatchString(r.Match) {
			bad("match %q is not %s", r.Match, what)
		}
	}
	oneOf := func(field, v string, want ...string) {
		if !slices.Contains(want, v) {
			bad("%s %q is not %s", field, v, strings.Join(want, " or "))
		}
	}
	if r.Outside != "" && len(strings.TrimSpace(r.Outside)) < 8 {
		bad("outside must say why the tree holds no file for it")
	}
	if r.Cadence != "" && ((r.Kind == KindSeries && r.Form != "timestamp") || (r.Kind == KindJob && r.Match == AnyJob)) {
		bad("cadence means nothing for a %s row with %s", r.Kind, map[bool]string{true: "form: " + r.Form, false: "match: " + r.Match}[r.Kind == KindSeries])
	}
	if r.CadenceFrom != "" && (r.Cadence == "" || len(strings.TrimSpace(r.CadenceFrom)) < 8) {
		bad("cadence_from says where a cadence comes from: it needs one, and 8 characters")
	}
	if r.HandWhy != "" && ((r.DependsOn == "" && r.Behind == "") || len(strings.TrimSpace(r.HandWhy)) < 8) {
		bad("hand_why goes with depends_on or behind, and needs 8 characters")
	}
	if r.MinVolume < 0 || math.IsNaN(r.MinVolume) || math.IsInf(r.MinVolume, 0) {
		bad("min_volume %v is not a positive number", r.MinVolume)
	}
	if r.URL != "" {
		if err := checkURL(r.URL); err != nil {
			bad("url: %w", err)
		}
	}
	for _, s := range r.ExpectStatus {
		if s < 200 || s > 499 {
			bad("expect_status %d is not 200 to 499: a server's own failure is never presence", s)
		}
	}
	switch r.Kind {
	case KindUnit:
		matches(unitRe, "a .service, .path, .socket, .target, .slice or .mount unit")
		if r.Owed() && template(r.Match) == r.Match && strings.Contains(r.Match, "@") {
			bad("match %q is a template: only an instance of it can run", r.Match)
		}
		oneOf("scope", r.Scope, "system", "user")
		if r.Owed() {
			oneOf("boot", r.Boot, BootEnabled, BootManual)
		}
	case KindContainer:
		matches(containerRe, "a container name")
		oneOf("runtime", r.Runtime, "docker", "lxd")
		if r.Runtime == "lxd" && r.Outside == "" {
			bad("an lxd container is in no compose file: outside: says what makes it")
		}
		if r.Owed() {
			oneOf("boot", r.Boot, BootEnabled, BootManual)
		}
	case KindTimer:
		matches(timerRe, "a .timer unit")
		if r.Owed() && template(r.Match) == r.Match && strings.Contains(r.Match, "@") {
			bad("match %q is a template: only an instance of it can fire", r.Match)
		}
		oneOf("scope", r.Scope, "system", "user")
	case KindSeries:
		matches(seriesRe, "a series name with at most one set of label matchers")
		oneOf("form", r.Form, "present", "timestamp", "over")
		if (r.Form == "over") != (strings.TrimSpace(r.Over) != "") {
			bad("form over and an over: expression go together")
		} else if r.Form == "over" {
			if err := checkOver(r.Over, r.Match); err != nil {
				bad("over: %w", err)
			}
		}
		if r.ProducedBy == "" {
			bad("produced_by is empty: name the unit or container that makes it")
		}
	case KindVolume:
		matches(seriesRe, "a series name with at most one set of label matchers")
		oneOf("form", r.Form, "counter", "gauge")
		if r.Volume != nil {
			if err := r.Volume.validate(); err != nil {
				bad("volume: %w", err)
			}
		}
		if !(r.MinVolume > 0) {
			bad("min_volume is empty: say below which median a drop is not worth judging")
		}
		if r.ProducedBy == "" {
			bad("produced_by is empty: name the unit or container that makes it")
		}
	case KindFile:
		if !path.IsAbs(r.Match) || path.Clean(r.Match) != r.Match || r.Match == "/" {
			bad("match %q is not a clean absolute path", r.Match)
		}
		if r.ProducedBy == "" {
			bad("produced_by is empty: name the unit or container that makes it")
		}
		if r.Account != "" && !accountRe.MatchString(r.Account) {
			bad("account %q is not an account's name or number", r.Account)
		}
	case KindArtifact:
		for _, p := range append([]string{r.Match, r.Generator, r.Mirrors}, r.Inputs...) {
			if p != "" && !filepath.IsLocal(p) {
				bad("%q is not a path inside the repository", p)
			}
		}
		if r.Match == "" {
			bad("match is empty")
		}
		// The gate runs it: a script of the repository and flags, never a
		// line for a shell.
		if r.Compare != "" && !artifactCompareRe.MatchString(r.Compare) {
			bad("compare %q is not a script under scripts/ with its flags (scripts/<name> [--flag]...)", r.Compare)
		}
		// A document's inputs are judged by what they hold (compare), never
		// by the dates of their commits; a document nothing can make anew
		// says so, and is judged by its own age.
		switch {
		case r.AgeOnly == "":
			if r.Owed() && len(r.Inputs) > 0 && r.Compare == "" {
				bad("an artifact with inputs: needs compare: or age_only: (why nothing can make it anew): the date of an input's commit says nothing of what it holds")
			}
		case len(strings.TrimSpace(r.AgeOnly)) < 12:
			bad("age_only must say why the document has no compare (12 characters at least)")
		case r.Mirrors != "":
			bad("age_only and mirrors: a mirror is judged by what it holds, not by its age")
		case r.Compare != "":
			bad("age_only and compare: a document that can be compared is not judged by its age")
		}
		// A mirror is held to the table rows of its original; a document
		// with no such rows needs a command that knows its form.
		if r.Owed() && r.Mirrors != "" && r.Compare == "" &&
			(path.Ext(r.Match) != ".md" || path.Ext(r.Mirrors) != ".md") {
			bad("a mirror that is not Markdown needs compare: only table rows are held by themselves")
		}
		if r.Owed() && len(r.Inputs) == 0 && r.Mirrors == "" {
			bad("an artifact needs inputs: or mirrors:, or its age says nothing")
		}
	case KindReady, KindPage:
		if !programRe.MatchString(r.Match) {
			bad("match %q is not a program's directory, cmd/<name> or services/<name>", r.Match)
		}
		if (r.Job == "") != (r.Service == "") {
			bad("job and service go together: the scrape job that carries the gauge, and its label")
		}
		if r.Kind == KindReady && r.URL != "" && !strings.HasSuffix(r.URL, "/ready") {
			bad("url %q does not end in /ready: a program that is alive and cannot do its work answers 200 on /health", r.URL)
		}
	case KindJob:
		if r.Match != AnyJob {
			matches(nameRe, "a job name")
		}
		if !seriesRe.MatchString(r.Series) {
			bad("series %q is not the scheduler's last-success series", r.Series)
		}
		if (r.Match == AnyJob) != (r.Refused != "" && r.URL != "") || (r.Refused == "") != (r.URL == "") {
			bad("url: and refused: go with match \"*\", and it needs both: where the running scheduler lists its jobs")
		}
		if r.Refused != "" && !seriesRe.MatchString(r.Refused) {
			bad("refused %q is not a series", r.Refused)
		}
	case KindWorkflow:
		if !nameRe.MatchString(r.Match) || (path.Ext(r.Match) != ".yml" && path.Ext(r.Match) != ".yaml") {
			bad("match %q is not a workflow file's name", r.Match)
		}
	case KindLogSource: // AnySource; the others come by inclusion
		if r.Clock != ClockWall {
			bad("a host whose whole log stops has no hours that count: clock is wall")
		}
		if r.MaxSilence.Duration() > 24*time.Hour {
			bad("max_silence %s: a whole host is silent for no longer than a day", r.MaxSilence)
		}
	case KindHeartbeat, KindDelivery:
		matches(seriesRe, "the series that carries it")
	case KindScrape:
		matches(nameRe, "a scrape job")
	}
	return errs
}

// AnySource is the match of the one log-source row a host has in this file: it
// stands for all of them together. Each source counts the hours its host
// is up against its own window, days for many: a host that stops shipping has
// to be seen in minutes.
const AnySource = "*"

// AnyJob is the match of the row that stands for every job a running scheduler
// has, those added at run time among them.
const AnyJob = "*"

var (
	promString = regexp.MustCompile(`"(\\.|[^"\\])*"|'(\\.|[^'\\])*'`)
	promWord   = regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*`)
	promLabels = regexp.MustCompile(`\{[^{}]*\}`)
	hostLabel  = regexp.MustCompile(`\b(?:host|exported_host|instance)\s*=\s*"[^"]+"`)
	compareRe  = regexp.MustCompile(`[<>]|==|!=`)
)

// checkOver refuses an expression that cannot be about match. A row of form
// over has no absence to be missed by, so one that is about nothing would be
// quiet for ever. It is no PromQL parser: promtool reads the rule made from it.
func checkOver(expr, match string) error {
	bare := promString.ReplaceAllString(expr, "")
	if strings.Contains(bare, "#") {
		return errors.New("it holds a comment: say that in the note field")
	}
	var open []rune
	for _, c := range bare {
		switch c {
		case '(', '[', '{':
			open = append(open, c)
		case ')', ']', '}':
			if len(open) == 0 || open[len(open)-1] != map[rune]rune{')': '(', ']': '[', '}': '{'}[c] {
				return errors.New("its brackets or quotes do not close")
			}
			open = open[:len(open)-1]
		case '"', '\'':
			return errors.New("its brackets or quotes do not close")
		}
	}
	name := promWord.FindString(match)
	bare = promLabels.ReplaceAllString(bare, "")
	if !slices.Contains(promWord.FindAllString(bare, -1), name) {
		return fmt.Errorf("it does not read %s, the series of match", name)
	}
	for _, l := range hostLabel.FindAllString(match, -1) {
		if !strings.Contains(expr, l) {
			return fmt.Errorf("it does not hold %s, which match does: it may read another host", l)
		}
	}
	if len(open) > 0 {
		return errors.New("its brackets or quotes do not close")
	}
	if !compareRe.MatchString(bare) {
		return errors.New("it compares nothing, so it is true whenever the series exists")
	}
	return nil
}

// checkURL holds what a warden may be told to ask: an address, never a name
// that something else resolves, and nothing that could carry a credential.
func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q is not http or https", s)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path == "" {
		return fmt.Errorf("%q must be scheme, address, port and path only", s)
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil || u.Port() == "" {
		return fmt.Errorf("%q does not name an IP address and a port", s)
	}
	if addr.IsUnspecified() || addr.IsMulticast() || addr.Zone() != "" {
		return fmt.Errorf("%q is not an address a host listens on", s)
	}
	return nil
}

// checkRunbook refuses a link to a file the repository does not hold, or to a
// section a Markdown page does not have.
func checkRunbook(root, link string) error {
	file, anchor, _ := strings.Cut(link, "#")
	if file == "" || !filepath.IsLocal(file) {
		return fmt.Errorf("%q names no file in the repository", link)
	}
	raw, err := readIn(root, file)
	if err != nil {
		return fmt.Errorf("%q names no file in the repository: %w", link, err)
	}
	if anchor == "" || path.Ext(file) != ".md" {
		return nil
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if h := strings.TrimLeft(line, "#"); h != line && slug(h) == anchor {
			return nil
		}
	}
	return fmt.Errorf("%q: %s has no section #%s", link, file, anchor)
}

// slug is GitHub's anchor of a heading.
func slug(h string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(strings.TrimSpace(h)) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
			b.WriteRune(c)
		case c == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

// logHost is the registry's host of a log source, and the source's own name.
// A device is named by its address in sources.yaml; its signal must not be, so
// it becomes "lan" and the last part of the address.
func logHost(s logsources.Source) (host, name string) {
	if dev, ok := strings.CutPrefix(s.Host, "device:"); ok {
		return "lan", "device-" + dev[strings.LastIndexAny(dev, ".:")+1:]
	}
	_, name, ok := strings.Cut(s.ID, "/")
	if !ok {
		name = s.ID
	}
	return s.Host, strings.ReplaceAll(name, "/", "-")
}

const logSourceRunbook = "wiki/Expectations.md#log-source"

// includeLogSources turns sources.yaml into rows: a shipped source is owed; a
// gap or a blocked one is known not to arrive and is counted, and named once
// it is older than defaults.gap_max_age; an excluded one is a decision that
// nothing should arrive, so it is no row. The log of a unit that a unit or
// timer row gives to a module is the module's: with its switch off the unit is
// quiet by choice.
func (f *File) includeLogSources(sources []logsources.Source) []error {
	var errs []error
	seen, module := map[string]bool{}, map[string]string{}
	for _, r := range f.Rows {
		seen[r.Signal] = true
		if r.Module != "" && (r.Kind == KindUnit || r.Kind == KindTimer) {
			module[r.Host+"/"+strings.Replace(r.Match, ".timer", ".service", 1)] = r.Module
		}
	}
	for _, s := range sources {
		if strings.HasPrefix(s.Status, "excluded:") {
			continue
		}
		where := "log source " + s.ID
		host, name := logHost(s)
		r := Row{
			Signal: host + "/" + KindLogSource + "/" + name, Host: host, Kind: KindLogSource, Match: s.Match,
			Owner: s.Owner, Runbook: logSourceRunbook, Urgency: "none", Note: s.Note, LogKind: s.Kind, LogID: s.ID, Cause: s.Cause, Clock: ClockHostUp,
			Module:  module[host+"/"+s.Match],
			Absence: fmt.Sprintf("no line from %s on %s reaches the log store: what it did meanwhile can be read on its own host only, if at all", name, host),
		}
		switch {
		case s.Status != "shipped":
			r.Status = "gap: " + s.Status
			if s.Since == "" { // what is there, logsources has checked
				errs = append(errs, fmt.Errorf("%s: status %s needs since: <YYYY-MM-DD>, or its age is never told", where, s.Status))
			}
			r.Since = Day(s.Since)
		case s.MaxSilence == "n/a":
			if s.Since == "" {
				errs = append(errs, fmt.Errorf("%s: shipped with max_silence n/a needs since: <YYYY-MM-DD>, the day it was decided that nothing judges it, or it is never looked at again", where))
			}
			r.Since = Day(s.Since)
			r.Status = "waived: ships, but logs too seldom for a silence to mean anything (max_silence n/a)"
		default:
			r.Status = StatusExpected
			r.MaxSilence = Window(s.MaxSilence)
			if err := r.validateWindows(f.Defaults.Ceilings); len(err) > 0 {
				errs = append(errs, fmt.Errorf("%s: %w", where, errors.Join(err...)))
			}
		}
		if !OneLine(s.Match) || !OneLine(s.ID) || !OneLine(s.Note) || !OneLine(s.Owner) || !OneLine(s.Cause) {
			errs = append(errs, fmt.Errorf("%s: its id, match, owner, note or cause is not one line", where))
		}
		if _, ok := f.Hosts[host]; !ok {
			errs = append(errs, fmt.Errorf("%s: host %q is not one of the hosts", where, host))
		} else if r.Owed() && len(f.possible(r)) == 0 {
			errs = append(errs, fmt.Errorf("%s: shipped, and nothing could ever evaluate it: %s", where, f.whyNot(r)))
		}
		if !ValidSignal(r.Signal) {
			errs = append(errs, fmt.Errorf("%s: signal %q is not <host>/<kind>/<name>", where, r.Signal))
		}
		if seen[r.Signal] {
			errs = append(errs, fmt.Errorf("%s: duplicate signal %s", where, r.Signal))
		}
		seen[r.Signal] = true
		f.Rows = append(f.Rows, r)
	}
	return errs
}

// Row returns the row of a signal.
func (f *File) Row(signal string) (Row, bool) {
	for _, r := range f.Rows {
		if r.Signal == signal {
			return r, true
		}
	}
	return Row{}, false
}

// ForHost returns a host's own rows, in the file's order.
func (f *File) ForHost(host string) []Row {
	var out []Row
	for _, r := range f.Rows {
		if r.Host == host {
			out = append(out, r)
		}
	}
	return out
}

// WatchedFrom returns the rows a host's warden answers for: its own, and those
// of a host with no warden that names it in watched_by.
func (f *File) WatchedFrom(host string) []Row {
	var out []Row
	for _, r := range f.Rows {
		if f.watcher(r.Host) == host {
			out = append(out, r)
		}
	}
	return out
}

// WardenRows returns the rows a host's warden looks at: owed, answered for
// from that host, and of a kind a warden can judge.
func (f *File) WardenRows(host string) []Row {
	return slices.DeleteFunc(f.WatchedFrom(host), func(r Row) bool { return !r.Owed() || !f.ForWarden(r) })
}

// WardenHash names those rows and what each looks for, in any order: a warden
// says it in its beat, and a mailer whose own copy of the registry gives
// another one knows that the two do not speak of the same signals.
func (f *File) WardenHash(host string) string {
	var lines []string
	for _, r := range f.WardenRows(host) {
		lines = append(lines, fmt.Sprintf("%q %q %q %q %q %q", r.Signal, r.Match, r.URL, r.MaxSilence, r.Boot, r.Module))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:8])
}

func (f *File) watcher(host string) string {
	h := f.Hosts[host]
	if h.Warden == WardenNone {
		return h.WatchedBy
	}
	return host
}

// Owed reports whether the row is expected now: not planned, waived or a gap.
func (r Row) Owed() bool { return r.Status == StatusExpected }

// Reason is the text of a planned, waived or gap status.
func (r Row) Reason() string {
	_, why, _ := strings.Cut(r.Status, ":")
	return strings.TrimSpace(why)
}

// OldGaps returns the log sources that have been a known gap for longer than
// defaults.gap_max_age at now, the oldest first.
func (f *File) OldGaps(now time.Time) []Row {
	return f.older(now, f.Defaults.GapMaxAge, func(r Row) bool { return r.State() == StateGap })
}

// ToReview returns the rows that have been planned or waived for longer than
// defaults.review_after at now, the oldest first: what was going to be built,
// or did not matter, is looked at again. A log source that ships and logs too
// seldom to be judged is among them.
// So is a row whose rule is held back, by the day that was decided.
func (f *File) ToReview(now time.Time) []Row {
	return f.older(now, f.Defaults.ReviewAfter, func(r Row) bool {
		return r.State() == StatePlanned || r.State() == StateWaived || r.RuleHeld != ""
	})
}

// decided is the day a row's exception was last decided: its status's, or the
// day its rule was held back.
func (r Row) decided() Day {
	if r.RuleHeld != "" {
		return r.RuleHeldSince
	}
	return r.Since
}

func (f *File) older(now time.Time, age Window, want func(Row) bool) []Row {
	var out []Row
	for _, r := range f.Rows {
		if want(r) && now.Sub(r.decided().Time()) > age.Duration() {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].decided() < out[j].decided() })
	return out
}

// RuleHeld returns the expected rows whose rule is held back, in the file's
// order: they are counted, never silent.
func (f *File) RuleHeld() []Row {
	var out []Row
	for _, r := range f.Rows {
		if r.RuleHeld != "" {
			out = append(out, r)
		}
	}
	return out
}

// ByHand returns the owed rows that a person has to start, and the ready and
// page rows that hang on one: what a beat counts as waiting when none of them
// is started. While its unit is not started a row is named, not reported
// missing.
func (f *File) ByHand() []Row {
	var out []Row
	for _, r := range f.Rows {
		if r.Owed() && r.Hand() != "" {
			out = append(out, r)
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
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
)

// Tree is where the gate looks for things that need a row. Every path but
// Root may be replaced through the environment, for the meta-gate's
// provocations.
type Tree struct {
	Root      string   // the repository: artifacts and their inputs
	Registry  string   // EXPECTATIONS_FILE
	UnitsDirs []string // EXPECTATIONS_UNITS_DIR, a list; user units in its user/ directory
	Compose   []string // EXPECTATIONS_COMPOSE, separated by colons, as every list here
	Scrape    []string // EXPECTATIONS_SCRAPE
	Workflows string   // EXPECTATIONS_WORKFLOWS
	Scripts   string   // EXPECTATIONS_SCRIPTS
	Programs  []string // EXPECTATIONS_CMD: directories named cmd and services
	Schedules []string // EXPECTATIONS_SCHEDULES
}

// TreeFromEnv is the repository at root with the environment's overrides.
func TreeFromEnv(root string) Tree {
	one := func(env string, def ...string) string {
		if v := os.Getenv(env); v != "" {
			return v
		}
		return filepath.Join(append([]string{root}, def...)...)
	}
	list := func(env string, defs ...string) []string {
		if v := os.Getenv(env); v != "" {
			return filepath.SplitList(v)
		}
		var out []string
		for _, d := range defs {
			out = append(out, filepath.Join(root, filepath.FromSlash(d)))
		}
		return out
	}
	// A module's jobs are scraped while its switch is on (ADR-149).
	scrape := []string{"monitoring/prometheus/prometheus.yml", "config/victoria/scrape.yml"}
	if found, err := filepath.Glob(filepath.Join(root, "modules", "*", "prometheus", "scrape", "*.yml")); err == nil {
		for _, p := range found {
			if rel, err := filepath.Rel(root, p); err == nil {
				scrape = append(scrape, rel)
			}
		}
	}
	units := []string{"deploy/systemd", "systemd"}
	// The gate must not depend on where a module keeps its unit files.
	_ = filepath.WalkDir(filepath.Join(root, "modules"), func(p string, d fs.DirEntry, err error) error {
		dir := filepath.Dir(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			dir = p // Coverage reads it again, and says what is wrong with it
		case d.IsDir() || !slices.Contains(unitExts, path.Ext(p)):
			return nil
		}
		if rel, err := filepath.Rel(root, dir); err == nil && !slices.Contains(units, rel) {
			units = append(units, rel)
		}
		return nil
	})
	// Every compose file a host can be started from; the main one first, since
	// the others may be laid over it.
	compose := []string{"docker-compose.yml", "monitoring/docker-compose.yml"}
	for _, pat := range []string{"docker/*compose*.y*ml", "docker/*/*compose*.y*ml", "deploy/*/*compose*.y*ml"} {
		if found, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat))); err == nil {
			for _, p := range found {
				if rel, err := filepath.Rel(root, p); err == nil {
					compose = append(compose, rel)
				}
			}
		}
	}
	return Tree{
		Root:      root,
		Registry:  one("EXPECTATIONS_FILE", "config", "monitoring", "expectations.yaml"),
		UnitsDirs: list("EXPECTATIONS_UNITS_DIR", units...),
		Compose:   list("EXPECTATIONS_COMPOSE", compose...),
		Scrape:    list("EXPECTATIONS_SCRAPE", scrape...),
		Workflows: one("EXPECTATIONS_WORKFLOWS", ".github", "workflows"),
		Scripts:   one("EXPECTATIONS_SCRIPTS", "scripts"),
		Programs:  list("EXPECTATIONS_CMD", "cmd", "services"),
		Schedules: list("EXPECTATIONS_SCHEDULES", "configs/zhen-schedules.yaml"),
	}
}

// unitFile is one file of the units directory.
type unitFile struct {
	name    string // unheaded-tyrin.service
	scope   string // system | user
	oneshot bool   // Type=oneshot with no RemainAfterExit: gone between runs
	period  time.Duration
	writes  bool   // to the textfile directory: a figure somebody reads
	starts  string // the base name of the program in ExecStart
}

var unitExts = []string{".service", ".timer", ".path", ".socket", ".target", ".slice", ".mount"}

func (u unitFile) stem() string { return strings.TrimSuffix(u.name, path.Ext(u.name)) }

func readUnits(dirs []string) ([]unitFile, error) {
	var out []unitFile
	for _, dir := range dirs {
		us, err := readUnitDir(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, us...)
	}
	return out, nil
}

func readUnitDir(dir string) ([]unitFile, error) {
	var out []unitFile
	for _, d := range []struct{ dir, scope string }{{dir, "system"}, {filepath.Join(dir, "user"), "user"}} {
		entries, err := os.ReadDir(d.dir)
		if errors.Is(err, fs.ErrNotExist) && d.scope == "user" {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !slices.Contains(unitExts, path.Ext(e.Name())) {
				continue
			}
			raw, err := readIn(d.dir, e.Name())
			if err != nil {
				return nil, err
			}
			u := unitFile{name: e.Name(), scope: d.scope}
			var typ, remain string
			var cals, actives []string
			for _, line := range strings.Split(string(raw), "\n") {
				if l := strings.TrimSpace(line); !strings.HasPrefix(l, "#") && strings.Contains(l, "/textfile") {
					u.writes = true
				}
				k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
				v = strings.TrimSpace(v)
				switch strings.TrimSpace(k) {
				case "ExecStart":
					if f := strings.Fields(strings.TrimLeft(v, "@-:+!")); len(f) > 0 {
						u.starts = path.Base(f[0])
					}
				case "Type":
					typ = v
				case "RemainAfterExit":
					remain = v
				case "OnCalendar":
					cals = append(cals, v)
				case "OnUnitActiveSec":
					actives = append(actives, v)
				}
			}
			u.oneshot = typ == "oneshot" && !slices.Contains([]string{"yes", "true", "1", "on"}, remain)
			u.period = timerPeriod(cals, actives)
			out = append(out, u)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no unit files; refusing to pass vacuously", dir)
	}
	return out, nil
}

var (
	calDaily  = regexp.MustCompile(`^\*-\*-\* [0-9]{1,2}:[0-9]{2}(:[0-9]{2})?( [A-Za-z/_]+)?$`)
	calWeekly = regexp.MustCompile(`^(Mon|Tue|Wed|Thu|Fri|Sat|Sun) \*-\*-\* [0-9]{1,2}:[0-9]{2}(:[0-9]{2})?( [A-Za-z/_]+)?$`)
	calEveryH = regexp.MustCompile(`^\*-\*-\* [0-9]{1,2}/([0-9]{1,2}):[0-9]{2}(:[0-9]{2})?( [A-Za-z/_]+)?$`)
	calEveryM = regexp.MustCompile(`^\*:[0-9]{1,2}/([0-9]{1,2})$`)
)

// timerPeriod reads how often a timer is due, for the forms this repository
// uses. 0 means the form is not one of them (or there are several), and the
// row's cadence then stands unchecked.
func timerPeriod(calendars, actives []string) time.Duration {
	if len(calendars)+len(actives) != 1 {
		return 0
	}
	if len(actives) == 1 {
		if d, err := time.ParseDuration(strings.Replace(actives[0], "min", "m", 1)); err == nil {
			return d
		}
		return 0
	}
	c := calendars[0]
	num := func(re *regexp.Regexp, unit time.Duration) time.Duration {
		m := re.FindStringSubmatch(c)
		if m == nil {
			return 0
		}
		n, _ := strconv.Atoi(m[1])
		return time.Duration(n) * unit
	}
	switch {
	case c == "hourly":
		return time.Hour
	case c == "daily" || calDaily.MatchString(c):
		return 24 * time.Hour
	case c == "weekly" || calWeekly.MatchString(c):
		return 7 * 24 * time.Hour
	case calEveryH.MatchString(c):
		return num(calEveryH, time.Hour)
	default:
		return num(calEveryM, time.Minute)
	}
}

// composeService is one service of a compose file: its container, and the
// ports it is reached at, on the host and inside.
type composeService struct {
	name, container string
	ports           []string
}

// answers reports whether a scrape target can be this service: by its name on
// their common network, or by a port it publishes.
func (s composeService) answers(target string) bool {
	host, port, err := net.SplitHostPort(target)
	return err == nil && (host == s.name || slices.Contains(s.ports, port))
}

// portsOf reads the ports of a service, in compose's short form
// ([address:][host:]container[/protocol]) or its long one.
func portsOf(nodes []yaml.Node) []string {
	var out []string
	for _, n := range nodes {
		var long struct {
			Target    string `yaml:"target"`
			Published string `yaml:"published"`
		}
		if n.Kind == yaml.MappingNode {
			if n.Decode(&long) == nil {
				out = append(out, long.Target, long.Published)
			}
			continue
		}
		short, _, _ := strings.Cut(n.Value, "/")
		parts := strings.Split(short, ":")
		out = append(out, parts[max(0, len(parts)-2):]...)
	}
	return out
}

// readCompose returns the container of every service. A service that names no
// container, image or build and that an earlier file has is that one, changed
// by an overlay.
func readCompose(files []string) ([]composeService, error) {
	var out []composeService
	seen := map[string]bool{}
	for _, file := range files {
		raw, err := readBounded(file)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Name     string `yaml:"name"`
			Services map[string]struct {
				ContainerName string      `yaml:"container_name"`
				Image         string      `yaml:"image"`
				Build         yaml.Node   `yaml:"build"`
				Ports         []yaml.Node `yaml:"ports"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if len(doc.Services) == 0 {
			return nil, fmt.Errorf("%s: no services; refusing to pass vacuously", file)
		}
		for _, name := range sortedKeys(doc.Services) {
			svc := doc.Services[name]
			c := svc.ContainerName
			if c == "" && svc.Image == "" && svc.Build.IsZero() && seen[name] {
				continue
			}
			seen[name] = true
			if c == "" { // what compose calls it: <project>-<service>-1
				project := doc.Name
				if project == "" {
					project = filepath.Base(filepath.Dir(file))
				}
				c = project + "-" + name + "-1"
			}
			out = append(out, composeService{name: name, container: c, ports: portsOf(svc.Ports)})
		}
	}
	return out, nil
}

// scrapeJob is one job: the targets of the first file that has it, and those
// of every file. Prometheus' file comes first, because its rules are what
// evaluates a scrape row; VictoriaMetrics names the same program by another
// address, which is no second signal.
type scrapeJob struct {
	targets []string
	known   []string
}

func readScrape(files []string) (map[string]scrapeJob, error) {
	jobs := map[string]scrapeJob{}
	for _, file := range files {
		raw, err := readBounded(file)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Jobs []struct {
				Name   string `yaml:"job_name"`
				Static []struct {
					Targets []string `yaml:"targets"`
				} `yaml:"static_configs"`
			} `yaml:"scrape_configs"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if len(doc.Jobs) == 0 {
			return nil, fmt.Errorf("%s: no scrape jobs; refusing to pass vacuously", file)
		}
		for _, j := range doc.Jobs {
			var targets []string
			for _, s := range j.Static {
				targets = append(targets, s.Targets...)
			}
			job, ok := jobs[j.Name]
			if !ok {
				job.targets = targets
			}
			job.known = append(job.known, targets...)
			jobs[j.Name] = job
		}
	}
	return jobs, nil
}

// cronPeriod reads the two forms this repository uses, daily and weekly; 0 is
// any other, whose cadence then stands unchecked.
func cronPeriod(cron string) time.Duration {
	f := strings.Fields(cron)
	num := func(s string) bool { _, err := strconv.Atoi(s); return err == nil }
	if len(f) != 5 || !num(f[0]) || !num(f[1]) || f[2] != "*" || f[3] != "*" {
		return 0
	}
	switch {
	case f[4] == "*":
		return 24 * time.Hour
	case num(f[4]):
		return 7 * 24 * time.Hour
	}
	return 0
}

// readWorkflows returns the workflow files that have a schedule, and how often
// each runs (0 when it has several, or one of a form that is not read).
func readWorkflows(dir string) (map[string]time.Duration, error) {
	scheduled := map[string]time.Duration{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || (path.Ext(e.Name()) != ".yml" && path.Ext(e.Name()) != ".yaml") {
			continue
		}
		raw, err := readIn(dir, e.Name())
		if err != nil {
			return nil, err
		}
		n++
		var doc struct {
			On yaml.Node `yaml:"on"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if doc.On.Kind == yaml.MappingNode {
			for i := 0; i < len(doc.On.Content); i += 2 {
				if doc.On.Content[i].Value == "schedule" {
					var crons []struct {
						Cron string `yaml:"cron"`
					}
					if err := doc.On.Content[i+1].Decode(&crons); err != nil {
						return nil, fmt.Errorf("%s: schedule: %w", e.Name(), err)
					}
					scheduled[e.Name()] = 0
					if len(crons) == 1 {
						scheduled[e.Name()] = cronPeriod(crons[0].Cron)
					}
				}
			}
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("%s: no workflows; refusing to pass vacuously", dir)
	}
	return scheduled, nil
}

// Generators returns every script of a scripts directory that writes a
// document by its name, gen-* and generate-* (D13), as scripts/<path>: the
// registry's gate and the freshness gate count the same ones.
func Generators(dir string) ([]string, error) { return readGenerators(dir) }

// readGenerators returns every gen-* and generate-* under scripts/ (D13),
// leaving out what an interpreter cached there.
func readGenerators(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// An interpreter's cache holds a compiled copy of each script it ran,
		// under the script's name: untracked, and it generates nothing.
		if d.IsDir() && d.Name() == "__pycache__" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "__pycache__" {
			return filepath.SkipDir // an interpreter's copy of a script it imported
		}
		if !d.IsDir() && (strings.HasPrefix(d.Name(), "gen-") || strings.HasPrefix(d.Name(), "generate-")) {
			out = append(out, "scripts/"+filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no gen-* or generate-* script; refusing to pass vacuously", dir)
	}
	return out, nil
}

var (
	htmlRe     = regexp.MustCompile(`(?i)<!doctype html|<html[ >]`)
	listenerRe = regexp.MustCompile(`\bhttp\.Server\{|\.(ListenAndServe|ListenAndServeTLS|Serve|ServeTLS)\(|\bnet\.Listen[A-Za-z]*\(`)
)

// readPrograms walks cmd/ and services/ and returns every program, those that
// serve something (any x.Serve(...): cmd/unheaded-auth gets its server from
// pkg/tls, so its own source holds no http.Server; or a bare net.Listen), and
// those that hold a page: an *.html file or a template, or a Go source that
// writes one (cmd/wiki-server and cmd/unheaded-auth have no file).
func readPrograms(dirs []string) (all, listeners, fronts map[string]bool, err error) {
	all, listeners, fronts = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, dir := range dirs {
		base := filepath.Base(dir)
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			prog, rest, nested := strings.Cut(filepath.ToSlash(rel), "/")
			if d.IsDir() {
				if n := d.Name(); n == "testdata" || n == "node_modules" || n == "target" {
					return filepath.SkipDir
				}
				return nil
			}
			if !nested {
				return nil // a file beside the programs
			}
			key := base + "/" + prog
			if slices.Contains([]string{".html", ".htm", ".gohtml", ".tmpl"}, path.Ext(rest)) {
				fronts[key] = true
			}
			if path.Ext(rest) != ".go" || strings.HasSuffix(rest, "_test.go") {
				return nil
			}
			all[key] = true
			raw, err := readIn(filepath.Dir(p), filepath.Base(p))
			if err != nil {
				return err
			}
			if listenerRe.Match(raw) {
				listeners[key] = true
			}
			if htmlRe.Match(raw) && base == "cmd" {
				fronts[key] = true
			}
			return nil
		})
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if len(all) == 0 {
		return nil, nil, nil, fmt.Errorf("%s: no Go program; refusing to pass vacuously", strings.Join(dirs, ", "))
	}
	return all, listeners, fronts, nil
}

type schedJob struct {
	Name  string `yaml:"name"`
	Every string `yaml:"every"`
}

// readSchedules returns the jobs of the scheduler files. A file may hold none
// (jobs: []), but it must say so.
func readSchedules(files []string) ([]schedJob, error) {
	var out []schedJob
	for _, file := range files {
		raw, err := readBounded(file)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Jobs *[]schedJob `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if doc.Jobs == nil {
			return nil, fmt.Errorf("%s: no jobs: list; refusing to pass vacuously", file)
		}
		out = append(out, *doc.Jobs...)
	}
	return out, nil
}

// period reads a scheduler job's every: <N>m, <N>h, daily@.. or weekly@...
func (j schedJob) period() time.Duration {
	switch word, _, at := strings.Cut(j.Every, "@"); {
	case at && word == "daily":
		return 24 * time.Hour
	case at && word == "weekly":
		return 7 * 24 * time.Hour
	}
	d, _ := ParseWindow(j.Every)
	return d
}

// producerRe names the units whose work is a file or a time of last success
// somewhere: a timer that fires proves nothing about what it left behind.
var producerRe = regexp.MustCompile(`backup|drill|offsite|mirror|snapshot`)

// hostMatcher finds a label matcher that says which host a series is of; a
// pattern (=~) may say any.
var hostMatcher = regexp.MustCompile(`[{,]\s*(host|exported_host|instance)\s*=\s*"[^"]`)

// aheadOfUTC is the farthest a local clock is ahead of UTC: a day written
// today, anywhere, has begun by now plus this.
const aheadOfUTC = 14 * time.Hour

// theSources is the one list of log sources (ADR-123 question 10). The include
// may not name another: a short copy would be as valid and miss the rest.
const theSources = "config/logging/sources.yaml"

// template is a unit's file name: foo@bar.service is made from foo@.service.
func template(unit string) string {
	stem, ext := strings.TrimSuffix(unit, path.Ext(unit)), path.Ext(unit)
	if i := strings.IndexByte(stem, '@'); i >= 0 {
		return stem[:i+1] + ext
	}
	return unit
}

// Coverage holds the registry against the tree, both ways: what the tree has
// and no row names, and what a row names and the tree does not have. An empty
// result is a pass; a list that cannot be read is a finding, never a pass.
func Coverage(t Tree, f *File) []error {
	var errs []error
	miss := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	units, err := readUnits(t.UnitsDirs)
	if err != nil {
		miss("units: %w", err)
	}
	services, err := readCompose(t.Compose)
	if err != nil {
		miss("compose: %w", err)
	}
	var containers []string
	for _, s := range services {
		containers = append(containers, s.container)
	}
	scrape, err := readScrape(t.Scrape)
	if err != nil {
		miss("scrape: %w", err)
	}
	workflows, err := readWorkflows(t.Workflows)
	if err != nil {
		miss("workflows: %w", err)
	}
	generators, err := readGenerators(t.Scripts)
	if err != nil {
		miss("scripts: %w", err)
	}
	programs, listeners, fronts, err := readPrograms(t.Programs)
	if err != nil {
		miss("programs: %w", err)
	}
	jobs, err := readSchedules(t.Schedules)
	if err != nil {
		miss("schedules: %w", err)
	}

	// What the registry names, by kind.
	named := map[string]map[string]bool{}
	add := func(kind, name string) {
		if named[kind] == nil {
			named[kind] = map[string]bool{}
		}
		named[kind][name] = true
	}
	for _, r := range f.Rows {
		switch r.Kind {
		case KindUnit, KindTimer:
			add(r.Kind, r.Scope+" "+template(r.Match))
		case KindScrape:
			add(r.Kind, r.Match)
			add(r.Kind, r.Match+" "+r.Instance)
		case KindArtifact:
			add("generator", r.Generator)
			add(r.Kind, r.Match)
		case KindHeartbeat:
			add(r.Kind, r.Host)
		case KindSeries, KindFile: // no volume: a size stays as it was when nothing makes a new one
			add("producer", template(r.ProducedBy))
		case KindVolume:
		default:
			add(r.Kind, r.Match)
		}
	}

	if f.Include.LogSources != theSources {
		miss("include.log_sources is %q, not %s", f.Include.LogSources, theSources)
	}
	errs = append(errs, checkHosts(f)...)

	// The tree against the registry.
	timers := map[string]bool{}
	unitFiles := map[string]unitFile{}
	for _, u := range units {
		unitFiles[u.scope+" "+u.name] = u
		if path.Ext(u.name) == ".timer" {
			timers[u.scope+" "+u.stem()] = true
		}
	}
	for _, u := range units {
		key := u.scope + " " + u.name
		switch {
		case path.Ext(u.name) == ".timer":
			if !named[KindTimer][key] {
				miss("%s timer %s has no timer row", u.scope, u.name)
			}
		case path.Ext(u.name) == ".service" && timers[u.scope+" "+u.stem()]:
			// Its timer's row speaks for it.
		case !named[KindUnit][key]:
			what := "unit"
			if u.oneshot {
				what = "oneshot with no timer"
			}
			miss("%s %s %s has no unit row", u.scope, what, u.name)
		}
		if path.Ext(u.name) == ".service" && (u.writes || producerRe.MatchString(u.name)) && !named["producer"][u.name] {
			miss("%s makes something, and no file or series row has produced_by: %s", u.name, u.name)
		}
	}
	for _, c := range containers {
		if !named[KindContainer][c] {
			miss("compose container %s has no container row", c)
		}
	}
	for _, j := range sortedKeys(scrape) {
		if !named[KindScrape][j] {
			miss("scrape job %s has no scrape row", j)
			continue
		}
		if len(scrape[j].targets) > 1 {
			for _, target := range scrape[j].targets {
				if !named[KindScrape][j+" "+target] {
					miss("scrape job %s has several targets and no scrape row with instance: %q", j, target)
				}
			}
		}
	}
	for _, w := range sortedKeys(workflows) {
		if !named[KindWorkflow][w] {
			miss("scheduled workflow %s has no workflow row", w)
		}
	}
	for _, g := range generators {
		if !named["generator"][g] {
			miss("%s writes something, and no artifact row has generator: %s", g, g)
		}
	}
	for _, p := range sortedKeys(fronts) {
		if !named[KindPage][p] {
			miss("%s serves pages and has no page row", p)
		}
	}
	for _, p := range sortedKeys(listeners) {
		if !named[KindReady][p] {
			miss("%s serves something and has no ready row (waived, with the reason, if it has no /ready)", p)
		}
	}
	for _, j := range jobs {
		if !named[KindJob][j.Name] {
			miss("scheduler job %s has no job row", j.Name)
		}
	}
	if !named[KindJob][AnyJob] {
		miss("no job row with match %q: a job added to the running scheduler would be seen by nobody", AnyJob)
	}
	ships := map[string]bool{}
	for _, r := range f.Rows {
		if r.Kind == KindLogSource && r.State() != StateGap {
			ships[r.Host] = ships[r.Host] || r.Match == AnySource
		}
	}
	for _, h := range sortedKeys(ships) {
		if !ships[h] {
			miss("%s ships logs and has no log-source row with match %q: if all its sources stopped together, that would show only at the end of each one's own window", h, AnySource)
		}
	}
	for _, h := range sortedKeys(f.Hosts) {
		if f.Hosts[h].Warden != WardenNone && !named[KindHeartbeat][h] {
			miss("host %s has no heartbeat row", h)
		}
	}

	// The registry against the tree.
	runsOn := map[string][]string{} // a service's file name: the hosts with a row for it or its timer
	for _, r := range f.Rows {
		if r.Kind != KindUnit && r.Kind != KindTimer {
			continue
		}
		p := template(r.Match)
		if r.Kind == KindTimer {
			p = strings.TrimSuffix(p, ".timer") + ".service"
		}
		if !slices.Contains(runsOn[p], r.Host) {
			runsOn[p] = append(runsOn[p], r.Host)
			slices.Sort(runsOn[p])
		}
	}
	for _, r := range f.Rows {
		stale := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("%s: "+format, append([]any{r.Signal}, a...)...))
		}
		exists := func(p string) bool {
			_, err := os.Stat(filepath.Join(t.Root, filepath.FromSlash(p)))
			return err == nil
		}
		if r.Since.Time().After(time.Now().Add(aheadOfUTC)) {
			stale("since %s has not come yet: its age would never be told", r.Since)
		}
		if r.RuleHeldSince.Time().After(time.Now().Add(aheadOfUTC)) {
			stale("rule_held_since %s has not come yet: its age would never be told", r.RuleHeldSince)
		}
		if r.Module != "" && r.LogID == "" && !exists("modules/"+r.Module+"/module.yaml") { // an included log source has its unit row's
			stale("stale: no module %s", r.Module)
		}
		// How often the tree says the thing is due: 0 when it does not say, and
		// found when there was something to ask.
		var due time.Duration
		var found bool
		switch r.Kind {
		case KindUnit, KindTimer:
			u, ok := unitFiles[r.Scope+" "+template(r.Match)]
			due, found = u.period, ok || r.Outside != ""
			switch {
			case r.Outside != "" && ok:
				stale("outside: is set, and %s is in the tree", r.Match)
			case r.Outside == "" && !ok:
				stale("stale: no %s unit file %s", r.Scope, template(r.Match))
			case r.Kind == KindTimer && u.period != 0 && r.Cadence.Duration() != 0 && r.Cadence.Duration() != max(u.period, time.Minute):
				// A minute is the shortest cadence the registry can write.
				stale("cadence %s, and the timer fires every %s", r.Cadence, u.period)
			case r.Kind == KindUnit && u.oneshot && r.Owed():
				stale("%s ends after each run: an active state is never owed (a timer row, or waived)", r.Match)
			}
		case KindContainer:
			if in := slices.Contains(containers, r.Match); in == (r.Outside != "") {
				if in {
					stale("outside: is set, and %s is in a compose file", r.Match)
				} else {
					stale("stale: no compose service makes container %s", r.Match)
				}
			}
		case KindScrape:
			if j, ok := scrape[r.Match]; !ok {
				stale("stale: no scrape job %s", r.Match)
			} else if r.Instance != "" && !slices.Contains(j.known, r.Instance) {
				stale("stale: scrape job %s has no target %q", r.Match, r.Instance)
			} else if r.Instance == "" && len(j.targets) > 1 {
				stale("scrape job %s has %d targets: name one with instance:", r.Match, len(j.targets))
			} else if r.ProducedBy != "" {
				// A mark for that container quiets this target: the wrong one
				// would hide a program nobody stopped.
				targets := j.targets
				if r.Instance != "" {
					targets = []string{r.Instance}
				}
				for _, target := range targets {
					if !slices.ContainsFunc(services, func(s composeService) bool { return s.container == r.ProducedBy && s.answers(target) }) {
						stale("produced_by %s: that container does not answer at %s", r.ProducedBy, target)
					}
				}
			}
		case KindWorkflow:
			p, ok := workflows[r.Match]
			due, found = p, ok
			if !ok {
				stale("stale: no scheduled workflow %s", r.Match)
			} else if p != 0 && r.Cadence.Duration() != 0 && p != r.Cadence.Duration() {
				stale("cadence %s, and the workflow runs every %s", r.Cadence, p)
			}
		case KindPage, KindReady:
			if !programs[r.Match] {
				stale("stale: no program %s", r.Match)
			}
			if r.Job != "" {
				if j, ok := scrape[r.Job]; !ok {
					stale("stale: no scrape job %s", r.Job)
				} else if r.Instance != "" && !slices.Contains(j.known, r.Instance) {
					stale("stale: scrape job %s has no target %q", r.Job, r.Instance)
				}
			}
		case KindJob:
			if r.Match == AnyJob {
				continue // the running scheduler's own list, which the tree does not have
			}
			i := slices.IndexFunc(jobs, func(j schedJob) bool { return j.Name == r.Match })
			if i < 0 {
				stale("stale: no scheduler job %s", r.Match)
				continue
			}
			due, found = jobs[i].period(), true
			if p := due; p != 0 && r.Cadence.Duration() != 0 && p != r.Cadence.Duration() {
				stale("cadence %s, and the job runs %s", r.Cadence, jobs[i].Every)
			}
		case KindArtifact:
			if r.Generator != "" && !slices.Contains(generators, r.Generator) && !exists(r.Generator) {
				stale("stale: no generator %s", r.Generator)
			}
			if script, _, _ := strings.Cut(r.Compare, " "); script != "" && !exists(script) {
				stale("stale: no %s to compare it with", script)
			}
			if r.State() != StateWaived { // a waived one may be a file git does not keep
				for _, p := range append([]string{r.Match, r.Mirrors}, r.Inputs...) {
					if p != "" && !exists(p) {
						stale("stale: no %s in the tree", p)
					}
				}
			}
		case KindSeries, KindVolume, KindFile:
			p := template(r.ProducedBy)
			if on := runsOn[p]; r.Kind != KindFile && len(on) > 1 && !hostMatcher.MatchString(r.Match) {
				stale("%s runs on %s: match must say host= or instance=, or one hides the other", p, strings.Join(on, ", "))
			}
			for _, scope := range []string{"system ", "user "} {
				t := strings.TrimSuffix(p, path.Ext(p)) + ".timer"
				u := unitFiles[scope+t]
				due = max(due, u.period)
				if u.period != 0 && r.Cadence.Duration() != 0 && r.Cadence.Duration() != max(u.period, time.Minute) {
					stale("cadence %s, and %s fires every %s", r.Cadence, t, u.period)
				}
			}
			found = true
			if _, sys := unitFiles["system "+p]; !sys {
				if _, user := unitFiles["user "+p]; !user && !slices.Contains(containers, r.ProducedBy) && r.State() != StatePlanned {
					found = false // what makes a planned one may not be built either
					stale("stale: produced_by %s is no unit file and no compose container", r.ProducedBy)
				}
			}
		}
		if found && r.Cadence != "" && r.State() != StateWaived {
			switch {
			case due == 0 && r.CadenceFrom == "":
				stale("cadence %s is held against nothing in the tree: say in cadence_from: where it comes from", r.Cadence)
			case due != 0 && r.CadenceFrom != "":
				stale("cadence_from says where the cadence comes from, and the tree does: every %s", due)
			}
		}
		if hand := r.Hand(); hand != "" && hand != r.Signal {
			on, _ := f.Row(hand)
			u, ok := unitFiles[on.Scope+" "+template(on.Match)]
			bare := func(p string) string { return strings.TrimPrefix(path.Base(p), "unheaded-") }
			switch own := bare(u.starts) == bare(r.Match); {
			case !ok:
				stale("%s has no unit file in the tree: nothing says that a hand starts it", hand)
			case !own && r.HandWhy == "":
				stale("%s does not start %s: say in hand_why: why the one waits for the other", hand, r.Match)
			case own && r.HandWhy != "":
				stale("hand_why says why it waits for another program, and %s starts its own", hand)
			}
		}
	}
	sort.SliceStable(errs, func(i, j int) bool { return errs[i].Error() < errs[j].Error() })
	return errs
}

// checkHosts holds on_hosts and the rows together, both ways. The tree does
// not say where a unit is installed or which instances of a template run, so
// without the list one row of a pair could go and nothing would notice.
func checkHosts(f *File) []error {
	var errs []error
	have := map[string][]string{} // <kind>/<name>: hosts
	instance := map[string]bool{}
	for _, r := range f.Rows {
		if r.Kind == KindLogSource {
			continue // sources.yaml is its own list
		}
		_, key, _ := strings.Cut(r.Signal, "/")
		have[key] = append(have[key], r.Host)
		if r.Kind == KindUnit && template(r.Match) != r.Match {
			instance[key] = true
		}
	}
	for _, key := range sortedKeys(f.OnHosts) {
		for _, h := range f.OnHosts[key] {
			if !slices.Contains(have[key], h) {
				errs = append(errs, fmt.Errorf("%s/%s is in on_hosts and has no row", h, key))
			}
		}
	}
	for _, key := range sortedKeys(have) {
		hosts, listed := have[key], f.OnHosts[key]
		slices.Sort(hosts)
		if (len(hosts) > 1 || instance[key]) && slices.ContainsFunc(hosts, func(h string) bool { return !slices.Contains(listed, h) }) {
			errs = append(errs, fmt.Errorf("%s has rows on %s: on_hosts must list them", key, strings.Join(hosts, ", ")))
		}
	}
	return errs
}

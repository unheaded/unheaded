// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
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

// What ties the readiness gauge to the rest of the tree, and that no test of
// one package can see (S-MONITOR-MONITORS, review S8 and S16): the call that
// starts each gauge, the label a registry row expects against the label the
// code gives, and the way Alertmanager's series leave Prometheus. It stands
// here because this package makes the gauge.

const repoRoot = "../.."

// overlaid reads a file of the tree. With READY_POLICY_OVERLAY naming a file
// in the form of `go test -overlay`, a path it replaces is read from its
// replacement: a mutant laid over the tree is then seen by these tests too,
// which read source and configuration and compile neither.
func overlaid(t *testing.T, path string) []byte {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	if name := os.Getenv("READY_POLICY_OVERLAY"); name != "" {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var o struct{ Replace map[string]string }
		if err := json.Unmarshal(raw, &o); err != nil {
			t.Fatal(err)
		}
		if to, ok := o.Replace[abs]; ok {
			abs = to
		}
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// goFiles parses the non-test Go files of dir; with deep, of its tree.
func goFiles(t *testing.T, dir string, deep bool) []*ast.File {
	t.Helper()
	var out []*ast.File
	fset := token.NewFileSet()
	root := filepath.Join(repoRoot, dir)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (!deep || d.Name() == "testdata" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, overlaid(t, path), parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		out = append(out, f)
		return nil
	})
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	if len(out) == 0 {
		t.Fatalf("%s: no Go file: this test shows nothing", dir)
	}
	return out
}

// called is the name a call expression calls: f(...) or x.f(...).
func called(c *ast.CallExpr) string {
	switch fn := c.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}

// calls returns every call of name in files.
func calls(files []*ast.File, name string) []*ast.CallExpr {
	var out []*ast.CallExpr
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && called(c) == name {
				out = append(out, c)
			}
			return true
		})
	}
	return out
}

// started are the calls that start a gauge in a program that is not behind
// Instrument, and what else Phase 3 hung on a start path: the function, and
// how many places of the program call it. Each was one deleted line away
// from a gauge that is never there, with every test green.
var started = []struct {
	dir, fn string
	calls   int
}{
	{"cmd/akira", "watchReady", 1},
	{"cmd/trace-collector-go", "watchReady", 2}, // unified mode and anamnesis mode
	{"cmd/syslog-relay", "watchReady", 1},
	{"cmd/honeypot", "watchReady", 1},
	{"cmd/zhen-agentd", "watchReady", 1},
	{"cmd/huginn", "withReadiness", 1},
	{"cmd/huginn", "newDelivery", 1},
	{"cmd/huginn", "pushLoop", 1},
	{"cmd/kanban-app", "watchBoardFreshness", 1},
	{"cmd/kanban-app", "RequireReadySettings", 1},
}

func TestEveryGaugeIsStarted(t *testing.T) {
	for _, s := range started {
		files := goFiles(t, s.dir, false)
		if got := len(calls(files, s.fn)); got != s.calls {
			t.Errorf("%s calls %s in %d places, want %d: a start path lost its gauge, or gained one this table does not know", s.dir, s.fn, got, s.calls)
		}
	}
	// The six that start the check themselves reach it through WatchReady.
	for _, dir := range []string{"cmd/akira", "cmd/trace-collector-go", "cmd/syslog-relay", "cmd/honeypot", "cmd/zhen-agentd", "cmd/huginn"} {
		if len(calls(goFiles(t, dir, false), "WatchReady")) != 1 {
			t.Errorf("%s: want one call of httputil.WatchReady", dir)
		}
	}
}

// labels are the service labels a program's code gives its gauge: the first
// argument of NewServiceMetrics and the second of WatchReady, a string
// literal or a constant of the program.
func labels(t *testing.T, dir string) []string {
	t.Helper()
	files := goFiles(t, dir, true)
	consts := map[string]string{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			vs, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil {
							consts[name.Name] = v
						}
					}
				}
			}
			return true
		})
	}
	var out []string
	for fn, arg := range map[string]int{"NewServiceMetrics": 0, "WatchReady": 1} {
		for _, c := range calls(files, fn) {
			if len(c.Args) <= arg {
				continue
			}
			switch a := c.Args[arg].(type) {
			case *ast.BasicLit:
				if v, err := strconv.Unquote(a.Value); err == nil {
					out = append(out, v)
				}
			case *ast.Ident:
				if v, ok := consts[a.Name]; ok {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

// renamed are the rows whose label is not the program's own: Prometheus
// gives these targets a service label that wins over the one on the series
// (monitoring/prometheus/prometheus.yml), and a rule sees Prometheus's.
var renamed = map[string]string{"west/ready/dashboard-backend": "dashboard", "east/ready/dashboard-backend": "dashboard"}

// A ready row with service: is judged by a rule on
// unheaded_service_ready{service="..."}. The program it names must make that
// gauge, under that label: a row for a gauge nobody makes, or a letter off,
// is a rule that says "no readiness" for ever or matches nothing.
func TestReadyRowsNameAGaugeTheCodeMakes(t *testing.T) {
	raw := overlaid(t, filepath.Join(repoRoot, "config/monitoring/expectations.yaml"))
	var reg struct {
		Expectations []struct {
			Signal, Kind, Match, Service string
		}
	}
	if err := yaml.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	seen := 0
	byDir := map[string][]string{}
	for _, r := range reg.Expectations {
		if r.Kind != "ready" || r.Service == "" {
			continue
		}
		seen++
		if _, ok := byDir[r.Match]; !ok {
			byDir[r.Match] = labels(t, r.Match)
		}
		want := r.Service
		if code, ok := renamed[r.Signal]; ok {
			want = code
		}
		if !slices.Contains(byDir[r.Match], want) {
			t.Errorf("%s: service %q, and %s gives its gauge %q: no NewServiceMetrics or WatchReady under that name", r.Signal, r.Service, r.Match, byDir[r.Match])
		}
	}
	if seen < 15 {
		t.Fatalf("%d ready rows with a service: the registry was not read as it is written", seen)
	}
}

// Only Prometheus can reach some of its targets (its own compose network).
// What it keeps of them reaches VictoriaMetrics, and so the dashboard and
// Grafana, only through remote_write's keep: a job scraped here alone and
// left out of it is a series nobody can draw.
func TestJobsOnlyPrometheusScrapesAreForwarded(t *testing.T) {
	read := func(path string) string { return string(overlaid(t, filepath.Join(repoRoot, path))) }
	jobRe := regexp.MustCompile(`(?m)^\s*-\s*job_name:\s*["']?([A-Za-z0-9_.-]+)`)
	jobs := func(text string) []string {
		var out []string
		for _, m := range jobRe.FindAllStringSubmatch(text, -1) {
			out = append(out, m[1])
		}
		return out
	}
	prom := read("monitoring/prometheus/prometheus.yml")
	vm := jobs(read("config/victoria/scrape.yml"))
	keep := regexp.MustCompile(`\[\^;\]\*;\(([a-z|_-]+)\)'`).FindStringSubmatch(prom)
	if keep == nil {
		t.Fatal("no remote_write keep of the form [^;]*;(job|job) in prometheus.yml: this test shows nothing")
	}
	forwarded := strings.Split(keep[1], "|")
	// victoria is VictoriaMetrics itself and victoria-federate reads from it.
	notForwarded := []string{"victoria", "victoria-federate"}
	n := 0
	for _, job := range jobs(prom) {
		if slices.Contains(vm, job) || slices.Contains(notForwarded, job) {
			continue
		}
		n++
		if !slices.Contains(forwarded, job) {
			t.Errorf("job %s is scraped by Prometheus alone and is not in remote_write's keep (%s)", job, keep[1])
		}
	}
	if n < 3 {
		t.Fatalf("%d jobs only Prometheus scrapes; alert-mailer, alertmanager and prometheus are three", n)
	}
}

// The time a verdict was made is exported so that somebody outside the
// program can tell a gauge that is still checked from one that is not
// (review S3). A row reads it. Its bar has to clear the oldest verdict a
// healthy service can have, both settings at their ceilings, and stay inside
// the window the ready rows themselves are given.
func TestTheCheckedAtTimeIsRead(t *testing.T) {
	var reg struct {
		Defaults struct {
			ReadyMaxSilence string `yaml:"ready_max_silence"`
		}
		Expectations []struct {
			Signal, Kind, Form, Over, Status string
		}
	}
	if err := yaml.Unmarshal(overlaid(t, filepath.Join(repoRoot, "config/monitoring/expectations.yaml")), &reg); err != nil {
		t.Fatal(err)
	}
	window, err := time.ParseDuration(reg.Defaults.ReadyMaxSilence)
	if err != nil {
		t.Fatalf("defaults.ready_max_silence %q: %v", reg.Defaults.ReadyMaxSilence, err)
	}
	bar := regexp.MustCompile(`^time\(\) - unheaded_service_ready_checked_timestamp_seconds > ([0-9]+)$`)
	found := false
	for _, r := range reg.Expectations {
		if r.Kind != "series" || !strings.Contains(r.Over, "unheaded_service_ready_checked_timestamp_seconds") {
			continue
		}
		m := bar.FindStringSubmatch(r.Over)
		if m == nil {
			t.Fatalf("%s: over %q is not `time() - unheaded_service_ready_checked_timestamp_seconds > N`: one alert a series, no aggregation that hides one service behind another", r.Signal, r.Over)
		}
		if r.Form != "over" || r.Status != "" {
			t.Errorf("%s: form %q, status %q: the row has to be owed, or nothing reads the series", r.Signal, r.Form, r.Status)
		}
		n, _ := strconv.Atoi(m[1])
		old := time.Duration(n) * time.Second
		if worst := ReadyCheckIntervalMax + ReadyCheckTimeoutMax; old <= worst {
			t.Errorf("%s: a verdict over %s old is a finding, and a healthy one can be %s old at the settings' ceilings", r.Signal, old, worst)
		}
		if old > window {
			t.Errorf("%s: a verdict may be %s old, longer than ready_max_silence %s", r.Signal, old, window)
		}
		found = true
	}
	if !found {
		t.Error("no series row reads unheaded_service_ready_checked_timestamp_seconds: a gauge that has stopped being checked passes as ready")
	}
}

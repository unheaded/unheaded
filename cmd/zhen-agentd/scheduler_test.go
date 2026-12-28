// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/champion"
	"unheaded/pkg/gungnir"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/zhenagent"
)

// fakeSchedChampion is the Champion as the scheduler sees it: runbooks by
// name (their YAML), and what runbook_execute returns for each.
type fakeSchedChampion struct {
	mu       sync.Mutex
	runbooks map[string]string
	exits    map[string]int
	errs     map[string]error
	calls    []champion.ToolCall
	cards    map[string]map[string]any
	noKanban bool
	standing bool     // inside DispatchStanding
	refusals []string // "<job> <runbook>: <cause>", one per denied runbook.schedule action
}

// approvedLines is the approval a schedulable runbook carries; the date is
// before t0, the tests' clock.
const approvedLines = "  status: approved\n  approved_by: stevie\n  approved_at: \"2026-10-01\"\n"

func newFakeSchedChampion() *fakeSchedChampion {
	return &fakeSchedChampion{
		runbooks: map[string]string{
			"observe/service-health-sweep":           "metadata:\n  name: service-health-sweep\n" + approvedLines + "steps: []\n",
			"data/conversation-memory-maintenance":   "metadata:\n  name: conversation-memory-maintenance\n" + approvedLines + "steps: []\n",
			"observe/approved-one":                   "metadata:\n  name: approved-one\n" + approvedLines + "steps: []\n",
			"observe/no-status":                      "metadata:\n  name: no-status\nsteps: []\n",
			"observe/no-approver":                    "metadata:\n  name: no-approver\n  status: approved\n  approved_at: \"2026-10-01\"\nsteps: []\n",
			"observe/no-date":                        "metadata:\n  name: no-date\n  status: approved\n  approved_by: stevie\nsteps: []\n",
			"observe/approved-tomorrow":              "metadata:\n  name: approved-tomorrow\n  status: approved\n  approved_by: stevie\n  approved_at: \"2026-10-28\"\nsteps: []\n",
			"observe/status-twice":                   "metadata:\n  name: status-twice\n  status: draft\n" + approvedLines + "steps: []\n",
			"observe/capital-a":                      "metadata:\n  name: capital-a\n  status: Approved\n  approved_by: stevie\n  approved_at: \"2026-10-01\"\nsteps: []\n",
			"network/air-gap-egress-validation":      "metadata:\n  name: air-gap-egress-validation\n  status: stub\nsteps: []\n",
			"security/mcp-write-exec-enablement":     "metadata:\n  name: mcp-write-exec-enablement\n  status: draft\n  approved_by: \"\"\nsteps: []\n",
			"wotan/active-active-cutover-unparsable": "metadata: [\n",
		},
		exits: map[string]int{},
		errs:  map[string]error{},
		cards: map[string]map[string]any{},
	}
}

func (f *fakeSchedChampion) Dispatch(_ context.Context, tc champion.ToolCall) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, tc)
	switch tc.Name {
	case "kanban_create":
		if f.noKanban {
			return nil, errors.New("no kanban store configured")
		}
		task, _ := tc.Args["task"].(map[string]any)
		id, _ := task["id"].(string)
		f.cards[id] = task
		return nil, nil
	case "kanban_update":
		if f.noKanban {
			return nil, errors.New("no kanban store configured")
		}
		id, _ := tc.Args["id"].(string)
		up, _ := tc.Args["updates"].(map[string]any)
		for k, v := range up {
			f.cards[id][k] = v
		}
		return nil, nil
	case "runbook_execute":
		if !f.standing {
			return nil, errors.New("runbook_execute held: a scheduled run goes through DispatchStanding")
		}
		name, _ := tc.Args["name"].(string)
		if err := f.errs[name]; err != nil {
			return nil, err
		}
		return &champion.RunbookExecuteResult{Name: name, ExitCode: f.exits[name], Output: "step ok\nverification: 0/1 passed\n"}, nil
	}
	return nil, errors.New("unexpected tool " + tc.Name)
}

// DispatchStanding is the real Champion's split: only this route runs a
// live runbook, as Dispatch would hold it.
func (f *fakeSchedChampion) DispatchStanding(ctx context.Context, tc champion.ToolCall) (any, error) {
	f.mu.Lock()
	f.standing = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.standing = false
		f.mu.Unlock()
	}()
	return f.Dispatch(ctx, tc)
}

func (f *fakeSchedChampion) ScheduleRefused(_ context.Context, job, runbook string, cause error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusals = append(f.refusals, job+" "+runbook+": "+cause.Error())
}

func (f *fakeSchedChampion) setRunbook(name, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runbooks[name] = body
}

func (f *fakeSchedChampion) refused() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.refusals...)
}

func (f *fakeSchedChampion) RunbookShow(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.runbooks[name]
	if !ok {
		return "", errors.New("runbook not found")
	}
	return b, nil
}

func (f *fakeSchedChampion) RunbookList(_ context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.runbooks {
		out = append(out, k)
	}
	return out, nil
}

func (f *fakeSchedChampion) executed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.Name == "runbook_execute" {
			out = append(out, c.Args["name"].(string))
		}
	}
	return out
}

type recPublisher struct {
	mu     sync.Mutex
	topics []string
}

func (p *recPublisher) PublishJSON(topic string, _ any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.topics = append(p.topics, topic)
}

func (p *recPublisher) count(topic string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, t := range p.topics {
		if t == topic {
			n++
		}
	}
	return n
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }

func writeSchedules(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "schedules.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

var t0 = time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)

func newTestScheduler(t *testing.T, body string, f *fakeSchedChampion) (*scheduler, *clock, *recPublisher, *zhenagent.MemStore) {
	t.Helper()
	clk := &clock{t: t0}
	pub := &recPublisher{}
	runs := zhenagent.NewMemStore()
	s, err := newScheduler(context.Background(), schedulerConfig{
		Champion: f, Path: writeSchedules(t, body), Runs: runs, Pub: pub, Now: clk.now,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("newScheduler: %v", err)
	}
	return s, clk, pub, runs
}

const oneJob = `version: 1
jobs:
  - name: service-health-sweep
    runbook: observe/service-health-sweep
    every: 1h
`

func TestParseSchedules(t *testing.T) {
	jobs, err := parseSchedules([]byte(`version: 1
jobs:
  - name: sweep
    runbook: observe/service-health-sweep
    every: 30m
  - name: memory
    runbook: data/conversation-memory-maintenance
    every: weekly@sun@03:00
    enabled: false
  - name: nightly
    runbook: observe/approved-one
    every: daily@02:30
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 || jobs[1].isEnabled() || !jobs[0].isEnabled() || jobs[2].Every != "daily@02:30" {
		t.Fatalf("jobs = %+v", jobs)
	}
	for name, bad := range map[string]string{
		"unknown key":    "version: 1\njobs:\n  - name: a\n    runbook: observe/x\n    every: 1h\n    command: rm\n",
		"no version":     "jobs:\n  - name: a\n    runbook: observe/x\n    every: 1h\n",
		"bad name":       "version: 1\njobs:\n  - name: A B\n    runbook: observe/x\n    every: 1h\n",
		"duplicate":      "version: 1\njobs:\n  - name: a\n    runbook: observe/x\n    every: 1h\n  - name: a\n    runbook: observe/y\n    every: 2h\n",
		"dotdot runbook": "version: 1\njobs:\n  - name: a\n    runbook: ../etc/x\n    every: 1h\n",
		"abs runbook":    "version: 1\njobs:\n  - name: a\n    runbook: /etc/passwd\n    every: 1h\n",
		"no category":    "version: 1\njobs:\n  - name: a\n    runbook: x\n    every: 1h\n",
		"seconds":        "version: 1\njobs:\n  - name: a\n    runbook: observe/x\n    every: 5s\n",
		"cron":           "version: 1\njobs:\n  - name: a\n    runbook: observe/x\n    every: '*/5 * * * *'\n",
		"bad daily":      "version: 1\njobs:\n  - name: a\n    runbook: observe/x\n    every: daily@25:00\n",
		"bad weekday":    "version: 1\njobs:\n  - name: a\n    runbook: observe/x\n    every: weekly@funday@01:00\n",
	} {
		if _, err := parseSchedules([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCadenceNext(t *testing.T) {
	for _, c := range []struct {
		every string
		after time.Time
		want  time.Time
	}{
		{"30m", t0, t0.Add(30 * time.Minute)},
		{"6h", t0, t0.Add(6 * time.Hour)},
		{"daily@03:00", t0, time.Date(2026, 10, 28, 3, 0, 0, 0, time.UTC)},
		{"daily@11:15", t0, time.Date(2026, 10, 27, 11, 15, 0, 0, time.UTC)},
		{"daily@10:00", t0, time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)},    // strictly after
		{"weekly@sun@03:00", t0, time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)}, // t0 is a Tuesday
		{"weekly@tue@11:00", t0, time.Date(2026, 10, 27, 11, 0, 0, 0, time.UTC)},
		{"weekly@tue@09:00", t0, time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)},
	} {
		cad, err := parseCadence(c.every)
		if err != nil {
			t.Fatalf("%s: %v", c.every, err)
		}
		if got := cad.next(c.after); !got.Equal(c.want) {
			t.Errorf("%s after %s = %s, want %s", c.every, c.after, got, c.want)
		}
	}
}

// A due job runs once through the Champion: a card, a run row (mode
// scheduled), the runbook, the card closed; ticks before and after it
// change nothing.
func TestScheduler_DueJobRunsOnce(t *testing.T) {
	f := newFakeSchedChampion()
	s, clk, _, runs := newTestScheduler(t, oneJob, f)
	ctx := context.Background()

	clk.set(t0.Add(30 * time.Minute))
	s.tick(ctx)
	s.wait()
	if got := f.executed(); len(got) != 0 {
		t.Fatalf("ran before it was due: %v", got)
	}
	clk.set(t0.Add(time.Hour))
	s.tick(ctx)
	s.wait()
	clk.set(t0.Add(time.Hour + time.Minute))
	s.tick(ctx)
	s.wait()
	if got := f.executed(); len(got) != 1 || got[0] != "observe/service-health-sweep" {
		t.Fatalf("executed = %v, want the runbook once", got)
	}

	// Every call went through the gate with the schedule as a direct-user
	// justification naming the file.
	for _, c := range f.calls {
		if len(c.Justification) != 1 || c.Justification[0].SourceTrust != "direct-user" || !strings.HasSuffix(c.Justification[0].SourcePath, "schedules.yaml") || c.EmittedBy != schedulerEmitter {
			t.Errorf("%s: justification %+v emitted_by %q", c.Name, c.Justification, c.EmittedBy)
		}
	}

	v := s.view()
	if len(v.Jobs) != 1 || v.Jobs[0].LastStatus != zhenagent.StatusSucceeded || v.Jobs[0].LastError != "" || v.Jobs[0].LastRun == "" {
		t.Fatalf("view = %+v", v)
	}
	if !v.Jobs[0].NextDue.Equal(t0.Add(2 * time.Hour)) {
		t.Errorf("next due = %s", v.Jobs[0].NextDue)
	}
	r, err := runs.Get(ctx, v.Jobs[0].LastRun)
	if err != nil {
		t.Fatal(err)
	}
	if r.Mode != zhenagent.ModeScheduled || r.Status != zhenagent.StatusSucceeded || r.Family != "service-health-sweep" || r.Summary.Check != "pass" {
		t.Errorf("run = %+v", r)
	}
	card := f.cards[r.CardID]
	if card == nil || card["type"] != zhenagent.ScheduledCardType || card["owner"] != zhenagent.ScheduledCardOwner || card["status"] != "done" {
		t.Errorf("card %s = %+v", r.CardID, card)
	}
}

// A failing runbook (non-zero exit: a step or the verification section
// failed) and a dispatch error are failed runs with last_error; neither
// blocks the next job in the same tick.
func TestScheduler_FailingJobDoesNotBlockTheNext(t *testing.T) {
	f := newFakeSchedChampion()
	f.exits["observe/service-health-sweep"] = 1
	f.errs["data/conversation-memory-maintenance"] = errors.New("runbook \"x\": manifest mismatch")
	s, clk, _, runs := newTestScheduler(t, `version: 1
jobs:
  - name: a-sweep
    runbook: observe/service-health-sweep
    every: 1h
  - name: b-memory
    runbook: data/conversation-memory-maintenance
    every: 1h
  - name: c-approved
    runbook: observe/approved-one
    every: 1h
`, f)
	ctx := context.Background()
	clk.set(t0.Add(time.Hour))
	s.tick(ctx)
	s.wait()
	if got := f.executed(); len(got) != 3 {
		t.Fatalf("executed = %v", got)
	}
	byName := map[string]jobView{}
	for _, j := range s.view().Jobs {
		byName[j.Name] = j
	}
	if j := byName["a-sweep"]; j.LastStatus != zhenagent.StatusFailed || !strings.Contains(j.LastError, "exit 1") || !strings.Contains(j.LastError, "verification: 0/1 passed") {
		t.Errorf("a-sweep = %+v", j)
	}
	if j := byName["b-memory"]; j.LastStatus != zhenagent.StatusFailed || !strings.Contains(j.LastError, "manifest mismatch") {
		t.Errorf("b-memory = %+v", j)
	}
	if j := byName["c-approved"]; j.LastStatus != zhenagent.StatusSucceeded {
		t.Errorf("c-approved = %+v", j)
	}
	r, _ := runs.Get(ctx, byName["a-sweep"].LastRun)
	if r.Status != zhenagent.StatusFailed || r.Summary.Check != "fail" || !strings.Contains(r.Error, "exit 1") {
		t.Errorf("failed run row = %+v", r)
	}
	if c := f.cards[r.CardID]; c["status"] != "review" {
		t.Errorf("failed run's card = %+v (want review)", c)
	}

	// The error stays until the job next succeeds.
	f.mu.Lock()
	f.exits["observe/service-health-sweep"] = 0
	f.mu.Unlock()
	clk.set(t0.Add(2 * time.Hour))
	s.tick(ctx)
	s.wait()
	for _, j := range s.view().Jobs {
		if j.Name == "a-sweep" && (j.LastStatus != zhenagent.StatusSucceeded || j.LastError != "") {
			t.Errorf("after a success: %+v", j)
		}
	}
}

// refusedRunbooks is every way the fake's runbooks are not approved, and a
// part of the sentence each is refused with.
var refusedRunbooks = map[string]string{
	"observe/no-status":                      "runbooks/observe/no-status.yaml is not approved: metadata.status is missing",
	"security/mcp-write-exec-enablement":     `runbooks/security/mcp-write-exec-enablement.yaml is not approved: metadata.status is "draft"`,
	"network/air-gap-egress-validation":      `runbooks/network/air-gap-egress-validation.yaml is not approved: metadata.status is "stub"`,
	"observe/no-approver":                    "metadata.approved_by is missing",
	"observe/no-date":                        "metadata.approved_at is missing",
	"observe/approved-tomorrow":              "metadata.approved_at 2026-10-28 is in the future",
	"observe/status-twice":                   "metadata.status is given twice",
	"observe/capital-a":                      `metadata.status is "Approved"`,
	"wotan/active-active-cutover-unparsable": "not valid YAML",
	"observe/no-such":                        "runbook not found",
}

// refusedGauge is the job's zhen_scheduler_job_refused, "" without a series.
func refusedGauge(t *testing.T, job string) string {
	t.Helper()
	line := grepMetric(scrape(t), `zhen_scheduler_job_refused{schedule="`+job+`"}`)
	return line[strings.LastIndex(line, " ")+1:]
}

// A job whose runbook is not approved (champion.RunbookApproval, the rule a
// live run answers to: no status, a draft, a stub, an approval without
// approver or date, a date after the scheduler's clock, a duplicated key,
// another spelling) or cannot be read does not stop the daemon, whether it
// comes from the schedule file or the state overlay. It is held: one WARN
// naming job, runbook and state, one denied action, the gauge at 1, listed
// with the reason, never run and no run recorded, removable; and it runs by
// itself from the slot at which its runbook is approved.
func TestScheduler_RefusedJobIsHeldNotFatal(t *testing.T) {
	ctx := context.Background()
	for _, source := range []string{"config", "added"} {
		for rb, want := range refusedRunbooks {
			f := newFakeSchedChampion()
			clk := &clock{t: t0}
			var logs bytes.Buffer
			job := scheduleJob{Name: "x", Runbook: rb, Every: "1h"}
			file, state := "version: 1\njobs: []\n", filepath.Join(t.TempDir(), "state.json")
			if source == "config" {
				file = "version: 1\njobs:\n  - name: x\n    runbook: " + rb + "\n    every: 1h\n"
			} else {
				b, err := json.Marshal(scheduleState{Added: []scheduleJob{job}})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(state, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := schedulerConfig{Champion: f, Path: writeSchedules(t, file), StatePath: state, Runs: zhenagent.NewMemStore(),
				Now: clk.now, Log: slog.New(slog.NewJSONHandler(&logs, nil))}
			s, err := newScheduler(ctx, cfg)
			if err != nil {
				t.Errorf("%s from %s stopped the daemon: %v", rb, source, err)
				continue
			}
			check := func(when string) {
				t.Helper()
				jobs := s.view().Jobs
				if len(jobs) != 1 || jobs[0].Name != "x" || jobs[0].Runbook != rb || jobs[0].Source != source || !strings.Contains(jobs[0].Refused, want) || jobs[0].Note != refusedNote {
					t.Errorf("%s from %s, %s: listed as %+v, want it refused with %q", rb, source, when, jobs, want)
				}
				if got := f.refused(); len(got) != 1 || !strings.HasPrefix(got[0], "x "+rb+": ") || !strings.Contains(got[0], want) {
					t.Errorf("%s from %s, %s: denied actions %q, want one with the reason", rb, source, when, got)
				}
				if n := strings.Count(logs.String(), `"level":"WARN"`); n != 1 {
					t.Errorf("%s from %s, %s: %d warnings, want one:\n%s", rb, source, when, n, logs.String())
				}
				if g := refusedGauge(t, "x"); g != "1" {
					t.Errorf("%s from %s, %s: gauge %q, want 1", rb, source, when, g)
				}
			}
			check("at load")
			var line map[string]any
			_ = json.Unmarshal(logs.Bytes(), &line)
			if reason, _ := line["reason"].(string); line["msg"] != "scheduler_job_refused" || line["job"] != "x" || line["runbook"] != rb || line["source"] != source || !strings.Contains(reason, want) {
				t.Errorf("%s from %s: the warning is %v", rb, source, line)
			}
			if got := s.summary(); !strings.HasPrefix(got, "1 job(s), 1 refused") {
				t.Errorf("start line %q", got)
			}

			// Its slots go by: asked again, still held, nothing runs and
			// nothing is recorded.
			for h := 1; h <= 2; h++ {
				clk.set(t0.Add(time.Duration(h) * time.Hour))
				s.tick(ctx)
				s.wait()
			}
			check("after two slots")
			if j := s.view().Jobs[0]; len(f.calls) != 0 || j.LastRun != "" || !j.NextDue.Equal(t0.Add(3*time.Hour)) {
				t.Errorf("%s from %s: a held job left %d calls, view %+v", rb, source, len(f.calls), j)
			}

			// Approved: the next slot runs it, with nobody touching the schedule.
			f.setRunbook(rb, "metadata:\n  name: x\n"+approvedLines+"steps: []\n")
			clk.set(t0.Add(3*time.Hour - time.Minute))
			s.tick(ctx)
			s.wait()
			if got := f.executed(); len(got) != 0 {
				t.Errorf("%s from %s: ran between slots: %v", rb, source, got)
			}
			clk.set(t0.Add(3 * time.Hour))
			s.tick(ctx)
			s.wait()
			j := s.view().Jobs[0]
			if got := f.executed(); len(got) != 1 || got[0] != rb || j.Refused != "" || j.Note != "" || j.LastStatus != zhenagent.StatusSucceeded {
				t.Errorf("%s from %s, approved: executed %v, view %+v", rb, source, got, j)
			}
			if g := refusedGauge(t, "x"); g != "0" {
				t.Errorf("%s from %s, approved: gauge %q, want 0", rb, source, g)
			}

			// Refused at a restart, it can be removed, and stays removed.
			f.setRunbook(rb, "metadata:\n  name: x\nsteps: []\n")
			if s, err = newScheduler(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpdateSchedule(ctx, "remove", map[string]any{"name": "x"}); err != nil {
				t.Errorf("%s from %s: a refused job cannot be removed: %v", rb, source, err)
			}
			if g := refusedGauge(t, "x"); g != "" {
				t.Errorf("%s from %s, removed: gauge %q, want no series", rb, source, g)
			}
			f.setRunbook(rb, "metadata:\n  name: x\n"+approvedLines+"steps: []\n")
			if s, err = newScheduler(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			if jobs := s.view().Jobs; len(jobs) != 0 {
				t.Errorf("%s from %s: removed and back after a restart: %+v", rb, source, jobs)
			}
		}
	}
}

// A refused job holds up nothing else, and a disabled one is judged, listed
// and cleared like the rest but never run.
func TestScheduler_RefusedJobBesideOthers(t *testing.T) {
	ctx := context.Background()
	f := newFakeSchedChampion()
	s, clk, _, _ := newTestScheduler(t, `version: 1
jobs:
  - name: a-refused
    runbook: observe/no-status
    every: 1h
  - name: b-disabled
    runbook: security/mcp-write-exec-enablement
    every: 1h
    enabled: false
  - name: c-approved
    runbook: observe/approved-one
    every: 1h
`, f)
	view := func() map[string]jobView {
		m := map[string]jobView{}
		for _, j := range s.view().Jobs {
			m[j.Name] = j
		}
		return m
	}
	if v := view(); v["a-refused"].Refused == "" || v["b-disabled"].Refused == "" || v["b-disabled"].Enabled || v["c-approved"].Refused != "" {
		t.Fatalf("view = %+v", v)
	}
	if g := refusedGauge(t, "c-approved"); g != "0" {
		t.Errorf("gauge of a job that runs: %q, want 0", g)
	}
	if n := len(f.refused()); n != 2 {
		t.Errorf("%d denied actions, want 2: %q", n, f.refused())
	}
	f.setRunbook("security/mcp-write-exec-enablement", "metadata:\n  name: x\n"+approvedLines)
	clk.set(t0.Add(time.Hour))
	s.tick(ctx)
	s.wait()
	if got := f.executed(); len(got) != 1 || got[0] != "observe/approved-one" {
		t.Errorf("executed %v, want the approved job alone", got)
	}
	if v := view(); v["a-refused"].Refused == "" || v["b-disabled"].Refused != "" || v["b-disabled"].LastRun != "" {
		t.Errorf("after a slot: %+v", v)
	}
}

// An added job replaces the file's job of that name, so only the one that
// is on the schedule is judged.
func TestScheduler_AReplacedFileJobIsNotReported(t *testing.T) {
	f := newFakeSchedChampion()
	state := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(state, []byte(`{"added":[{"name":"x","runbook":"observe/approved-one","every":"1h"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := newScheduler(context.Background(), schedulerConfig{Champion: f, StatePath: state, Runs: zhenagent.NewMemStore(), Now: func() time.Time { return t0 },
		Path: writeSchedules(t, "version: 1\njobs:\n  - name: x\n    runbook: observe/no-status\n    every: 1h\n"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if jobs := s.view().Jobs; len(jobs) != 1 || jobs[0].Runbook != "observe/approved-one" || jobs[0].Refused != "" || len(f.refused()) != 0 {
		t.Errorf("jobs %+v, denied %q", jobs, f.refused())
	}
}

// A schedule file or state file that does not parse still stops the start:
// what it says is unknown, so there is nothing to hold.
func TestScheduler_MalformedFileIsFatal(t *testing.T) {
	f := newFakeSchedChampion()
	bad := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]schedulerConfig{
		"not YAML":       {Path: writeSchedules(t, "version: 1\njobs: [\n")},
		"an unknown key": {Path: writeSchedules(t, oneJob+"    command: id\n")},
		"no file":        {Path: filepath.Join(t.TempDir(), "absent.yaml")},
		"state not JSON": {Path: writeSchedules(t, oneJob), StatePath: bad},
	} {
		cfg.Champion, cfg.Log = f, slog.New(slog.NewTextHandler(io.Discard, nil))
		if _, err := newScheduler(context.Background(), cfg); err == nil {
			t.Errorf("%s: the scheduler started", name)
		}
	}
}

// Adding a job for a runbook that is not approved is an error (a person
// asked), and an approval that goes away while the daemon runs is one
// failed run, then a held job.
func TestScheduler_OnlyApprovedRunbooks(t *testing.T) {
	f := newFakeSchedChampion()
	// When a job is added (schedule_update).
	s, clk, _, _ := newTestScheduler(t, oneJob, f)
	ctx := context.Background()
	for rb, want := range refusedRunbooks {
		_, err := s.UpdateSchedule(ctx, "add", map[string]any{"name": "x", "runbook": rb, "every": "1h"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s added: err = %v, want %q", rb, err, want)
		}
	}
	if n := len(s.view().Jobs); n != 1 {
		t.Fatalf("%d jobs after the refused adds, want the one from the file", n)
	}

	if n := len(f.refused()); n != 0 {
		t.Errorf("a refused add is the schedule.update action's failure, not %d more rows", n)
	}

	// The approval was there at load and is gone at the slot: that run
	// fails (a card in review, a run row) and the job is held from then on.
	for i, body := range []string{
		"metadata:\n  name: service-health-sweep\nsteps: []\n",
		"metadata:\n  name: service-health-sweep\n  status: draft\n  approved_by: \"\"\n",
		"metadata:\n  name: service-health-sweep\n  status: approved\n  approved_by: stevie\n  approved_at: \"2026-12-31\"\nsteps: []\n",
	} {
		f.setRunbook("observe/service-health-sweep", body)
		clk.set(t0.Add(time.Duration(i+1) * time.Hour))
		s.tick(ctx)
		s.wait()
		if got := f.executed(); len(got) != 0 {
			t.Fatalf("an unapproved runbook ran: %v (%q)", got, body)
		}
		if j := s.view().Jobs[0]; j.LastStatus != zhenagent.StatusFailed || !strings.Contains(j.LastError, "runbooks/observe/service-health-sweep.yaml is not approved") || j.Refused == "" {
			t.Errorf("job = %+v (%q)", j, body)
		}
		if len(f.cards) != 1 || len(f.refused()) != 1 {
			t.Errorf("slot %d: %d cards and %d denied actions, want one of each", i+1, len(f.cards), len(f.refused()))
		}
	}
	// The listing gives today's reason, not the first one.
	if j := s.view().Jobs[0]; !strings.Contains(j.Refused, "approved_at 2026-12-31 is in the future") {
		t.Errorf("refused = %q", j.Refused)
	}
	// Approved again: the next slot runs.
	f.setRunbook("observe/service-health-sweep", "metadata:\n  name: service-health-sweep\n"+approvedLines+"steps: []\n")
	clk.set(t0.Add(4 * time.Hour))
	s.tick(ctx)
	s.wait()
	if got := f.executed(); len(got) != 1 {
		t.Fatalf("executed = %v, want the approved runbook once", got)
	}
	if j := s.view().Jobs[0]; j.Refused != "" || j.LastStatus != zhenagent.StatusSucceeded {
		t.Errorf("job = %+v", j)
	}
}

// Every tick beats: the gauge and zhen.scheduler.heartbeat, paused or not.
func TestScheduler_HeartbeatEveryTick(t *testing.T) {
	f := newFakeSchedChampion()
	s, clk, pub, _ := newTestScheduler(t, oneJob, f)
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		clk.set(t0.Add(time.Duration(i) * time.Minute))
		s.tick(ctx)
	}
	s.wait()
	if n := pub.count(topicSchedulerHeartbeat); n != 3 {
		t.Errorf("heartbeats published = %d, want 3", n)
	}
	line := grepMetric(scrape(t), "zhen_scheduler_heartbeat_timestamp_seconds ")
	var got float64
	if _, err := fmt.Sscanf(strings.TrimPrefix(line, "zhen_scheduler_heartbeat_timestamp_seconds "), "%g", &got); err != nil || int64(got) != t0.Add(3*time.Minute).Unix() {
		t.Errorf("gauge %q, want the last tick %d (%v)", line, t0.Add(3*time.Minute).Unix(), err)
	}

	if _, err := s.UpdateSchedule(ctx, "pause", map[string]any{"paused": true}); err != nil {
		t.Fatal(err)
	}
	clk.set(t0.Add(2 * time.Hour))
	s.tick(ctx)
	s.wait()
	if got := f.executed(); len(got) != 0 {
		t.Errorf("paused scheduler ran %v", got)
	}
	if n := pub.count(topicSchedulerHeartbeat); n != 4 {
		t.Errorf("a paused scheduler stopped beating: %d", n)
	}
	if _, err := s.UpdateSchedule(ctx, "pause", map[string]any{"paused": false}); err != nil {
		t.Fatal(err)
	}
	s.tick(ctx)
	s.wait()
	if got := f.executed(); len(got) != 1 {
		t.Errorf("resumed scheduler ran %v", got)
	}
}

func scrape(t *testing.T) string {
	t.Helper()
	rec := httptest.NewRecorder()
	prom.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return rec.Body.String()
}

func grepMetric(body, prefix string) string {
	var out []string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// add, remove and pause change the live schedule and survive a restart
// through the state file; the config file itself is never written.
func TestScheduler_UpdateAndPersist(t *testing.T) {
	f := newFakeSchedChampion()
	cfg := writeSchedules(t, oneJob)
	state := filepath.Join(t.TempDir(), "state.json")
	mk := func() *scheduler {
		s, err := newScheduler(context.Background(), schedulerConfig{Champion: f, Path: cfg, StatePath: state, Runs: zhenagent.NewMemStore(),
			Now: func() time.Time { return t0 }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := mk()
	ctx := context.Background()
	// A bare name resolves to its one runbook.
	if _, err := s.UpdateSchedule(ctx, "add", map[string]any{"name": "approved-one", "every": "daily@04:00"}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := s.UpdateSchedule(ctx, "add", map[string]any{"name": "x", "runbook": "security/mcp-write-exec-enablement", "every": "1h"}); err == nil || !strings.Contains(err.Error(), "draft") {
		t.Errorf("draft runbook added: %v", err)
	}
	if _, err := s.UpdateSchedule(ctx, "add", map[string]any{"name": "y", "runbook": "observe/approved-one", "every": "1s"}); err == nil {
		t.Error("bad interval added")
	}
	// A value of the wrong type is refused, never left out: this job was to stay off.
	for k, v := range map[string]any{"enabled": "false", "catch_up": 1.0, "every": 5.0, "runbook": true, "name": 7.0} {
		args := map[string]any{"name": "z", "runbook": "observe/approved-one", "every": "1h", k: v}
		if out, err := s.UpdateSchedule(ctx, "add", args); err == nil || !strings.Contains(err.Error(), `add: "`+k+`" must be`) {
			t.Errorf("add with %s %v: %+v, %v", k, v, out, err)
		}
	}
	if _, err := s.UpdateSchedule(ctx, "remove", map[string]any{"name": "service-health-sweep"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := s.UpdateSchedule(ctx, "remove", map[string]any{"name": "nope"}); err == nil {
		t.Error("removing an unknown job succeeded")
	}
	if _, err := s.UpdateSchedule(ctx, "frobnicate", nil); err == nil {
		t.Error("unknown op accepted")
	}
	before, _ := os.ReadFile(cfg)
	if string(before) != oneJob {
		t.Error("the config file was rewritten")
	}

	again := mk().view()
	if len(again.Jobs) != 1 || again.Jobs[0].Name != "approved-one" || again.Jobs[0].Runbook != "observe/approved-one" || again.Jobs[0].Source != "added" {
		t.Fatalf("after restart = %+v", again)
	}
	if fi, err := os.Stat(state); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("state file: %v %v", fi, err)
	}
}

const catchUpJobs = `version: 1
jobs:
  - name: nightly
    runbook: observe/service-health-sweep
    every: daily@02:00
    catch_up: true
  - name: plain
    runbook: observe/approved-one
    every: daily@02:00
`

// A catch_up job does not lose a slot to downtime: never run, it is due at
// the first tick; started again after its slot went by, it is due at once;
// started again before the slot, it waits for it. A job without catch_up
// skips the missed slot, as it always did.
func TestScheduler_CatchUpRunsAMissedSlot(t *testing.T) {
	f := newFakeSchedChampion()
	cfg := writeSchedules(t, catchUpJobs)
	state := filepath.Join(t.TempDir(), "state.json")
	clk := &clock{t: t0} // 2026-10-27 10:00 UTC
	mk := func() *scheduler {
		s, err := newScheduler(context.Background(), schedulerConfig{Champion: f, Path: cfg, StatePath: state, Runs: zhenagent.NewMemStore(),
			Now: clk.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ctx := context.Background()
	runs := func() int {
		n := 0
		for _, rb := range f.executed() {
			if rb == "observe/service-health-sweep" {
				n++
			}
		}
		return n
	}
	tick := func(s *scheduler) { s.tick(ctx); s.wait() }

	// First start, never run: due now. The plain job waits for 02:00.
	s := mk()
	tick(s)
	if runs() != 1 {
		t.Fatalf("never-run catch_up job: %d runs at the first tick, want 1", runs())
	}
	for _, rb := range f.executed() {
		if rb == "observe/approved-one" {
			t.Fatal("a job without catch_up ran at start")
		}
	}
	// Still up an hour later: not due again before the slot.
	clk.set(t0.Add(time.Hour))
	tick(s)
	if runs() != 1 {
		t.Fatalf("ran again before its slot: %d", runs())
	}

	// Down over 02:00, back at 03:40 the next day: due at once.
	clk.set(time.Date(2026, 10, 28, 3, 40, 0, 0, time.UTC))
	s = mk()
	tick(s)
	if runs() != 2 {
		t.Fatalf("missed slot not caught up: %d runs, want 2", runs())
	}
	for _, rb := range f.executed() {
		if rb == "observe/approved-one" {
			t.Fatal("a job without catch_up caught up a missed slot")
		}
	}

	// Restarted the same evening, before the next slot: nothing is owed.
	clk.set(time.Date(2026, 10, 28, 22, 0, 0, 0, time.UTC))
	s = mk()
	tick(s)
	if runs() != 2 {
		t.Fatalf("ran with no slot missed: %d", runs())
	}
	// Up through 02:00: the slot itself.
	clk.set(time.Date(2026, 10, 29, 2, 0, 0, 0, time.UTC))
	tick(s)
	if runs() != 3 {
		t.Fatalf("the slot did not run: %d", runs())
	}

	// A recorded start in the future (a clock that was wrong) is not
	// believed: the job waits for its next slot instead of never running
	// or running on every start.
	clk.set(time.Date(2026, 10, 29, 3, 0, 0, 0, time.UTC))
	b, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	var st scheduleState
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	st.LastStarted["nightly"] = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	b, _ = json.Marshal(st)
	if err := os.WriteFile(state, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s = mk()
	if got, want := s.view().Jobs[0].NextDue, time.Date(2026, 10, 30, 2, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("future last start: next due %v, want %v", got, want)
	}
	if !s.view().Jobs[0].CatchUp || s.view().Jobs[1].CatchUp {
		t.Errorf("catch_up not shown per job: %+v", s.view().Jobs)
	}
}

// Each job's last success is a gauge that survives a restart; a job that
// has never succeeded counts from when the scheduler first saw it, and a
// failed run does not move it.
func TestScheduler_LastSuccessSurvivesRestart(t *testing.T) {
	f := newFakeSchedChampion()
	cfg := writeSchedules(t, `version: 1
jobs:
  - name: lastok
    runbook: observe/service-health-sweep
    every: 1h
`)
	state := filepath.Join(t.TempDir(), "state.json")
	clk := &clock{t: t0}
	mk := func() *scheduler {
		s, err := newScheduler(context.Background(), schedulerConfig{Champion: f, Path: cfg, StatePath: state, Runs: zhenagent.NewMemStore(),
			Now: clk.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ctx := context.Background()
	// The gauge's value as a Unix time, or "" when the series is absent.
	gauge := func() string {
		line := grepMetric(scrape(t), `zhen_scheduler_job_last_success_timestamp_seconds{schedule="lastok"}`)
		if line == "" {
			return ""
		}
		v, err := strconv.ParseFloat(line[strings.LastIndex(line, " ")+1:], 64)
		if err != nil {
			t.Fatalf("gauge line %q: %v", line, err)
		}
		return strconv.FormatInt(int64(v), 10)
	}
	want := func(at time.Time) string { return strconv.FormatInt(at.Unix(), 10) }

	s := mk()
	if got := gauge(); got != want(t0) {
		t.Fatalf("never succeeded: %q, want first-seen %q", got, want(t0))
	}
	ok := t0.Add(time.Hour)
	clk.set(ok)
	s.tick(ctx)
	s.wait()
	if got := gauge(); got != want(ok) {
		t.Fatalf("after a success: %q, want %q", got, want(ok))
	}
	// A failed run leaves it where it was.
	f.mu.Lock()
	f.exits["observe/service-health-sweep"] = 1
	f.mu.Unlock()
	clk.set(t0.Add(2 * time.Hour))
	s.tick(ctx)
	s.wait()
	if got := gauge(); got != want(ok) {
		t.Fatalf("after a failure: %q, want still %q", got, want(ok))
	}
	// A restart days later still says when it last succeeded.
	clk.set(t0.Add(72 * time.Hour))
	mk()
	if got := gauge(); got != want(ok) {
		t.Fatalf("after a restart: %q, want %q", got, want(ok))
	}
	// Removed, the series goes: a job that is gone must not alarm.
	s = mk()
	if _, err := s.UpdateSchedule(ctx, "remove", map[string]any{"name": "lastok"}); err != nil {
		t.Fatal(err)
	}
	if got := gauge(); got != "" {
		t.Fatalf("after remove: %q, want no series", got)
	}
}

// failingRuns is a Well that refuses every insert.
type failingRuns struct{ *zhenagent.MemStore }

func (failingRuns) BeginScheduled(context.Context, zhenagent.Run) error {
	return errors.New("the Well is unreachable")
}

// A run the Well cannot record is still run and kept in memory.
func TestScheduler_WellDownKeepsTheRunInMemory(t *testing.T) {
	f := newFakeSchedChampion()
	clk := &clock{t: t0}
	s, err := newScheduler(context.Background(), schedulerConfig{Champion: f, Path: writeSchedules(t, oneJob),
		Runs: failingRuns{zhenagent.NewMemStore()}, Now: clk.now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	clk.set(t0.Add(time.Hour))
	s.tick(context.Background())
	s.wait()
	j := s.view().Jobs[0]
	if j.LastStatus != zhenagent.StatusSucceeded {
		t.Fatalf("job = %+v", j)
	}
	if r, err := s.mem.Get(context.Background(), j.LastRun); err != nil || r.Status != zhenagent.StatusSucceeded {
		t.Errorf("memory run = %+v %v", r, err)
	}
	if !strings.Contains(scrape(t), "zhen_scheduler_record_failures_total") {
		t.Error("no record-failure counter")
	}
}

// sealTestManifest seals root's manifest as a person would, with the public
// half outside the root.
func sealTestManifest(t *testing.T, root string) {
	t.Helper()
	key := gungnir.GenerateDevKey()
	path := filepath.Join(root, "runbooks", champion.RunbookManifestFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seal, err := champion.SealRunbookManifest(raw, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+champion.RunbookSealSuffix, seal, 0o600); err != nil {
		t.Fatal(err)
	}
	pubPath := filepath.Join(t.TempDir(), "runbook-manifest.pub")
	if err := os.WriteFile(pubPath, key.Public().Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(pubPath), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(champion.RunbookManifestKeyEnv, pubPath)
}

// The gate itself, not a fake: a scheduled job still runs its runbook, and
// the same call from a model loop does not, whatever it cites.
func TestScheduler_StandingJobRunsPastTheHoldAModelLoopDoesNot(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	srv, root := toolExecServer(t, nil)
	body := []byte("metadata:\n  name: sweep\n  status: approved\n  approved_by: stevie\n  approved_at: \"2026-11-18\"\nsteps: []\n")
	marker := filepath.Join(root, "ran")
	sum := sha256.Sum256(body)
	for p, b := range map[string][]byte{
		"runbooks/observe/sweep.yaml": body,
		"runbooks/MANIFEST.sha256":    []byte(hex.EncodeToString(sum[:]) + "  observe/sweep.yaml\n"),
		"scripts/run-runbook.py":      []byte("open(" + strconv.Quote(marker) + ", 'a').write('x')\n"),
	} {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sealTestManifest(t, root)
	champ, err := srv.pool.get(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newScheduler(context.Background(), schedulerConfig{Champion: champ, Path: writeSchedules(t, "version: 1\njobs: []\n"),
		Runs: zhenagent.NewMemStore(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	code, resp := postToolExec(t, srv, map[string]any{"tool": "runbook_execute", "args": map[string]any{"name": "observe/sweep"}, "emitted_by": "zhen-agent",
		"justification": []map[string]any{{"topic": "t", "source_trust": "canonical"}}})
	if code == http.StatusOK || resp.PendingToken != "" {
		t.Fatalf("a model loop's runbook_execute: %d %+v", code, resp)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a model loop ran a runbook")
	}
	if err := s.execute(context.Background(), dueJob{name: "sweep", runbook: "observe/sweep"}, s.refs("sweep")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the scheduled job did not run: %v", err)
	}
}

// The HTTP surface: add/remove/pause go through the Champion gate as
// schedule_update; add, remove and resume are held for a person, while
// pausing stays immediate; list reads the schedule; without -scheduler they
// 503.
func TestSchedulerEndpoints(t *testing.T) {
	srv, root := toolExecServer(t, nil)
	if err := os.MkdirAll(filepath.Join(root, "runbooks", "observe"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "runbooks", "observe", "service-health-sweep.yaml"), []byte("metadata:\n  name: service-health-sweep\n"+approvedLines+"steps: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "runbooks", "observe", "no-status.yaml"), []byte("metadata:\n  name: no-status\nsteps: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	post := func(path string, body map[string]any) (int, map[string]any) {
		rec := as("stevie", srv.schedulerMux().ServeHTTP, http.MethodPost, path, body)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	confirmed := func(path string, body map[string]any) (int, map[string]any) {
		t.Helper()
		code, out := post(path, body)
		tok, _ := out["pending_token"].(string)
		if code != http.StatusForbidden || out["status"] != "pending_confirmation" || tok == "" {
			t.Fatalf("%s was not held: %d %v", path, code, out)
		}
		rec := as("stevie", srv.handleConfirm, http.MethodPost, "/api/v1/agent/confirm", map[string]any{"token": tok})
		var res map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		return rec.Code, res
	}
	if code, _ := post("/api/v1/scheduler/list", nil); code != http.StatusServiceUnavailable {
		t.Errorf("list without -scheduler: %d", code)
	}
	if code, _ := post("/api/v1/scheduler/add", map[string]any{"name": "service-health-sweep", "every": "1h", "justification": directUserRefs()}); code != http.StatusServiceUnavailable {
		t.Errorf("add without -scheduler: %d", code)
	}

	champ, err := srv.pool.get(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newScheduler(context.Background(), schedulerConfig{Champion: champ, Path: writeSchedules(t, "version: 1\njobs: []\n"),
		Runs: zhenagent.NewMemStore(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	srv.attachScheduler(s)

	if code, out := post("/api/v1/scheduler/add", map[string]any{"name": "service-health-sweep", "every": "1h"}); code != http.StatusBadRequest || out["status"] != "denied" {
		t.Errorf("add without justification: %d %v", code, out)
	}
	if code, out := post("/api/v1/scheduler/add", map[string]any{"name": "service-health-sweep", "every": "1h", "emitted_by": "zhen-agent", "justification": directUserRefs()}); code == http.StatusOK {
		t.Errorf("an agent loop added a schedule: %d %v", code, out)
	}
	if len(s.view().Jobs) != 0 {
		t.Fatal("a refused add changed the schedule")
	}
	// A person's confirmed schedule_update does not put an unapproved
	// runbook on the schedule either.
	if code, out := confirmed("/api/v1/scheduler/add", map[string]any{"name": "no-status", "every": "1h", "emitted_by": "zhen-web-ui", "justification": directUserRefs()}); code == http.StatusOK ||
		!strings.Contains(fmt.Sprint(out["reason"]), "runbooks/observe/no-status.yaml is not approved: metadata.status is missing") {
		t.Errorf("confirmed add of a runbook with no status: %d %v", code, out)
	}
	if len(s.view().Jobs) != 0 {
		t.Fatal("a refused add changed the schedule")
	}
	if code, out := confirmed("/api/v1/scheduler/add", map[string]any{"name": "service-health-sweep", "every": "1h", "emitted_by": "zhen-web-ui", "justification": directUserRefs()}); code != http.StatusOK || out["status"] != "ok" {
		t.Fatalf("direct-user add: %d %v", code, out)
	}
	code, out := post("/api/v1/scheduler/list", nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, out)
	}
	jobs, _ := out["jobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["runbook"] != "observe/service-health-sweep" {
		t.Fatalf("list = %v", out)
	}
	if code, out := post("/api/v1/scheduler/pause", map[string]any{"paused": true, "justification": directUserRefs()}); code != http.StatusOK || !s.view().Paused {
		t.Errorf("pause: %d %v", code, out)
	}
	if code, out := confirmed("/api/v1/scheduler/pause", map[string]any{"paused": false, "justification": directUserRefs()}); code != http.StatusOK || s.view().Paused {
		t.Errorf("resume: %d %v", code, out)
	}
	// zhen-cli's /schedule reaches the same tool through /api/v1/tool/exec.
	if code, out := post("/api/v1/scheduler/pause", map[string]any{"paused": true, "justification": directUserRefs()}); code != http.StatusOK || !s.view().Paused {
		t.Fatalf("pause: %d %v", code, out)
	}
	rec := as("stevie", srv.handleToolExec, http.MethodPost, "/api/v1/tool/exec", map[string]any{
		"tool": "schedule_update", "args": map[string]any{"op": "pause", "paused": false}, "emitted_by": "zhen-cli", "justification": directUserRefs(),
	})
	var held toolExecResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &held)
	if rec.Code != http.StatusForbidden || held.Status != "pending_confirmation" || held.PendingToken == "" || !s.view().Paused {
		t.Fatalf("a resume through tool/exec was not held: %d %+v", rec.Code, held)
	}
	if rec := as("stevie", srv.handleConfirm, http.MethodPost, "/api/v1/agent/confirm", map[string]any{"token": held.PendingToken}); rec.Code != http.StatusOK || s.view().Paused {
		t.Fatalf("confirming the resume: %d %s", rec.Code, rec.Body.String())
	}
	// Its approval withdrawn, the list says so and why, and it can be removed.
	if err := os.WriteFile(filepath.Join(root, "runbooks", "observe", "service-health-sweep.yaml"), []byte("metadata:\n  name: service-health-sweep\n  status: draft\nsteps: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.recheck(context.Background(), "service-health-sweep", "observe/service-health-sweep", "slot"); err == nil {
		t.Fatal("a draft passed")
	}
	_, out = post("/api/v1/scheduler/list", nil)
	jobs, _ = out["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatalf("list = %v", out)
	}
	if j := jobs[0].(map[string]any); !strings.Contains(fmt.Sprint(j["refused"]), `is not approved: metadata.status is "draft"`) || j["note"] != refusedNote {
		t.Errorf("a refused job is listed as %v", j)
	}
	if code, out := confirmed("/api/v1/scheduler/remove", map[string]any{"name": "service-health-sweep", "justification": directUserRefs()}); code != http.StatusOK || len(s.view().Jobs) != 0 {
		t.Errorf("remove: %d %v", code, out)
	}
	if code, _ := post("/api/v1/scheduler/add", map[string]any{"name": "x", "every": "1h", "command": "id", "justification": directUserRefs()}); code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d", code)
	}
}

// The board's writer (app_kanban) may be named apart from the audit DSN:
// app_zhen cannot INSERT kanban_tasks, and a scheduled run's row needs
// its card (foreign key).
func TestKanbanDSN_PrefersTheBoardsWriter(t *testing.T) {
	t.Setenv("WELL_DSN", "host=a user=app_zhen")
	t.Setenv("WELL_KANBAN_DSN", "")
	if got := kanbanDSN(); got != "host=a user=app_zhen" {
		t.Errorf("fallback = %q", got)
	}
	t.Setenv("WELL_KANBAN_DSN", " host=a user=app_kanban ")
	if got := kanbanDSN(); got != "host=a user=app_kanban" {
		t.Errorf("WELL_KANBAN_DSN = %q", got)
	}
}

// repoChampion is a Champion on this repository, over its real runbooks.
func repoChampion(t *testing.T) (*champion.Champion, string) {
	t.Helper()
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	champ, err := champion.New(champion.Config{ProjectRoot: repo}, nopActionStore{})
	if err != nil {
		t.Fatal(err)
	}
	return champ, repo
}

// The shipped configs/zhen-schedules.yaml loads against the repository's
// runbooks and holds no job that would be refused. It may hold no job at
// all: the one approved runbook runs on the platform's timer, not Zhen's.
func TestShippedSchedules(t *testing.T) {
	champ, repo := repoChampion(t)
	s, err := newScheduler(context.Background(), schedulerConfig{Champion: champ, Path: filepath.Join(repo, "configs", "zhen-schedules.yaml"),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("configs/zhen-schedules.yaml: %v", err)
	}
	for _, j := range s.view().Jobs {
		if j.Refused != "" {
			t.Errorf("configs/zhen-schedules.yaml ships a job that is refused: %+v", j)
		}
	}
}

// Jobs from a file, judged by the real Champion on the repository's own
// runbooks: the approved one is taken, the one a host's older file still
// names is held.
func TestScheduler_FileJobsAgainstTheRepositorysRunbooks(t *testing.T) {
	champ, _ := repoChampion(t)
	s, err := newScheduler(context.Background(), schedulerConfig{Champion: champ, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Path: writeSchedules(t, `version: 1
jobs:
  - name: audit
    runbook: security/ioc-audit
    every: daily@02:00
  - name: memory
    runbook: data/conversation-memory-maintenance
    every: weekly@sun@03:00
    enabled: false
`)})
	if err != nil {
		t.Fatal(err)
	}
	jobs := s.view().Jobs
	if len(jobs) != 2 || jobs[0].Name != "audit" || jobs[0].Refused != "" {
		t.Errorf("jobs = %+v, want security/ioc-audit on the schedule", jobs)
	}
	if len(jobs) == 2 && !strings.Contains(jobs[1].Refused, "runbooks/data/conversation-memory-maintenance.yaml is not approved: ") {
		t.Errorf("memory = %+v, want it refused", jobs[1])
	}
}

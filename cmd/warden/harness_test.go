// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/expectations"
)

// TestMain lets the test binary stand in for systemctl: realSystemctl runs
// it with systemctl's own argv, whose first word is "show".
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "show" {
		fakeSystemctlProcess(os.Args[1:])
		return
	}
	os.Exit(m.Run())
}

// fakeSystemctlProcess answers like systemctl for the units after "--", with
// the properties asked for. A unit whose name begins with hang never answers;
// big.service answers without end; refused.service is an exit 1; and
// env.service is answered only when the environment is LC_ALL=C and no more.
func fakeSystemctlProcess(argv []string) {
	units := argv[slices.Index(argv, "--")+1:]
	for i, u := range units {
		switch {
		case strings.HasPrefix(u, "hang"):
			time.Sleep(time.Minute)
		case u == "big.service":
			for range 3 << 10 {
				_, _ = os.Stdout.WriteString(strings.Repeat("x", 1<<10))
			}
		case u == "refused.service", u == "env.service" && !slices.Equal(os.Environ(), []string{"LC_ALL=C"}):
			os.Exit(1)
		}
		if i > 0 {
			fmt.Println()
		}
		for _, p := range asked(argv) {
			fmt.Printf("%s=%s\n", p, map[string]string{
				"Id": u, "LoadState": "loaded", "ActiveState": "active", "SubState": "running", "UnitFileState": "enabled", "Result": "success", "NRestarts": "0",
				"Unit": strings.TrimSuffix(u, ".timer") + ".service", "LastTriggerUSec": fmt.Sprintf("@%d", time.Now().Unix()-60),
				"ConditionResult": "yes", "AssertResult": "yes", "ConditionTimestamp": "@1", "InactiveExitTimestamp": "@1",
			}[p])
		}
	}
}

const testHead = `schema: unheaded.monitoring.expectations/v1
defaults:
  heartbeat_max_silence: 10m
  timer_factor: 2
  daily_max_silence: 26h
  ready_max_silence: 5m
  gap_max_age: 30d
  review_after: 90d
  host_up_limit: 14d
  ceilings: {scrape: 1d, series: 1d, unit: 1d, container: 1d, artifact: 30d, ready: 1d, page: 1d, log-source: 14d, volume: 1d, job: 14d, heartbeat: 1d, delivery: 3d, stated: 7d}
  volume: {below: 0.10, of: median, over: 7d, min_days: 4}
hosts:
  west: {warden: planned}
  east: {warden: planned}
  pihole: {warden: none, watched_by: west}
include:
  log_sources: sources.yaml
expectations:
`

// testSources has one source of each fate: one a rule judges, one that ships
// through the relay and is the warden's, one known gap.
const testSources = `schema: unheaded.logging.sources/v1
sources:
  - {id: west/app, host: west, kind: journal-unit, match: app.service, retention: operational, max_silence: 6h, canary: logger, owner: architect, status: shipped}
  - {id: pihole/dns, host: pihole, kind: syslog-device, match: 192.0.2.9 dns, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: shipped}
  - {id: pihole/web, host: pihole, kind: syslog-device, match: 192.0.2.9 web, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: gap, since: "2026-11-03"}
`

// row builds one valid row of west.
func row(kind, name, rest string) string {
	r := "  - signal: west/" + kind + "/" + name + "\n    host: west\n    kind: " + kind + `
    absence: the thing this stands for does not work any more
    owner: stevie
    runbook: wiki/Page.md#unit
`
	if (strings.Contains(rest, "status: \"planned") || strings.Contains(rest, "status: \"waived")) && !strings.Contains(rest, "since:") {
		rest += "\nsince: \"2026-12-01\""
	}
	for _, l := range strings.Split(rest, "\n") {
		if l != "" {
			r += "    " + l + "\n"
		}
	}
	return r
}

func unitRow(name, boot string) string {
	return row("unit", name, "match: "+name+".service\nboot: "+boot)
}

// fakeUnit is one unit as the fake systemd shows it.
type fakeUnit struct {
	load, active, sub, file, result string
	unit                            string
	trigger                         int64
	restarts                        int
	// cond and assert are ConditionResult and AssertResult ("" reads as yes);
	// condAt is when a start was last tried, left when the unit last left
	// inactive.
	cond, assert string
	condAt, left int64
	// What pulls the unit in.
	wantedBy, requiredBy, triggeredBy string
	// id is the name systemd answers with, when it is not the one asked.
	id string
}

var (
	running  = fakeUnit{load: "loaded", active: "active", sub: "running", file: "enabled", result: "success"}
	stopped  = fakeUnit{load: "loaded", active: "inactive", sub: "dead", file: "disabled", result: "success"}
	crashed  = fakeUnit{load: "loaded", active: "failed", sub: "failed", file: "enabled", result: "exit-code"}
	notFound = fakeUnit{load: "not-found", active: "inactive", sub: "dead", result: "success"}
)

// host is a host made of a temporary directory, a fake systemd and a clock.
type host struct {
	t      *testing.T
	dir    string
	w      *warden
	logs   *bytes.Buffer
	now    time.Time
	boot   string
	booted int64
	units  map[string]fakeUnit
	calls  [][]string
	// slow: systemctl does not answer in time. down: it cannot be run.
	slow, down bool
	// garbled replaces the answer of every call.
	garbled string
	// relay is where this host's syslog relay would listen: nothing does,
	// unless a test puts a site there. Never the real relay of the machine
	// the tests run on.
	relay string
	// system is what systemd says of the whole host (beat_test.go).
	system *string
}

const t0 = int64(1_798_000_000)

func newHost(t *testing.T) *host {
	t.Helper()
	h := &host{t: t, dir: t.TempDir(), logs: &bytes.Buffer{}, now: time.Unix(t0, 0), boot: "11111111-2222-3333-4444-555555555555", units: map[string]fakeUnit{}}
	h.booted = t0 - 10*3600
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.relay = "http://" + ln.Addr().String() + "/metrics"
	_ = ln.Close()
	for _, d := range []string{"textfile", "state", "files", "cgroup"} {
		if err := os.MkdirAll(filepath.Join(h.dir, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h *host) path(rel string) string { return filepath.Join(h.dir, filepath.FromSlash(rel)) }

// write puts a file on the host, written "age" ago by the host's clock.
func (h *host) write(rel, text string, age time.Duration) {
	h.t.Helper()
	p := h.path(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
	at := h.now.Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		h.t.Fatal(err)
	}
}

// args are the settings every test host starts from.
func (h *host) args(more ...string) []string {
	me := strconv.Itoa(os.Getuid())
	return append([]string{
		"--registry", h.path("registry.yaml"), "--log-sources", h.path("sources.yaml"), "--host", "west",
		"--textfile-dir", h.path("textfile"), "--state-dir", h.path("state"), "--file-roots", h.path("files"),
		"--lxd-cgroup-root", h.path("cgroup"), "--listen", "127.0.0.1:0", "--ca", "", "--relay-metrics", h.relay,
		// The files the test writes are the test's own account's.
		"--host-state-uid", me, "--user-units-uid", me, "--modules-uid", me,
	}, more...)
}

// config reads the settings as `warden run` would.
func (h *host) config(more ...string) config {
	h.t.Helper()
	var errout bytes.Buffer
	cfg, code, exit := parseRun(h.args(more...), io.Discard, &errout)
	if exit {
		h.t.Fatalf("settings refused (exit %d): %s", code, errout.String())
	}
	return cfg
}

// try loads the registry and builds the plan, as the start of the warden does.
func (h *host) try(rows string, more ...string) error {
	h.t.Helper()
	h.write("registry.yaml", testHead+rows, 0)
	if _, err := os.Stat(h.path("sources.yaml")); err != nil {
		h.write("sources.yaml", testSources, 0)
	}
	cfg := h.config(more...)
	f, err := expectations.Load(cfg.registry, expectations.Options{LogSources: cfg.logSources})
	if err != nil {
		h.t.Fatalf("the test's registry does not load: %v", err)
	}
	plan, err := buildPlan(f, cfg)
	if err != nil {
		return err
	}
	fetcher, err := newFetcher(cfg)
	if err != nil {
		return err
	}
	h.w = &warden{
		cfg: cfg, file: f, plan: plan, log: zerolog.New(h.logs),
		systemctl: h.systemctl, get: fetcher.get,
		now:      func() time.Time { return h.now },
		bootInfo: func() (string, int64, error) { return h.boot, h.booted, nil },
		stat:     statIn, readText: readCapped,
		records: map[string]*record{},
	}
	return nil
}

// start is try for a registry the warden must take.
func (h *host) start(rows string, more ...string) {
	h.t.Helper()
	if err := h.try(rows, more...); err != nil {
		h.t.Fatalf("the warden refuses to start: %v", err)
	}
}

// systemctl is the fake. It answers the properties it is asked for, from
// h.units; a unit it does not know is not-found, as systemd says. That the
// argv is one of the warden's fixed ones is TestSystemctlArgvIsExact's to hold;
// here only its shape is: show, no pager, one property list, the names after --.
func (h *host) systemctl(_ context.Context, argv []string) ([]byte, error) {
	h.calls = append(h.calls, slices.Clone(argv))
	i := slices.Index(argv, "--")
	var props []string
	for _, a := range argv[:max(i, 0)] {
		if p, ok := strings.CutPrefix(a, "--property="); ok {
			props = strings.Split(p, ",")
		}
	}
	if i < 2 || argv[0] != "show" || argv[1] != "--no-pager" || len(props) == 0 {
		h.t.Errorf("systemctl was run with an argv of another shape: %q", argv)
		return nil, os.ErrInvalid
	}
	switch {
	case h.slow:
		return nil, context.DeadlineExceeded
	case h.down:
		return nil, os.ErrNotExist
	case h.garbled != "":
		return []byte(h.garbled), nil
	}
	stamp := func(at int64) string {
		if at <= 0 {
			return ""
		}
		return fmt.Sprintf("@%d", at)
	}
	yes := func(v string) string {
		if v == "" {
			return "yes"
		}
		return v
	}
	var b strings.Builder
	for n, name := range argv[i+1:] {
		u, ok := h.units[name]
		if !ok {
			u = notFound
			u.cond, u.assert = "no", "no" // as systemd says of a unit it never tried
		}
		if u.id == "" {
			u.id = name
		}
		if n > 0 {
			b.WriteString("\n")
		}
		for _, p := range props {
			v, known := map[string]string{
				"Id": u.id, "LoadState": u.load, "ActiveState": u.active, "SubState": u.sub, "UnitFileState": u.file, "Result": u.result,
				"NRestarts": fmt.Sprint(u.restarts), "Unit": u.unit, "LastTriggerUSec": stamp(u.trigger),
				"ConditionResult": yes(u.cond), "AssertResult": yes(u.assert), "ConditionTimestamp": stamp(u.condAt), "InactiveExitTimestamp": stamp(u.left),
				"WantedBy": u.wantedBy, "RequiredBy": u.requiredBy, "TriggeredBy": u.triggeredBy, "BoundBy": "", "UpheldBy": "",
			}[p]
			if !known {
				h.t.Errorf("the fake systemd was asked for %s, which it does not know", p)
			}
			fmt.Fprintf(&b, "%s=%s\n", p, v)
		}
	}
	return []byte(b.String()), nil
}

// cycle runs one and returns the rows by signal.
func (h *host) cycle() map[string]outcome {
	h.t.Helper()
	out := map[string]outcome{}
	for _, o := range h.w.cycle(context.Background()).Rows {
		out[o.Signal] = o
	}
	return out
}

// tick moves the clock.
func (h *host) tick(d time.Duration) { h.now = h.now.Add(d) }

// want holds one row of a cycle to a state, and its reason to some words.
func (h *host) want(rows map[string]outcome, signal, state string, words ...string) {
	h.t.Helper()
	o, ok := rows[signal]
	if !ok {
		h.t.Errorf("%s: no such row in the cycle", signal)
		return
	}
	if o.State != state {
		h.t.Errorf("%s: %s (%s), want %s", signal, o.State, o.Reason, state)
	}
	for _, w := range words {
		if !strings.Contains(o.Reason, w) {
			h.t.Errorf("%s: reason %q does not say %q", signal, o.Reason, w)
		}
	}
}

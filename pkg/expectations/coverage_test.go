// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// smallTree is a repository in which everything has its row. It is written to
// a temporary directory and not kept under testdata/, where the gates that
// read unit files, workflows and Go servers would take it for the real thing.
var smallTree = map[string]string{
	"deploy/systemd/poller.service":          "[Service]\nType=simple\n",
	"deploy/systemd/byhand.service":          "[Service]\nType=simple\nExecStart=/usr/local/bin/unheaded-web --socket x\n",
	"deploy/systemd/app.service":             "[Service]\nType=simple\n",
	"deploy/systemd/netns@.service":          "[Service]\nType=oneshot\nRemainAfterExit=yes\n",
	"deploy/systemd/well-backup.service":     "[Service]\nType=oneshot\n",
	"deploy/systemd/well-backup.timer":       "[Timer]\nOnCalendar=*-*-* 03:30:00\n",
	"deploy/systemd/README.md":               "not a unit",
	"deploy/systemd/user/evidence.service":   "[Service]\nType=oneshot\n",
	"deploy/systemd/user/evidence.timer":     "[Timer]\nOnUnitActiveSec=2h\n",
	"systemd/shutdown.service":               "[Service]\nType=oneshot\nRemainAfterExit=yes\n",
	"docker/compose.over.yml":                "services:\n  web: {environment: {A: b}}\n  edge: {container_name: u-edge}\n",
	"docker-compose.yml":                     "services:\n  web: {container_name: u-web}\n",
	"monitoring/docker-compose.yml":          "name: mon\nservices:\n  init: {image: x}\n",
	"monitoring/prometheus/prometheus.yml":   "scrape_configs:\n  - job_name: node\n    static_configs: [{targets: ['a:1', 'b:1']}]\n",
	"config/victoria/scrape.yml":             "scrape_configs:\n  - job_name: node\n    static_configs: [{targets: ['c:1']}]\n  - job_name: web\n    static_configs: [{targets: ['w:1']}]\n",
	"modules/zhen/module.yaml":               "name: zhen\n",
	"modules/zhen/units/zed.service":         "[Service]\nType=simple\n",
	"modules/zhen/prometheus/scrape/z.yml":   "scrape_configs:\n  - job_name: zed\n    static_configs: [{targets: ['z:1']}]\n",
	".github/workflows/nightly.yml":          "on:\n  schedule:\n    - cron: '0 6 * * *'\njobs: {}\n",
	".github/workflows/push.yml":             "on: [push]\njobs: {}\n",
	"scripts/gen-list.sh":                    "#!/bin/sh\n",
	"scripts/check-list.sh":                  "#!/bin/sh\n",
	"docs/list.md":                           "list\n",
	"cmd/web/main.go":                        "package main\n\nvar s = http.Server{}\n",
	"cmd/web/static/index.html":              "<p>page</p>",
	"cmd/web/testdata/x/main.go":             "package x // http.Server{ <html>\n",
	"cmd/tool/main.go":                       "package main\n",
	"cmd/tool/main_test.go":                  "package main // http.Server{ <!doctype html>\n",
	"services/bus/bus.go":                    "package bus\n\nfunc f() { http.ListenAndServe(a, b) }\n",
	"configs/zhen-schedules.yaml":            "jobs:\n  - {name: sweep, runbook: a/b, every: weekly@sun@03:00}\n",
	"wiki/Page.md":                           "# Page\n\n## Unit\n",
	"config/logging/sources.yaml":            goodSources,
	"config/monitoring/expectations.yaml":    "",
	"scripts/lib/not-a-generator/gen-x/a.sh": "",
}

var eastPoller = strings.ReplaceAll(row("unit", "poller", "match: poller.service\nboot: enabled"), "west", "east")

const anyJob = "match: \"*\"\nseries: x_last_success_timestamp_seconds\nrefused: x_refused\nurl: http://127.0.0.1:1/metrics\nmax_silence: 14d"

var anySource = row("log-source", "any", "match: \"*\"\nmax_silence: 30m")

func smallRegistry() string {
	head := strings.Replace(goodHead, "log_sources: sources.yaml", "log_sources: config/logging/sources.yaml", 1)
	head = strings.Replace(head, "expectations:\n", "on_hosts:\n  unit/poller: [west, east]\n  unit/netns-1: [west]\nexpectations:\n", 1)
	return head + unitRow +
		row("unit", "poller", "match: poller.service\nboot: enabled") +
		eastPoller +
		row("unit", "shutdown", "match: shutdown.service\nboot: enabled") +
		row("unit", "zed", "match: zed.service\nboot: enabled\nmodule: zhen") +
		row("container", "edge", "match: u-edge\nstatus: \"waived: another edge runs\"") +
		row("job", "any", anyJob) +
		manualRow + anySource +
		row("unit", "netns-1", "match: netns@1.service\nboot: manual") +
		row("timer", "well-backup", "match: well-backup.timer\ncadence: 1d") +
		row("file", "well-latest", "match: /b/LATEST\ncadence: 1d\nproduced_by: well-backup.service") +
		row("timer", "evidence", "match: evidence.timer\nscope: user\ncadence: 2h") +
		row("container", "web", "match: u-web\nboot: enabled") +
		row("container", "init", "match: mon-init-1\nstatus: \"waived: exits 0 by design\"") +
		row("scrape", "node-a", "match: node\ninstance: 'a:1'") +
		row("scrape", "node-b", "match: node\ninstance: 'b:1'") +
		row("scrape", "web", "match: web") +
		row("scrape", "zed", "match: zed\nmodule: zhen") +
		row("workflow", "nightly", "match: nightly.yml\ncadence: 1d") +
		row("artifact", "list", "match: docs/list.md\ngenerator: scripts/gen-list.sh\ninputs: [cmd/tool]\nmax_silence: 7d\ncompare: scripts/gen-list.sh --check") +
		row("page", "web", "match: cmd/web\nurl: https://127.0.0.1:20000/") +
		row("ready", "web", "match: cmd/web\nurl: https://127.0.0.1:20000/ready\njob: web\nservice: web") +
		row("ready", "bus", "match: services/bus\nstatus: \"waived: no host runs it\"") +
		row("job", "sweep", "match: sweep\ncadence: 7d\nseries: x_last_success_timestamp_seconds") +
		row("heartbeat", "west", "match: beat_seconds") +
		strings.ReplaceAll(row("heartbeat", "east", "match: beat_seconds"), "west", "east")
}

// smallRepo writes the tree, changed by edit, and runs the gate over it.
func smallRepo(t *testing.T, edit func(files map[string]string)) string {
	t.Helper()
	noOverrides(t)
	files := map[string]string{}
	for k, v := range smallTree {
		files[k] = v
	}
	files["config/monitoring/expectations.yaml"] = smallRegistry()
	if edit != nil {
		edit(files)
	}
	root := t.TempDir()
	for name, text := range files {
		write(t, root, name, text)
	}
	return root
}

var overrides = []string{
	"EXPECTATIONS_FILE", "EXPECTATIONS_UNITS_DIR", "EXPECTATIONS_COMPOSE", "EXPECTATIONS_SCRAPE",
	"EXPECTATIONS_WORKFLOWS", "EXPECTATIONS_SCRIPTS", "EXPECTATIONS_CMD", "EXPECTATIONS_SCHEDULES",
}

// noOverrides keeps a provocation of the gate away from the small tree.
func noOverrides(t *testing.T) {
	t.Helper()
	for _, e := range overrides {
		t.Setenv(e, "")
	}
}

func TestOverrides(t *testing.T) {
	noOverrides(t)
	fields := func(tr Tree) [][]string {
		return [][]string{{tr.Registry}, tr.UnitsDirs, tr.Compose, tr.Scrape, {tr.Workflows}, {tr.Scripts}, tr.Programs, tr.Schedules}
	}
	plain := fields(TreeFromEnv("/r"))
	for i, e := range overrides {
		t.Setenv(e, "/x/a")
		for j, got := range fields(TreeFromEnv("/r")) {
			want := plain[j]
			if i == j {
				want = []string{"/x/a"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: field %d is %v, want %v", e, j, got, want)
			}
		}
		t.Setenv(e, "")
	}
	t.Setenv("EXPECTATIONS_COMPOSE", "/x/a:/x/b")
	if got := TreeFromEnv("/r").Compose; !slices.Equal(got, []string{"/x/a", "/x/b"}) {
		t.Errorf("a list of two: %v", got)
	}
}

func coverageOf(t *testing.T, root string) error {
	t.Helper()
	tree := TreeFromEnv(root)
	f, err := Load(tree.Registry, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	return errors.Join(Coverage(tree, f)...)
}

func TestSmallTreeIsCovered(t *testing.T) {
	if err := coverageOf(t, smallRepo(t, nil)); err != nil {
		t.Errorf("a covered tree is refused:\n%v", err)
	}
}

const reg = "config/monitoring/expectations.yaml"

// Each thing with no row fails and is named, alone.
func TestMissingRowIsNamed(t *testing.T) {
	put := func(name, text string) func(map[string]string) {
		return func(f map[string]string) { f[name] = text }
	}
	drop := func(old, new string) func(map[string]string) {
		return func(f map[string]string) {
			if !strings.Contains(f[reg], old) {
				panic("fixture has no " + old)
			}
			f[reg] = strings.Replace(f[reg], old, new, 1)
		}
	}
	for name, c := range map[string]struct {
		edit func(map[string]string)
		want string
	}{
		"long-running unit":       {put("deploy/systemd/probe.service", "[Service]\nType=simple\n"), "probe.service has no unit row"},
		"oneshot with no timer":   {put("deploy/systemd/probe.service", "[Service]\nType=oneshot\n"), "probe.service has no unit row"},
		"path unit":               {put("deploy/systemd/probe.path", "[Path]\n"), "probe.path has no unit row"},
		"socket":                  {put("deploy/systemd/probe.socket", "[Socket]\n"), "probe.socket has no unit row"},
		"slice":                   {put("deploy/systemd/probe.slice", "[Slice]\n"), "probe.slice has no unit row"},
		"mount":                   {put("deploy/systemd/probe.mount", "[Mount]\n"), "probe.mount has no unit row"},
		"unit in systemd/":        {put("systemd/probe.service", "[Service]\n"), "probe.service has no unit row"},
		"unit of a module":        {put("modules/other/deep/er/probe.service", "[Service]\n"), "probe.service has no unit row"},
		"compose under docker/":   {put("docker/a/docker-compose.probe.yml", "services:\n  p: {container_name: u-probe}\n"), "u-probe has no container row"},
		"same name, own project":  {put("monitoring/docker-compose.yml", "name: mon\nservices:\n  init: {image: x}\n  web: {image: x}\n"), "mon-web-1 has no container row"},
		"compose under deploy/":   {put("deploy/a/docker-compose.yml", "name: a\nservices:\n  p: {}\n"), "a-p-1 has no container row"},
		"gen script, deeper":      {put("scripts/lib/gen-probe.sh", ""), "scripts/lib/gen-probe.sh writes something"},
		"page template":           {put("cmd/tool/ui/page.tmpl", ""), "cmd/tool serves pages"},
		"bare listener":           {put("cmd/tool/serve.go", "package main\n\nvar l, _ = net.Listen(a, b)\n"), "cmd/tool serves something and has no ready row"},
		"textfile":                {put("deploy/systemd/app.service", "[Service]\nType=simple\nReadWritePaths=/var/lib/x/textfile\n"), "app.service makes something"},
		"any job":                 {drop(row("job", "any", anyJob), ""), "no job row with match"},
		"a host's whole log":      {drop(anySource, ""), "west ships logs and has no log-source row with match"},
		"a volume is no backup":   {drop(row("file", "well-latest", "match: /b/LATEST\ncadence: 1d\nproduced_by: well-backup.service"), row("volume", "size", "match: s_bytes\nform: gauge\nmin_volume: 5\nmax_silence: 1h\nproduced_by: well-backup.service")), "well-backup.service makes something"},
		"one host of a pair":      {drop(eastPoller, ""), "east/unit/poller is in on_hosts and has no row"},
		"a pair not listed":       {drop("  unit/poller: [west, east]\n", ""), "unit/poller has rows on east, west"},
		"a third host not listed": {drop("  unit/poller: [west, east]\n", "  unit/poller: [west]\n"), "unit/poller has rows on east, west"},
		"an instance not listed":  {drop("  unit/netns-1: [west]\n", ""), "unit/netns-1 has rows on west"},
		"another list of sources": {func(f map[string]string) {
			f["sources.yaml"] = goodSources
			drop("log_sources: config/logging/sources.yaml", "log_sources: sources.yaml")(f)
		}, "include.log_sources"},
		"user service":             {put("deploy/systemd/user/probe.service", "[Service]\n"), "user unit probe.service has no unit row"},
		"system timer":             {put("deploy/systemd/probe.timer", "[Timer]\n"), "system timer probe.timer has no timer row"},
		"user timer":               {put("deploy/systemd/user/probe.timer", "[Timer]\n"), "user timer probe.timer has no timer row"},
		"user timer, system's row": {put("deploy/systemd/user/well-backup.timer", "[Timer]\n"), "user timer well-backup.timer has no timer row"},
		"compose service":          {put("docker-compose.yml", "services:\n  web: {container_name: u-web}\n  p: {container_name: u-probe}\n"), "u-probe has no container row"},
		"monitoring service":       {put("monitoring/docker-compose.yml", "name: mon\nservices:\n  init: {}\n  probe: {}\n"), "mon-probe-1 has no container row"},
		"prometheus job":           {put("monitoring/prometheus/prometheus.yml", "scrape_configs:\n  - job_name: node\n    static_configs: [{targets: ['a:1', 'b:1']}]\n  - job_name: probe\n"), "scrape job probe has no scrape row"},
		"victoria job":             {put("config/victoria/scrape.yml", "scrape_configs:\n  - job_name: web\n  - job_name: probe\n"), "scrape job probe has no scrape row"},
		"module's job":             {put("modules/zhen/prometheus/scrape/probe.yml", "scrape_configs:\n  - job_name: probe\n"), "scrape job probe has no scrape row"},
		"second target":            {put("monitoring/prometheus/prometheus.yml", "scrape_configs:\n  - job_name: node\n    static_configs: [{targets: ['a:1', 'b:1']}, {targets: ['probe:1']}]\n"), `instance: "probe:1"`},
		"scheduled workflow":       {put(".github/workflows/probe.yaml", "on:\n  schedule: [{cron: '1 1 * * *'}]\n"), "scheduled workflow probe.yaml has no workflow row"},
		"gen script":               {put("scripts/gen-probe.py", ""), "scripts/gen-probe.py writes something"},
		"generate script":          {put("scripts/generate-probe.sh", ""), "scripts/generate-probe.sh writes something"},
		"embedded page":            {put("cmd/tool/ui/index.html", ""), "cmd/tool serves pages"},
		"page written in Go":       {put("cmd/tool/page.go", "package main\n\nconst p = `<!DOCTYPE html>`\n"), "cmd/tool serves pages"},
		"listener":                 {put("cmd/tool/serve.go", "package main\n\nvar s = &http.Server{}\n"), "cmd/tool serves something and has no ready row"},
		"server from elsewhere":    {put("cmd/tool/serve.go", "package main\n\nfunc f() { _ = srv.ListenAndServeTLS(a, b) }\n"), "cmd/tool serves something and has no ready row"},
		"nested listener":          {put("cmd/tool/internal/a/serve.go", "package a\n\nfunc f() { _ = http.Serve(l, h) }\n"), "cmd/tool serves something and has no ready row"},
		"scheduler job":            {put("configs/zhen-schedules.yaml", "jobs:\n  - {name: sweep, every: weekly@sun@03:00}\n  - {name: probe, every: 6h}\n"), "scheduler job probe has no job row"},
		"backup leaves nothing":    {drop("produced_by: well-backup.service", "produced_by: app.service\n    cadence_from: the application's own clock"), "produced_by: well-backup.service"},
		"heartbeat":                {drop(strings.ReplaceAll(row("heartbeat", "east", "match: beat_seconds"), "west", "east"), ""), "host east has no heartbeat row"},
	} {
		t.Run(name, func(t *testing.T) {
			err := coverageOf(t, smallRepo(t, c.edit))
			if err == nil {
				t.Fatal("passed")
			}
			if !strings.Contains(said(err), c.want) || strings.Contains(err.Error(), "\n") {
				t.Errorf("want one finding that says %q, got:\n%v", c.want, err)
			}
		})
	}
	for _, kind := range []string{"backup", "drill", "offsite", "mirror", "snapshot"} {
		err := coverageOf(t, smallRepo(t, func(f map[string]string) {
			f["deploy/systemd/x-"+kind+".service"] = "[Service]\nType=oneshot\n"
			f["deploy/systemd/x-"+kind+".timer"] = "[Timer]\n"
			f[reg] += row("timer", "x", "match: x-"+kind+".timer\ncadence: 1d")
		}))
		if err == nil || !strings.Contains(err.Error(), "x-"+kind+".service makes something") {
			t.Errorf("a %s unit with a timer row alone passed: %v", kind, err)
		}
	}
}

// A row that names nothing in the tree, or contradicts it, fails.
func TestStaleRowIsNamed(t *testing.T) {
	for name, c := range map[string]struct{ row, want string }{
		"unit":                   {row("unit", "x", "match: gone.service\nboot: enabled"), "stale: no system unit file gone.service"},
		"unit, wrong side":       {row("unit", "x", "match: app.service\nscope: user\nboot: enabled"), "stale: no user unit file app.service"},
		"waived unit":            {row("unit", "x", "match: gone.service\nstatus: \"waived: not wanted any more\""), "stale"},
		"timer":                  {row("timer", "x", "match: gone.timer\ncadence: 1d"), "stale: no system unit file gone.timer"},
		"container":              {row("container", "x", "match: gone\nboot: enabled"), "stale: no compose service"},
		"scrape":                 {row("scrape", "x", "match: gone"), "stale: no scrape job gone"},
		"scrape target":          {row("scrape", "x", "match: node\ninstance: 'gone:1'"), "no target"},
		"scrape, which":          {row("scrape", "x", "match: node"), "has 2 targets"},
		"workflow":               {row("workflow", "x", "match: push.yml\ncadence: 1d"), "stale: no scheduled workflow push.yml"},
		"job":                    {row("job", "x", "match: gone\ncadence: 1d\nseries: s"), "stale: no scheduler job gone"},
		"page":                   {row("page", "x", "match: cmd/gone\nurl: http://127.0.0.1:1/"), "stale: no program cmd/gone"},
		"ready":                  {row("ready", "x", "match: cmd/gone\nurl: http://127.0.0.1:1/ready"), "stale: no program cmd/gone"},
		"ready's job":            {row("ready", "x", "match: cmd/web\njob: gone\nservice: web"), "stale: no scrape job gone"},
		"artifact":               {row("artifact", "x", "match: docs/gone.md\ninputs: [cmd]\nmax_silence: 7d\nage_only: it is kept by hand"), "stale: no docs/gone.md"},
		"artifact's input":       {row("artifact", "x", "match: docs/list.md\ninputs: [gone]\nmax_silence: 7d\nage_only: it is kept by hand"), "stale: no gone"},
		"mirror":                 {row("artifact", "x", "match: docs/list.md\nmirrors: docs/gone.md\nmax_silence: 7d"), "stale: no docs/gone.md"},
		"generator":              {row("artifact", "x", "match: docs/list.md\ngenerator: scripts/gone.sh\ninputs: [cmd]\nmax_silence: 7d\nage_only: it is kept by hand"), "stale: no generator"},
		"compare":                {row("artifact", "x", "match: docs/list.md\ninputs: [cmd]\nmax_silence: 7d\ncompare: scripts/gone.sh --check"), "stale: no scripts/gone.sh to compare it with"},
		"producer":               {row("series", "x", "match: s\nform: present\nmax_silence: 1h\nproduced_by: gone.service"), "stale: produced_by gone.service"},
		"stated, by a container": {row("series", "x", "match: s\nform: timestamp\ncadence: 40d\nmax_silence: 400d\nproduced_by: u-web"), "held against nothing in the tree"},
		"stated, planned":        {row("series", "x", "match: s\nform: timestamp\ncadence: 1d\nproduced_by: u-web\nstatus: \"planned: some day, truly\""), "held against nothing in the tree"},
		"stated for no need":     {row("file", "x", "match: /b/x\ncadence: 1d\ncadence_from: the timer's own\nproduced_by: well-backup.service"), "cadence_from says"},
		"any host":               {row("series", "x", "match: 's{instance=~\".+\"}'\nform: present\nmax_silence: 1h\nproduced_by: poller.service"), "poller.service runs on east, west"},
		"planned from tomorrow":  {row("unit", "x", "match: app.service\nstatus: \"planned: installed some day\"\nsince: \"2999-01-01\""), "has not come yet"},
		"a hand on nothing":      {row("unit", "ghost", "match: ghost.service\nboot: manual\noutside: made by hand on the host") + row("page", "x", "match: cmd/web\nurl: https://127.0.0.1:1/\nbehind: west/unit/ghost"), "has no unit file in the tree"},
		"another's hand":         {row("ready", "x", "match: cmd/tool\nurl: https://127.0.0.1:1/ready\ndepends_on: west/unit/byhand"), "does not start cmd/tool"},
		"hand_why for no need":   {row("page", "x", "match: cmd/web\nurl: https://127.0.0.1:1/\nbehind: west/unit/byhand\nhand_why: it is the same program"), "hand_why says"},
		"producer's timer":       {row("file", "x", "match: /b/x\ncadence: 7d\nproduced_by: well-backup.service"), "well-backup.timer fires every 24h"},
		"of which host":          {row("series", "x", "match: s\nform: present\nmax_silence: 1h\nproduced_by: poller.service"), "poller.service runs on east, west"},
		"workflow's cron":        {row("workflow", "x", "match: nightly.yml\ncadence: 30d"), "runs every 24h"},
		"module":                 {row("unit", "x", "match: app.service\nboot: enabled\nmodule: gone"), "stale: no module gone"},
		"needless outside":       {row("unit", "x", "match: app.service\nboot: enabled\noutside: the distribution's own"), "is in the tree"},
		"oneshot as owed":        {row("unit", "x", "match: well-backup.service\nboot: enabled"), "ends after each run"},
		"ready's target":         {row("ready", "x", "match: cmd/web\njob: node\nservice: web\ninstance: 'gone:1'"), "has no target"},
		"outside, in compose":    {row("container", "x", "match: u-web\nboot: enabled\noutside: made by hand"), "is in a compose file"},
		"cadence":                {row("timer", "x", "match: well-backup.timer\ncadence: 30d"), "fires every 24h"},
		"job's cadence":          {row("job", "x", "match: sweep\ncadence: 30d\nseries: s"), "the job runs weekly@sun@03:00"},
	} {
		t.Run(name, func(t *testing.T) {
			err := coverageOf(t, smallRepo(t, func(f map[string]string) { f[reg] += c.row }))
			if err == nil {
				t.Fatal("passed")
			}
			if !strings.Contains(said(err), c.want) || strings.Contains(err.Error(), "\n") {
				t.Errorf("want one finding that says %q, got:\n%v", c.want, err)
			}
		})
	}
	if err := coverageOf(t, smallRepo(t, func(f map[string]string) {
		f[reg] += row("unit", "docker", "match: docker.service\nboot: enabled\noutside: Docker's own package")
	})); err != nil {
		t.Errorf("a unit of the distribution's, said to be so, is refused: %v", err)
	}
	// Of two schedules neither is the workflow's cadence.
	if err := coverageOf(t, smallRepo(t, func(f map[string]string) {
		f[".github/workflows/nightly.yml"] = "on:\n  schedule:\n    - cron: '0 6 * * 2'\n    - cron: '0 6 * * 4'\njobs: {}\n"
	})); err == nil || !strings.Contains(said(err), "held against nothing in the tree") {
		t.Errorf("a workflow with two schedules: %v, want its cadence held against nothing", err)
	}
}

// A target's container is one that can answer there: by a published port, on
// the host or inside, or by its service's name on their network. A mark for
// the wrong one would hide a program nobody stopped.
func TestATargetsContainerAnswersThere(t *testing.T) {
	const web = "match: web\nproduced_by: u-web"
	for name, c := range map[string]struct {
		compose, target string
		want            bool
	}{
		"no port, another name":   {"", "w:1", false},
		"by its name":             {"", "web:1", true},
		"published":               {", ports: ['127.0.0.1:1:1']", "w:1", true},
		"published elsewhere":     {", ports: ['127.0.0.1:11:12']", "w:1", false},
		"the host's port":         {", ports: ['1:8080']", "w:1", true},
		"an address is no port":   {", ports: ['1:8080:8081']", "w:1", false},
		"a default in the way":    {", ports: ['${BIND:-127.0.0.1}:7:1/tcp']", "w:1", true},
		"the long form":           {", ports: [{target: 1, published: 7}]", "w:1", true},
		"the long form, not this": {", ports: [{target: 2, published: 7}]", "w:1", false},
		"another one answers":     {", ports: ['2:2']}\n  api: {container_name: u-api, ports: ['1:1']", "w:1", false},
		"an IPv6 target":          {", ports: ['1:1']", "[fd00::1]:1", true},
	} {
		t.Run(name, func(t *testing.T) {
			err := coverageOf(t, smallRepo(t, func(f map[string]string) {
				f["docker-compose.yml"] = "services:\n  web: {container_name: u-web" + c.compose + "}\n"
				f["config/victoria/scrape.yml"] = strings.Replace(f["config/victoria/scrape.yml"], "w:1", c.target, 1)
				f[reg] = strings.Replace(f[reg], row("scrape", "web", "match: web"), row("scrape", "web", web), 1)
			}))
			if c.want && err != nil {
				t.Errorf("refused: %v", err)
			}
			if !c.want && (err == nil || !strings.Contains(said(err), "does not answer at "+c.target)) {
				t.Errorf("want it refused, got: %v", err)
			}
		})
	}
	// Of a job with several targets, only the row's own is asked.
	err := coverageOf(t, smallRepo(t, func(f map[string]string) {
		f["docker-compose.yml"] = "services:\n  web: {container_name: u-web, ports: ['1:1']}\n"
		f["monitoring/prometheus/prometheus.yml"] = strings.Replace(f["monitoring/prometheus/prometheus.yml"], "b:1", "b:2", 1)
		f[reg] = strings.Replace(f[reg], "'b:1'", "'b:2'", 1)
		f[reg] = strings.Replace(f[reg], "instance: 'a:1'", "instance: 'a:1'\n    produced_by: u-web", 1)
	}))
	if err != nil {
		t.Errorf("another target of the job is held against it: %v", err)
	}
}

// An enumerator that finds nothing is a finding, never a pass.
func TestNothingToReadIsNotAPass(t *testing.T) {
	root := smallRepo(t, nil)
	tree := TreeFromEnv(root)
	f, err := Load(tree.Registry, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	write(t, empty, "e.yml", "{}\n")
	for name, change := range map[string]func(*Tree){
		"units":     func(t *Tree) { t.UnitsDirs = []string{empty} },
		"compose":   func(t *Tree) { t.Compose = []string{filepath.Join(empty, "e.yml")} },
		"scrape":    func(t *Tree) { t.Scrape = []string{filepath.Join(empty, "e.yml")} },
		"workflows": func(t *Tree) { t.Workflows = filepath.Join(root, "docs") },
		"scripts":   func(t *Tree) { t.Scripts = empty },
		"programs":  func(t *Tree) { t.Programs = []string{empty} },
		"schedules": func(t *Tree) { t.Schedules = []string{filepath.Join(empty, "e.yml")} },
	} {
		tr := tree
		change(&tr)
		if err := errors.Join(Coverage(tr, f)...); err == nil || !strings.Contains(err.Error(), "vacuously") {
			t.Errorf("%s: nothing there, and: %v", name, err)
		}
	}
	tr := tree
	tr.Compose = []string{filepath.Join(empty, "gone.yml")}
	if err := errors.Join(Coverage(tr, f)...); err == nil || !strings.Contains(err.Error(), "compose:") {
		t.Errorf("a missing file passed: %v", err)
	}
}

func TestTimerPeriod(t *testing.T) {
	for cal, want := range map[string]time.Duration{
		"weekly": 7 * 24 * time.Hour, "daily": 24 * time.Hour, "*-*-* 04:15:00": 24 * time.Hour,
		"*-*-* 00:57": 24 * time.Hour, "*-*-* 07:40:00 UTC": 24 * time.Hour, "Sun *-*-* 05:00:00": 7 * 24 * time.Hour,
		"*-*-* 00/6:10:00": 6 * time.Hour, "*:0/30": 30 * time.Minute, "*:2/5": 5 * time.Minute, "Mon..Fri *-*-* 10:00": 0,
	} {
		if got := timerPeriod([]string{cal}, nil); got != want {
			t.Errorf("OnCalendar=%s: %v, want %v", cal, got, want)
		}
	}
	for act, want := range map[string]time.Duration{"30s": 30 * time.Second, "15min": 15 * time.Minute, "2h": 2 * time.Hour, "1week": 0} {
		if got := timerPeriod(nil, []string{act}); got != want {
			t.Errorf("OnUnitActiveSec=%s: %v, want %v", act, got, want)
		}
	}
	if got := timerPeriod([]string{"daily"}, []string{"2h"}); got != 0 {
		t.Errorf("two clocks read as one: %v", got)
	}
}

const repo = "../.."

// TestBuiltIsTrue holds the evaluator table to the tree both ways: what it
// calls built exists, and what exists is called built, so the phase that
// builds an evaluator has to say so and no row is covered by a promise.
func TestBuiltIsTrue(t *testing.T) {
	read := func(glob string) string {
		files, err := filepath.Glob(filepath.Join(repo, filepath.FromSlash(glob)))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no files (%v)", glob, err)
		}
		var b strings.Builder
		for _, p := range files {
			raw, err := readBounded(p)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(raw)
		}
		return b.String()
	}
	rules := read("monitoring/prometheus/rules/*.yml") + read("modules/*/prometheus/rules/*.yml") // a module's rows have their rules there
	warden := read("cmd/warden/*.go")
	mailer := read("cmd/alert-mailer/*.go")
	for _, k := range Kinds {
		for _, e := range EvaluatedBy(k) {
			var there bool
			name := regexp.QuoteMeta(e.Name)
			switch e.Where {
			case InStack:
				there = regexp.MustCompile(`(?m)alert: "?` + name + `"?\s*$`).MatchString(rules)
			case InWarden:
				there = regexp.MustCompile(`func ` + name + `\(`).MatchString(warden)
			case InMailer:
				there = strings.Contains(mailer, `"`+e.Name+`"`)
			case InCI:
				_, err := os.Stat(filepath.Join(repo, filepath.FromSlash(e.Name)))
				there = err == nil
			}
			if there != e.Built {
				t.Errorf("kind %s: %s in %s: Built is %v, and in the tree it is %v (pkg/expectations/evaluators.go)", k, e.Name, e.Where, e.Built, there)
			}
		}
	}
	if !slices.ContainsFunc(EvaluatedBy(KindHeartbeat), func(e Evaluator) bool { return e.Built }) {
		t.Error("HeartbeatMissing exists and nothing is built")
	}
}

// A file that is there and cannot be read is a finding: it may hold the thing
// nobody has a row for. A link out of the directory stands for one here; it
// is refused for root too.
func TestUnreadableFileIsNotAPass(t *testing.T) {
	for name, want := range map[string]string{
		"deploy/systemd/probe.service": "units:", "systemd/probe.service": "units:", "cmd/tool/probe.go": "programs:",
		".github/workflows/probe.yml": "workflows:",
	} {
		root := smallRepo(t, nil)
		if err := os.Symlink("/etc/hostname", filepath.Join(root, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
		if err := coverageOf(t, root); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: not readable, and: %v", name, err)
		}
	}
}

func TestCronPeriod(t *testing.T) {
	for cron, want := range map[string]time.Duration{
		"0 6 * * *": 24 * time.Hour, "41 4 * * 2": 7 * 24 * time.Hour, "0 6 1 * *": 0, "*/5 * * * *": 0, "0 6 * * 1-5": 0, "x": 0,
	} {
		if got := cronPeriod(cron); got != want {
			t.Errorf("%q: %v, want %v", cron, got, want)
		}
	}
}

// What a person starts may have a page and a ready row of its own program, or
// of another with the reason said; and a cadence the tree cannot show, a source.
func TestHandAndStatedCadence(t *testing.T) {
	if err := coverageOf(t, smallRepo(t, func(f map[string]string) {
		f[reg] += row("page", "x", "match: cmd/web\nurl: https://127.0.0.1:1/\nbehind: west/unit/byhand") +
			row("ready", "x", "match: cmd/tool\nurl: https://127.0.0.1:1/ready\ndepends_on: west/unit/byhand\nhand_why: its ready asks the web program behind it") +
			row("series", "x", "match: s\nform: timestamp\ncadence: 4h\nmax_silence: 6h\nproduced_by: u-web\ncadence_from: the program's own --every, 4h")
	})); err != nil {
		t.Error(err)
	}
}

// A day in a sources file has to have come too, and the relay that reads the
// file with a slow clock must not refuse to start: the gate says it.
func TestDayToCome(t *testing.T) {
	at := func(d time.Duration) string { return time.Now().UTC().Add(d).Format(time.DateOnly) }
	for name, c := range map[string]struct {
		day string
		ok  bool
	}{"today": {at(0), true}, "in three days": {at(72 * time.Hour), false}} {
		err := coverageOf(t, smallRepo(t, func(f map[string]string) {
			f["config/logging/sources.yaml"] = strings.Replace(goodSources, "2026-11-03", c.day, 1)
		}))
		if (err == nil) != c.ok || (err != nil && !strings.Contains(err.Error(), "has not come yet")) {
			t.Errorf("%s: %v", name, err)
		}
		err = coverageOf(t, smallRepo(t, func(f map[string]string) {
			f[reg] += row("series", "held", "match: s\nform: timestamp\ncadence: 4h\nproduced_by: u-web\ncadence_from: the program's own --every, 4h\nrule_held: its series is not on the host yet\nrule_held_since: \""+c.day+"\"")
		}))
		if (err == nil) != c.ok || (err != nil && !strings.Contains(err.Error(), "rule_held_since "+c.day+" has not come yet")) {
			t.Errorf("held, %s: %v", name, err)
		}
	}
}

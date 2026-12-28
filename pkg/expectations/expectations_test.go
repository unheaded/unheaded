// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const goodHead = `schema: unheaded.monitoring.expectations/v1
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
  lan: {warden: none, watched_by: west}
include:
  log_sources: sources.yaml
expectations:
`

const unitRow = `  - signal: west/unit/app
    host: west
    kind: unit
    match: app.service
    boot: enabled
    absence: the application is down and nobody can log in
    owner: stevie
    runbook: wiki/Page.md#unit
`

const manualRow = `  - signal: west/unit/byhand
    host: west
    kind: unit
    match: byhand.service
    boot: manual
    absence: the thing started by hand is not started
    owner: stevie
    runbook: wiki/Page.md#unit
`

const goodSources = `schema: unheaded.logging.sources/v1
sources:
  - {id: west/app, host: west, kind: journal-unit, match: app.service, retention: operational, max_silence: 6h, canary: logger, owner: architect, status: shipped}
  - {id: west/quiet, host: west, kind: journal-unit, match: quiet.service, retention: operational, max_silence: n/a, canary: logger, owner: architect, status: shipped, since: "2026-12-01"}
  - {id: pihole/dns, host: pihole, kind: syslog-device, match: 192.0.2.9 dns, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: gap, since: "2026-11-03"}
  - {id: "device:192.0.2.77", host: "device:192.0.2.77", kind: syslog-device, match: 192.0.2.77, retention: operational, max_silence: 1h, canary: logger, owner: architect, status: "blocked:D7", since: "2026-12-20"}
  - {id: west/no, host: west, kind: journal-unit, match: no.service, retention: operational, max_silence: n/a, canary: logger, owner: architect, status: "excluded:nothing to read there"}
`

// fixture writes a small repository and returns its root.
func fixture(t *testing.T, registry, sources string) string {
	t.Helper()
	root := t.TempDir()
	write(t, root, "expectations.yaml", registry)
	write(t, root, "sources.yaml", sources)
	write(t, root, "wiki/Page.md", "# Page\n\n## Unit\n\ntext\n")
	return root
}

func write(t *testing.T, root, name, text string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// tempPath is a test's own directory: it holds the name of the test, and with
// it, often, the very words the test looks for.
var tempPath = regexp.MustCompile(`\S*/Test\S*/\d+/\S*`)

// said is what an error says, without the paths of the test that got it.
func said(err error) string { return tempPath.ReplaceAllString(err.Error(), "") }

func loadText(t *testing.T, registry string) (*File, error) {
	t.Helper()
	root := fixture(t, registry, goodSources)
	return Load(filepath.Join(root, "expectations.yaml"), Options{Root: root})
}

func mustLoad(t *testing.T, registry string) *File {
	t.Helper()
	f, err := loadText(t, registry)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// row builds one valid row of a kind from the unit row's common fields; a
// planned or waived one gets a day unless rest gives its own.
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

func TestDefaultsFillAndARowsOwnValueWins(t *testing.T) {
	f := mustLoad(t, goodHead+unitRow+
		row("unit", "own", "match: own.service\nboot: manual\nmax_silence: 17m")+
		row("timer", "daily", "match: daily.timer\ncadence: 1d")+
		row("timer", "often", "match: often.timer\ncadence: 15m")+
		row("timer", "weekly", "match: weekly.timer\ncadence: 7d")+
		row("job", "nightly", "match: nightly\ncadence: 1d\nseries: x_last_success_timestamp_seconds")+
		row("heartbeat", "beat", "match: beat_seconds")+
		row("delivery", "mail", "match: mail_seconds")+
		row("volume", "lines", "match: lines_total\nform: counter\nproduced_by: v\nmin_volume: 5\nmax_silence: 2h")+
		row("volume", "own-rule", "match: own_lines_total\nform: counter\nproduced_by: v\nmin_volume: 5\nmax_silence: 2h\nvolume: {below: 0.5, of: median, over: 14d, min_days: 7}"))
	want := map[string]Window{
		"west/unit/app": "5m", "west/unit/own": "17m", "west/timer/daily": "26h", "west/timer/often": "30m",
		"west/timer/weekly": "14d", "west/job/nightly": "2d", "west/heartbeat/beat": "10m", "west/delivery/mail": "26h",
		"west/volume/lines": "2h", "west/log-source/app": "6h",
	}
	for s, w := range want {
		if r, ok := f.Row(s); !ok || r.MaxSilence != w {
			t.Errorf("%s: max_silence %q, want %q (found %v)", s, r.MaxSilence, w, ok)
		}
	}
	if r, _ := f.Row("west/unit/app"); r.Urgency != "none" || !r.Owed() || r.Scope != "system" {
		t.Errorf("unit defaults: %+v", r)
	}
	if r, _ := f.Row("west/volume/lines"); r.Volume.Below != 0.10 || r.Volume.MinDays != 4 {
		t.Errorf("volume default: %+v", r.Volume)
	}
	if r, _ := f.Row("west/volume/own-rule"); r.Volume.Below != 0.5 || r.Volume.MinDays != 7 {
		t.Errorf("a row's own baseline lost: %+v", r.Volume)
	}
}

func TestRefused(t *testing.T) {
	sub := func(old, new string) string {
		s := goodHead + unitRow
		if !strings.Contains(s, old) {
			t.Fatalf("fixture has no %q", old)
		}
		return strings.Replace(s, old, new, 1)
	}
	with := func(rows ...string) string { return goodHead + unitRow + strings.Join(rows, "") }
	ready := "match: cmd/app\nurl: https://127.0.0.1:20000/ready"
	page := "match: cmd/app\nurl: https://127.0.0.1:20000/"
	held := "match: s\nform: timestamp\ncadence: 1d\nproduced_by: x"
	for name, c := range map[string]struct{ text, want string }{
		"unknown field":           {sub("    owner: stevie", "    onwer: stevie"), "onwer"},
		"unknown default":         {sub("timer_factor: 2", "timer_factr: 2"), "timer_factr"},
		"schema":                  {sub("expectations/v1", "expectations/v2"), "schema"},
		"no rows":                 {goodHead, "vacuously"},
		"two documents":           {sub("expectations:\n", "expectations:\n") + "---\nschema: x\n", "more than one document"},
		"unknown kind":            {with(row("rumour", "a", "match: a")), "kind"},
		"timer, a bare template":  {with(row("timer", "t", "match: x@.timer\ncadence: 1d")), "is a template"},
		"account, not a file":     {with(row("unit", "b", "match: b.service\nboot: enabled\naccount: root")), "account means nothing for a unit row"},
		"account, a path":         {with(row("file", "f", "match: /a/b\ncadence: 1d\nproduced_by: x\naccount: ../root")), "is not an account's name or number"},
		"account, with a space":   {with(row("file", "f", "match: /a/b\ncadence: 1d\nproduced_by: x\naccount: \"a b\"")), "is not an account's name or number"},
		"duplicate":               {with(unitRow), "duplicate signal"},
		"other host":              {sub("signal: west/", "signal: east/"), "does not start with its own host"},
		"other kind":              {sub("signal: west/unit/", "signal: west/timer/"), "does not start with its own host"},
		"unknown host":            {strings.ReplaceAll(sub("host: west", "host: north"), "west/unit", "north/unit"), "not under hosts"},
		"address in a signal":     {sub("west/unit/app", "west/unit/10.0.0.1"), "no address"},
		"window without unit":     {with(row("unit", "b", "match: b.service\nboot: enabled\nmax_silence: 5")), "max_silence"},
		"window in seconds":       {with(row("unit", "b", "match: b.service\nboot: enabled\nmax_silence: 90s")), "max_silence"},
		"window zero":             {with(row("unit", "b", "match: b.service\nboot: enabled\nmax_silence: 0m")), "is zero"},
		"window endless":          {with(row("unit", "b", "match: b.service\nboot: enabled\nmax_silence: 999d")), "400d"},
		"default zero":            {sub("gap_max_age: 30d", "gap_max_age: 0d"), "defaults.gap_max_age"},
		"default left out":        {sub("  daily_max_silence: 26h\n", ""), "defaults.daily_max_silence"},
		"factor":                  {sub("timer_factor: 2", "timer_factor: 0"), "timer_factor"},
		"baseline":                {sub("below: 0.10", "below: 1.5"), "below"},
		"baseline days":           {sub("min_days: 4", "min_days: 9"), "min_days"},
		"window under cadence":    {with(row("timer", "b", "match: b.timer\ncadence: 1d\nmax_silence: 1h")), "shorter than its cadence"},
		"daily, a day at most":    {with(row("timer", "b", "match: b.timer\ncadence: 5m\nmax_silence: 25h")), "times its cadence"},
		"window of a year":        {with(row("timer", "b", "match: b.timer\ncadence: 1d\nmax_silence: 365d")), "times its cadence"},
		"timer without cadence":   {with(row("timer", "b", "match: b.timer\nmax_silence: 1h")), "needs its cadence"},
		"no window at all":        {with(row("series", "b", "match: b\nform: present\nproduced_by: x")), "max_silence is empty"},
		"short absence":           {sub("the application is down and nobody can log in", "it is down"), "absence"},
		"absence is the signal":   {sub("the application is down and nobody can log in", "west/unit/app"), "absence"},
		"absence of two lines":    {sub("the application is down and nobody can log in", `"the application is down\nand nobody can log in"`), "one line"},
		"a line separator":        {sub("the application is down and nobody can log in", `"the application is down\u2028--- and nobody can log in"`), "one line"},
		"a paragraph separator":   {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: 'b_total{a=\"x\u2029y\"} > 1'")), "over is longer than 600 bytes or not one line"},
		"a next line in a note":   {sub("    owner: stevie", "    owner: stevie\n    note: \"one\\u0085two\""), "note is longer than 600 bytes or not one line"},
		"a control in a match":    {with(row("series", "b", "match: \"b_total{a=\\\"x\\u009By\\\"}\"\nform: present\nproduced_by: x\nmax_silence: 5m")), "match is longer than 300 bytes or not one line"},
		"a control in a job":      {with(row("ready", "b", "match: cmd/app\njob: \"a\\u2028b\"\nservice: a")), "job is longer than 200 bytes or not one line"},
		"hours up, and a series":  {with(row("series", "b", "match: b_seconds\nform: timestamp\ncadence: 1d\nmax_silence: 3d\nclock: host-up\nproduced_by: x")), "hours its host was up"},
		"hours up, and a job":     {with(row("job", "b", "match: nightly\ncadence: 1d\nclock: host-up\nseries: x_last_success_timestamp_seconds")), "hours its host was up"},
		"no owner":                {sub("    owner: stevie\n", ""), "owner"},
		"waived without reason":   {with(row("unit", "b", "match: b.service\nstatus: waived")), "status"},
		"waived, reason empty":    {with(row("unit", "b", "match: b.service\nstatus: \"waived:  \"")), "needs a reason"},
		"planned without reason":  {with(row("unit", "b", "match: b.service\nstatus: \"planned:\"")), "needs a reason"},
		"status gap by hand":      {with(row("unit", "b", "match: b.service\nstatus: \"gap: I say so, truly\"")), "status"},
		"urgency page":            {with(row("unit", "b", "match: b.service\nboot: enabled\nurgency: page")), "Stevie's word"},
		"urgency other":           {with(row("unit", "b", "match: b.service\nboot: enabled\nurgency: loud")), "urgency"},
		"runbook file":            {sub("wiki/Page.md#unit", "wiki/Nowhere.md"), "names no file"},
		"runbook section":         {sub("wiki/Page.md#unit", "wiki/Page.md#nowhere"), "no section"},
		"runbook left out":        {sub("    runbook: wiki/Page.md#unit\n", ""), "names no file"},
		"runbook outside":         {sub("wiki/Page.md#unit", "../../etc/passwd"), "names no file"},
		"unit without boot":       {sub("    boot: enabled\n", ""), "boot"},
		"option as a unit":        {sub("match: app.service", "match: --all.service"), "match"},
		"field of another kind":   {sub("    boot: enabled\n", "    boot: enabled\n    min_volume: 3\n"), "min_volume means nothing"},
		"warden word":             {sub("west: {warden: planned}", "west: {warden: yes-please}"), "warden"},
		"nobody watches":          {sub("pihole: {warden: none, watched_by: west}", "pihole: {warden: none}"), "watched_by"},
		"log source by hand":      {with(row("log-source", "b", "match: b")), "one list, not two"},
		"no include":              {sub("  log_sources: sources.yaml", "  log_sources: \"\""), "include.log_sources is empty"},
		"include missing":         {sub("log_sources: sources.yaml", "log_sources: other.yaml"), "include.log_sources"},
		"page without url":        {with(row("page", "b", "match: cmd/app")), "nothing could ever evaluate it"},
		"ready without a way":     {with(row("ready", "b", "match: cmd/app")), "nothing could ever evaluate it"},
		"url by name":             {with(row("page", "b", "match: cmd/app\nurl: https://example.org:443/")), "IP address"},
		"url with a login":        {with(row("page", "b", "match: cmd/app\nurl: https://a:b@127.0.0.1:1/")), "only"},
		"500 as presence":         {with(row("page", "b", page+"\nexpect_status: [502]")), "expect_status"},
		"depends on nothing":      {with(row("page", "b", page+"\ndepends_on: west/unit/none")), "depends_on"},
		"depends on enabled":      {with(row("page", "b", page+"\ndepends_on: west/unit/app")), "depends_on"},
		"file, relative":          {with(row("file", "b", "match: a/b\ncadence: 1d\nproduced_by: x")), "clean absolute path"},
		"file, dotdot":            {with(row("file", "b", "match: /a/../b\ncadence: 1d\nproduced_by: x")), "clean absolute path"},
		"file, no producer":       {with(row("file", "b", "match: /a/b\ncadence: 1d")), "produced_by"},
		"series, form":            {with(row("series", "b", "match: b\nmax_silence: 1h\nproduced_by: x")), "form"},
		"series, over alone":      {with(row("series", "b", "match: b\nform: over\nproduced_by: x")), "over:"},
		"volume, no floor":        {with(row("volume", "b", "match: b\nform: gauge\nmax_silence: 1h\nproduced_by: x")), "min_volume"},
		"page excused":            {with(manualRow, row("page", "b", page+"\ndepends_on: west/unit/byhand")), "depends_on means nothing for a page row"},
		"depends on another host": {with(strings.ReplaceAll(manualRow, "west", "east"), row("ready", "b", ready+"\ndepends_on: east/unit/byhand")), "same host"},
		"depends on a waived one": {with(row("unit", "byhand", "match: byhand.service\nboot: manual\nstatus: \"waived: nobody starts it\"\nsince: \"2026-12-25\""), row("ready", "b", ready+"\ndepends_on: west/unit/byhand")), "same host"},
		"waits for nothing":       {with(row("ready", "b", gauged+"\nwaits_for: west/scrape/none")), "not an expected scrape row of the same host"},
		"waits for a unit":        {with(row("ready", "b", gauged+"\nwaits_for: west/unit/app")), "not an expected scrape row of the same host"},
		"waits on another host":   {with(strings.ReplaceAll(store, "west", "east"), row("ready", "b", gauged+"\nwaits_for: east/scrape/store")), "not an expected scrape row of the same host"},
		"waits for a waived one":  {with(row("scrape", "store", "match: store\nstatus: \"waived: nobody runs it\"\nsince: \"2026-12-25\""), row("ready", "b", gauged+"\nwaits_for: west/scrape/store")), "not an expected scrape row of the same host"},
		"waits for a held one":    {with(row("scrape", "store", "match: store\nrule_held: its series is not on the host yet\nrule_held_since: \"2026-12-25\""), row("ready", "b", gauged+"\nwaits_for: west/scrape/store")), "rule held back"},
		"waits for a module's":    {with(row("scrape", "store", "match: store\nmodule: zhen"), row("ready", "b", gauged+"\nwaits_for: west/scrape/store")), "belongs to module zhen"},
		"waits for itself":        {with(row("scrape", "store", "match: store\nwaits_for: west/scrape/store")), "own target"},
		"waits for its own job":   {with(row("scrape", "own", "match: app"), row("ready", "b", gauged+"\nwaits_for: west/scrape/own")), "own target"},
		"waits for one that does": {with(store, row("scrape", "two", "match: two\nwaits_for: west/scrape/store"), row("ready", "b", gauged+"\nwaits_for: west/scrape/two")), "name that one"},
		"waits, no gauge":         {with(store, row("ready", "b", ready+"\nwaits_for: west/scrape/store")), "needs service and job"},
		"waits, a page":           {with(store, row("page", "b", page+"\nwaits_for: west/scrape/store")), "waits_for means nothing for a page row"},
		"scrape of no container":  {with(row("scrape", "b", "match: b\nproduced_by: b.service")), "not an expected container row of the same host"},
		"scrape, another host's":  {with(strings.ReplaceAll(row("container", "c", "match: c\nboot: enabled"), "west", "east"), row("scrape", "b", "match: b\nproduced_by: c")), "not an expected container row of the same host"},
		"scrape of a waived one":  {with(row("container", "c", "match: c\nstatus: \"waived: not run any more\"\nsince: \"2026-12-25\""), row("scrape", "b", "match: b\nproduced_by: c")), "not an expected container row of the same host"},
		"unit of 400 days":        {with(row("unit", "b", "match: b.service\nboot: enabled\nmax_silence: 400d")), "ceiling"},
		"scrape of 2 days":        {with(row("scrape", "b", "match: b\nmax_silence: 2d")), "ceiling"},
		"series of 400 days":      {with(row("series", "b", "match: b\nform: present\nproduced_by: x\nmax_silence: 400d")), "ceiling"},
		"eleven periods":          {with(row("timer", "b", "match: b.timer\ncadence: 1d\nmax_silence: 11d")), "times its cadence"},
		"timestamp, no cadence":   {with(row("series", "b", "match: b\nform: timestamp\nproduced_by: x\nmax_silence: 26h")), "needs its cadence"},
		"file, no cadence":        {with(row("file", "b", "match: /a/b\nproduced_by: x\nmax_silence: 26h")), "needs its cadence"},
		"over: a constant":        {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: vector(0) > 1")), "does not read b_total"},
		"over: no expression":     {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: \"never ever((\"")), "does not read b_total"},
		"over: name in a string":  {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: 'x{a=\"b_total\"} > 1'")), "does not read b_total"},
		"over: open bracket":      {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: sum(increase(b_total[1h]) > 0")), "brackets"},
		"over: open string":       {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: 'b_total{a=\"x} > 0'")), "brackets"},
		"over: compares nothing":  {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: rate(b_total[5m])")), "compares"},
		"unit of the Pi-hole":     {with(strings.ReplaceAll(row("unit", "b", "match: b.service\nboot: enabled"), "west", "pihole")), "nothing could ever evaluate it"},
		"file of a device":        {with(strings.ReplaceAll(row("file", "b", "match: /a/b\ncadence: 1d\nproduced_by: x"), "west", "lan")), "nothing could ever evaluate it"},
		"ready asks for health":   {with(row("ready", "b", "match: cmd/app\nurl: https://127.0.0.1:20000/health")), "/ready"},
		"a bare template owed":    {with(row("unit", "b", "match: b@.service\nboot: enabled")), "instance"},
		"waived, no day":          {with(row("unit", "b", "match: b.service\nstatus: \"waived: an example, never started\"\nsince: \"\"")), "needs since"},
		"planned, no day":         {with(row("unit", "b", "match: b.service\nstatus: \"planned: installed some day\"\nsince: \"\"")), "needs since"},
		"planned, no such day":    {with(row("unit", "b", "match: b.service\nstatus: \"planned: installed some day\"\nsince: \"2026-02-30\"")), "not a day"},
		"expected, with a day":    {with(row("unit", "b", "match: b.service\nboot: enabled\nsince: \"2026-12-01\"")), "since means nothing"},
		"no review":               {sub("  review_after: 90d\n", ""), "defaults.review_after"},
		"no ceiling":              {sub("unit: 1d, ", ""), "defaults.ceilings.unit"},
		"ceiling of no kind":      {sub("unit: 1d,", "unit: 1d, rumour: 1d,"), "rumour"},
		"behind nothing":          {with(row("page", "b", page+"\nbehind: west/unit/none")), "behind"},
		"behind an enabled unit":  {with(row("page", "b", page+"\nbehind: west/unit/app")), "behind"},
		"clock word":              {with(row("timer", "b", "match: b.timer\ncadence: 1d\nclock: moon")), "clock"},
		"clock of a unit":         {with(row("unit", "b", "match: b.service\nboot: enabled\nclock: host-up")), "clock host-up means nothing"},
		"runtime word":            {with(row("container", "b", "match: b\nboot: enabled\nruntime: podman\noutside: made by hand")), "runtime"},
		"any job, no list":        {with(row("job", "b", "match: \"*\"\nseries: s\nmax_silence: 8d")), "lists its jobs"},
		"any job, no window":      {with(row("job", "b", "match: \"*\"\nseries: s\nrefused: r\nurl: http://127.0.0.1:1/metrics")), "max_silence is empty"},
		"a named job, with url":   {with(row("job", "b", "match: b\ncadence: 1d\nseries: s\nrefused: r\nurl: http://127.0.0.1:1/metrics")), "lists its jobs"},
		"lxd, made by nobody":     {with(row("container", "b", "match: b\nboot: enabled\nruntime: lxd")), "outside"},
		"no host-up limit":        {sub("  host_up_limit: 14d\n", ""), "defaults.host_up_limit"},
		"limit of a year":         {sub("host_up_limit: 14d", "host_up_limit: 365d"), "at most"},
		"review in a year":        {sub("review_after: 90d", "review_after: 400d"), "at most"},
		"mark of no time":         {sub("  gap_max_age: 30d\n", "  gap_max_age: 30d\n  planned_stop_max: 0d\n"), "defaults.planned_stop_max"},
		"mark in words":           {sub("  gap_max_age: 30d\n", "  gap_max_age: 30d\n  planned_stop_max: a month\n"), "defaults.planned_stop_max"},
		"mark of a year":          {sub("  gap_max_age: 30d\n", "  gap_max_age: 30d\n  planned_stop_max: 365d\n"), "at most 90d"},
		"gap of a year":           {sub("gap_max_age: 30d", "gap_max_age: 365d"), "at most"},
		"ceiling of a year":       {sub("unit: 1d,", "unit: 400d,"), "at most"},
		"present, with cadence":   {with(row("series", "b", "match: b\nform: present\nproduced_by: x\ncadence: 40d\nmax_silence: 400d")), "cadence means nothing"},
		"artifact, with cadence":  {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\ncadence: 40d\nmax_silence: 400d")), "cadence means nothing"},
		"any job, with cadence":   {with(row("job", "b", "match: \"*\"\nseries: s\nrefused: r\nurl: http://127.0.0.1:1/metrics\ncadence: 40d\nmax_silence: 14d")), "cadence means nothing"},
		"stated, over a ceiling":  {with(row("series", "b", "match: b\nform: timestamp\nproduced_by: x\ncadence: 2d\nmax_silence: 8d\ncadence_from: the daemon's own default")), "ceiling"},
		"stated, no reason":       {with(row("series", "b", "match: b\nform: timestamp\nproduced_by: x\ncadence: 2d\ncadence_from: so")), "cadence_from"},
		"reason, no cadence":      {with(row("unit", "b", "match: b.service\nboot: enabled\ncadence_from: the daemon's own default")), "cadence_from"},
		"over, not how long":      {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nover: b_total > 1")), "max_silence is empty"},
		"over: in a comment":      {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: \"vector(0) > 1 # b_total\"")), "comment"},
		"over: name as a label":   {with(row("series", "b", "match: b_total\nform: over\nproduced_by: x\nmax_silence: 5m\nover: 'x{b_total=\"1\"} > 1'")), "does not read b_total"},
		"over: of another host":   {with(row("series", "b", "match: 'b_total{instance=\"e:1\"}'\nform: over\nproduced_by: x\nmax_silence: 5m\nover: 'b_total{instance=\"w:1\"} > 1'")), "does not hold instance"},
		"two rows, one series":    {with(row("series", "b", "match: b\nform: present\nproduced_by: x\nmax_silence: 5m"), row("series", "c", "match: b\nform: present\nproduced_by: x\nmax_silence: 5m")), "same match as west/series/b"},
		"behind a unit's name":    {with(manualRow, row("ready", "b", ready+"\nbehind: west/unit/byhand")), "behind means nothing"},
		"depends on a container":  {with(row("container", "c", "match: c\nboot: manual"), row("ready", "b", ready+"\ndepends_on: west/container/c")), "not an expected unit row"},
		"hand_why, no hand":       {with(row("ready", "b", ready+"\nhand_why: it is the same program")), "hand_why"},
		"any source, up time":     {with(row("log-source", "any", "match: \"*\"\nmax_silence: 30m\nclock: host-up")), "wall"},
		"any source, no window":   {with(row("log-source", "any", "match: \"*\"")), "max_silence is empty"},
		"any source, two days":    {with(row("log-source", "any", "match: \"*\"\nmax_silence: 2d")), "a day"},
		"artifact, no inputs":     {with(row("artifact", "b", "match: docs/a.md\nmax_silence: 7d")), "inputs"},
		"compare, not artifact":   {with(row("unit", "b", "match: b.service\nboot: enabled\ncompare: scripts/x.sh")), "compare means nothing for a unit row"},
		"compare, a shell line":   {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\ncompare: \"scripts/x.sh; rm -rf .\"")), "is not a script under scripts/"},
		"compare, an operand":     {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\ncompare: scripts/x.sh /etc/passwd")), "is not a script under scripts/"},
		"compare, a way out":      {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\ncompare: scripts/../bin/x")), "is not a script under scripts/"},
		"compare, later way out":  {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\ncompare: scripts/sub/../../bin/x")), "is not a script under scripts/"},
		"compare, hidden file":    {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\ncompare: scripts/.hidden")), "is not a script under scripts/"},
		"age only, not artifact":  {with(row("unit", "b", "match: b.service\nboot: enabled\nage_only: it is kept by hand")), "age_only means nothing for a unit row"},
		"age only, no reason":     {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\nage_only: by hand")), "age_only must say why"},
		"age only, compared":      {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\nage_only: it is kept by hand\ncompare: scripts/x.sh")), "age_only and compare"},
		"age only, no inputs":     {with(row("artifact", "b", "match: docs/a.md\nmax_silence: 7d\nage_only: it is kept by hand")), "an artifact needs inputs: or mirrors:"},
		"a mirror, no markdown":   {with(row("artifact", "b", "match: docs/a.json\nmirrors: docs/b.md\nmax_silence: 7d")), "a mirror that is not Markdown"},
		"a mirror of no markdown": {with(row("artifact", "b", "match: docs/a.md\nmirrors: docs/b.json\nmax_silence: 7d")), "a mirror that is not Markdown"},
		"age only, a mirror":      {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmirrors: docs/b.md\nmax_silence: 7d\nage_only: it is kept by hand")), "age_only and mirrors"},
		"inputs, no judge":        {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d")), "needs compare: or age_only:"},
		"compare, outside":        {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\ncompare: bin/x --check")), "is not a script under scripts/"},
		"compare, a flag value":   {with(row("artifact", "b", "match: docs/a.md\ninputs: [cmd]\nmax_silence: 7d\ncompare: scripts/x.sh --out=/tmp/x")), "is not a script under scripts/"},
		"rule held, no day":       {with(row("series", "b", held+"\nrule_held: its series is not on the host yet")), "rule_held_since"},
		"rule held, no reason":    {with(row("series", "b", held+"\nrule_held: later\nrule_held_since: \"2026-12-25\"")), "rule_held must say"},
		"rule held, not a day":    {with(row("series", "b", held+"\nrule_held: its series is not on the host yet\nrule_held_since: soon")), "not a day"},
		"rule held, no rule":      {with(row("unit", "b", "match: b.service\nboot: enabled\nrule_held: its series is not on the host yet\nrule_held_since: \"2026-12-25\"")), "no rule could judge"},
		"rule held, not expected": {with(row("series", "b", held+"\nstatus: \"planned: comes with the next phase\"\nrule_held: its series is not on the host yet\nrule_held_since: \"2026-12-25\"")), "is not expected"},
		"held since, not held":    {with(row("series", "b", held+"\nrule_held_since: \"2026-12-25\"")), "rule_held_since means nothing"},
		"url, a query":            {with(row("page", "b", "match: cmd/app\nurl: https://127.0.0.1:1/?a=b")), "path only"},
		"url, no path":            {with(row("page", "b", "match: cmd/app\nurl: https://127.0.0.1:1")), "path only"},
		"url, no port":            {with(row("page", "b", "match: cmd/app\nurl: https://127.0.0.1/")), "an IP address and a port"},
		"url, not http":           {with(row("page", "b", "match: cmd/app\nurl: ftp://127.0.0.1:1/")), "not http or https"},
		"url, of every address":   {with(row("page", "b", "match: cmd/app\nurl: https://0.0.0.0:1/")), "not an address a host listens on"},
		"url, multicast":          {with(row("page", "b", "match: cmd/app\nurl: http://224.0.0.1:1/")), "not an address a host listens on"},
		"101 as presence":         {with(row("page", "b", page+"\nexpect_status: [101]")), "expect_status"},
		"no hosts":                {sub("  west: {warden: planned}\n  east: {warden: planned}\n  pihole: {warden: none, watched_by: west}\n  lan: {warden: none, watched_by: west}\n", ""), "hosts: is empty"},
		"own warden and watched":  {sub("east: {warden: planned}", "east: {warden: planned, watched_by: west}"), "takes no watched_by"},
		"watched by a blind one":  {sub("lan: {warden: none, watched_by: west}", "lan: {warden: none, watched_by: pihole}"), "a host that has a warden"},
		"a long owner":            {sub("owner: stevie", "owner: "+strings.Repeat("s", 400)), "owner is longer than"},
		"a module by path":        {with(row("unit", "b", "match: b.service\nboot: enabled\nmodule: ../zhen")), "not a module's name"},
		"volume, a floor of none": {with(row("volume", "b", "match: b\nform: gauge\nmax_silence: 1h\nproduced_by: x\nmin_volume: .nan")), "min_volume"},
		"a file past its bound":   {goodHead + unitRow + "# " + strings.Repeat("x", maxFile), "larger than"},
		"boot grace of a day":     {sub("timer_factor: 2", "timer_factor: 2\n  boot_grace: 1d"), "defaults.boot_grace"},
		"boot grace, no window":   {sub("timer_factor: 2", "timer_factor: 2\n  boot_grace: soon"), "defaults.boot_grace"},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := loadText(t, c.text)
			if err == nil {
				t.Fatalf("accepted")
			}
			if f != nil {
				t.Error("a refused file was returned all the same")
			}
			if !strings.Contains(said(err), c.want) {
				t.Errorf("error does not say %q:\n%v", c.want, err)
			}
		})
	}
}

func TestEveryFindingIsNamedAtOnce(t *testing.T) {
	_, err := loadText(t, strings.Replace(goodHead, "timer_factor: 2", "timer_factor: 0", 1)+unitRow+
		row("unit", "b", "match: b.service\nboot: enabled\nmax_silence: 5")+
		row("timer", "c", "match: c.timer"))
	if err == nil {
		t.Fatal("accepted")
	}
	for _, w := range []string{"timer_factor", "row 2 (west/unit/b)", "row 3 (west/timer/c)"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the error does not name %s:\n%v", w, err)
		}
	}
}

func TestIncludeIsNeverSkipped(t *testing.T) {
	for name, c := range map[string]struct{ sources, want string }{
		"not YAML":            {"sources: [", "include.log_sources"},
		"empty":               {"schema: unheaded.logging.sources/v1\nsources: []\n", "vacuously"},
		"a bad row":           {strings.Replace(goodSources, "max_silence: 6h", "max_silence: soon", 1), "max_silence"},
		"zero window":         {strings.Replace(goodSources, "max_silence: 6h", "max_silence: 0h", 1), "is zero"},
		"shipped, unjudged":   {strings.Replace(goodSources, "kind: journal-unit", "kind: file", 1), "nothing could ever evaluate it"},
		"unjudged, no date":   {strings.Replace(goodSources, `, since: "2026-12-01"`, "", 1), "needs since"},
		"window over ceiling": {strings.Replace(goodSources, "max_silence: 6h", "max_silence: 15d", 1), "ceiling"},
		"gap with no date":    {strings.Replace(goodSources, `, since: "2026-11-03"`, "", 1), "since"},
		"a note of two lines": {strings.Replace(goodSources, "match: app.service,", `match: app.service, note: "quiet\u2028- alert: X",`, 1), "west/app: its id, match, owner, note or cause is not one line"},
		"a control in a unit": {strings.Replace(goodSources, "match: quiet.service,", `match: "quiet\u009B.service",`, 1), "its id, match, owner, note or cause is not one line"},
	} {
		t.Run(name, func(t *testing.T) {
			root := fixture(t, goodHead+unitRow, c.sources)
			_, err := Load(filepath.Join(root, "expectations.yaml"), Options{Root: root})
			if err == nil || !strings.Contains(said(err), c.want) {
				t.Errorf("err = %v, want one saying %q", err, c.want)
			}
		})
	}
}

func TestIncludedRows(t *testing.T) {
	f := mustLoad(t, goodHead+unitRow)
	state := map[string]string{}
	for _, r := range f.Rows {
		if r.Kind == KindLogSource {
			state[r.Signal] = r.State()
		}
	}
	want := map[string]string{
		"west/log-source/app": StateExpected, "west/log-source/quiet": StateWaived,
		"pihole/log-source/dns": StateGap, "lan/log-source/device-77": StateGap,
	}
	if len(state) != len(want) {
		t.Errorf("rows = %v, want %v (an excluded source is no row)", state, want)
	}
	for s, w := range want {
		if state[s] != w {
			t.Errorf("%s: %q, want %q", s, state[s], w)
		}
	}
	if r, _ := f.Row("pihole/log-source/dns"); r.LogID != "pihole/dns" || r.LogKind != "syslog-device" {
		t.Errorf("the relay's source id is lost: %+v", r)
	}
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	if old := f.OldGaps(now); len(old) != 1 || old[0].Signal != "pihole/log-source/dns" {
		t.Errorf("OldGaps = %+v, want only the one of 2026-11-03", old)
	}
}

// TestLogOfAModulesUnit: with the module's switch off its units are quiet by
// choice, so the rule on their log goes with the module's own rules.
func TestLogOfAModulesUnit(t *testing.T) {
	unit := strings.Replace(unitRow, "    boot: enabled\n", "    boot: enabled\n    module: zhen\n", 1)
	timer := strings.NewReplacer("west/unit/app", "west/timer/quiet", "kind: unit", "kind: timer", "app.service", "quiet.timer",
		"boot: enabled", "module: zhen\n    cadence: 24h").Replace(unitRow)
	f := mustLoad(t, goodHead+unit+timer)
	for signal, want := range map[string]string{
		"west/log-source/app": "zhen", "west/log-source/quiet": "zhen", "pihole/log-source/dns": "",
	} {
		if r, ok := f.Row(signal); !ok || r.Module != want {
			t.Errorf("%s: module %q (row %v), want %q", signal, r.Module, ok, want)
		}
	}
	if r, _ := mustLoad(t, goodHead+unitRow).Row("west/log-source/app"); r.Module != "" {
		t.Errorf("a platform unit's log went to module %q", r.Module)
	}
}

func TestHostsAndWatchers(t *testing.T) {
	f := mustLoad(t, goodHead+unitRow+strings.NewReplacer("west", "east").Replace(unitRow))
	for _, r := range f.ForHost("west") {
		if r.Host != "west" {
			t.Errorf("ForHost(west) returned %s", r.Signal)
		}
	}
	if n := len(f.ForHost("west")); n != 3 {
		t.Errorf("ForHost(west): %d rows, want the unit and two log sources", n)
	}
	if n := len(f.WatchedFrom("west")); n != 5 {
		t.Errorf("WatchedFrom(west): %d rows, want its own 3, the Pi-hole's and the device's", n)
	}
	if got := f.ForHost("east"); len(got) != 1 {
		t.Errorf("ForHost(east) = %+v", got)
	}
}

// The name of a warden's rows is of what it looks for, in any order: a mailer
// with another copy of the registry knows it by that.
func TestWardenHash(t *testing.T) {
	two := row("unit", "b", "match: b.service\nboot: enabled")
	hash := func(rows string) string { return mustLoad(t, goodHead+rows).WardenHash("west") }
	base := hash(unitRow + two)
	if hash(two+unitRow) != base {
		t.Error("another order is another name")
	}
	if hash(unitRow+two+row("unit", "w", "match: w.service\nstatus: \"waived: an example, never started\"")) != base {
		t.Error("a waived row, which no warden looks at, is in the name")
	}
	for what, text := range map[string]string{
		"a row less":     unitRow,
		"another match":  unitRow + strings.Replace(two, "match: b.service", "match: c.service", 1),
		"another window": unitRow + two + "    max_silence: 17m\n",
		"another boot":   unitRow + strings.Replace(two, "boot: enabled", "boot: manual", 1),
		"another module": unitRow + two + "    module: zhen\n",
		"another signal": unitRow + strings.Replace(two, "west/unit/b", "west/unit/c", 1),
	} {
		if hash(text) == base {
			t.Errorf("%s has the same name", what)
		}
	}
}

// Only a warden that runs judges, and it judges the rows of the hosts it
// watches too; what is not built judges nothing.
func TestWhoJudges(t *testing.T) {
	was, beat := evaluators[KindLogSource], evaluators[KindHeartbeat]
	t.Cleanup(func() { evaluators[KindLogSource], evaluators[KindHeartbeat] = was, beat })
	text := goodHead + unitRow + row("heartbeat", "beat", "match: beat_seconds")
	for state, want := range map[string]int{"planned": 0, "live": 1} {
		f := mustLoad(t, strings.Replace(text, "west: {warden: planned}", "west: {warden: "+state+"}", 1))
		evaluators[KindLogSource] = []Evaluator{{InWarden, "x", 4, true}}
		evaluators[KindHeartbeat] = []Evaluator{{InStack, "x", 4, false}}
		dns, ok := f.Row("pihole/log-source/dns")
		if !ok {
			t.Fatal("the fixture has no such source")
		}
		if n := len(f.Evaluators(dns)); n != want {
			t.Errorf("west's warden is %s: %d judges for the Pi-hole's source, want %d", state, n, want)
		}
		if r, _ := f.Row("west/heartbeat/beat"); len(f.Evaluators(r)) != 0 {
			t.Error("an evaluator that is not built judges")
		}
		evaluators[KindLogSource], evaluators[KindHeartbeat] = was, beat // the next file is loaded with the true ones
	}
}

func TestLongestPlannedStop(t *testing.T) {
	if d := mustLoad(t, goodHead+unitRow).Defaults.LongestPlannedStop(); d != 30*24*time.Hour {
		t.Errorf("not set: %v, want 30 days", d)
	}
	f := mustLoad(t, strings.Replace(goodHead, "  gap_max_age: 30d\n", "  gap_max_age: 30d\n  planned_stop_max: 5d\n", 1)+unitRow)
	if d := f.Defaults.LongestPlannedStop(); d != 5*24*time.Hour {
		t.Errorf("set to 5d: %v", d)
	}
}

func TestOneLineIsText(t *testing.T) {
	for s, want := range map[string]bool{"a b": true, "a\nb": false, "a\xffb": false} {
		if OneLine(s) != want {
			t.Errorf("%q: %v", s, !want)
		}
	}
}

func TestInstalledCopyNeedsNoRepository(t *testing.T) {
	root := fixture(t, goodHead+unitRow, goodSources)
	reg, src := filepath.Join(root, "expectations.yaml"), filepath.Join(root, "sources.yaml")
	if err := os.RemoveAll(filepath.Join(root, "wiki")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(reg, Options{LogSources: src}); err != nil {
		t.Errorf("an installed copy refused: %v", err)
	}
	if _, err := Load(reg, Options{Root: root}); err == nil {
		t.Error("the repository's own copy passed with its runbook gone")
	}
	if _, err := Load(reg, Options{LogSources: src + ".gone"}); err == nil {
		t.Error("an installed copy passed with its log sources gone")
	}
}

func TestEveryKindHasAnEvaluator(t *testing.T) {
	for _, k := range Kinds {
		if len(EvaluatedBy(k)) == 0 {
			t.Errorf("kind %s is evaluated by nothing", k)
		}
		for _, e := range EvaluatedBy(k) {
			if e.Name == "" || (e.Where != InStack && e.Where != InWarden && e.Where != InMailer && e.Where != InCI) {
				t.Errorf("kind %s: evaluator %+v names nothing", k, e)
			}
		}
	}
	if len(evaluators) != len(Kinds) {
		t.Errorf("%d kinds with an evaluator, %d kinds", len(evaluators), len(Kinds))
	}
	EvaluatedBy(KindHeartbeat)[0].Built = false
	if !evaluators[KindHeartbeat][0].Built {
		t.Error("a caller changed the table")
	}
}

// An expected row that nothing evaluates yet is unwatched in the counts, never
// covered; a warden that is built but not live on the host covers nothing.
func TestCountsNeverCallAnUnwatchedRowCovered(t *testing.T) {
	text := goodHead + unitRow +
		row("unit", "w", "match: w.service\nstatus: \"waived: an example, never started\"") +
		row("unit", "p", "match: p.service\nstatus: \"planned: installed by Phase 4\"") +
		row("heartbeat", "beat", "match: beat_seconds")
	f := mustLoad(t, text)
	if got, want := f.Counts()["west"][KindUnit], (Count{Unwatched: 1, Planned: 1, Waived: 1}); got != want {
		t.Errorf("units = %+v, want %+v", got, want)
	}
	if got, want := f.Counts()["west"][KindHeartbeat], (Count{Covered: 1}); got != want {
		t.Errorf("heartbeat = %+v, want %+v: HeartbeatMissing exists", got, want)
	}
	if got, want := f.Counts()["pihole"][KindLogSource], (Count{Gap: 1}); got != want {
		t.Errorf("pihole = %+v, want %+v", got, want)
	}

	was := evaluators[KindUnit]
	t.Cleanup(func() { evaluators[KindUnit] = was })
	evaluators[KindUnit] = []Evaluator{{InWarden, "x", 4, true}}
	if got, want := f.Counts()["west"][KindUnit], (Count{Unwatched: 1, Planned: 1, Waived: 1}); got != want {
		t.Errorf("warden built, host planned: %+v, want %+v", got, want)
	}
	f = mustLoad(t, strings.Replace(text, "west: {warden: planned}", "west: {warden: live}", 1))
	if got, want := f.Counts()["west"][KindUnit], (Count{Covered: 1, Planned: 1, Waived: 1}); got != want {
		t.Errorf("warden live: %+v, want %+v", got, want)
	}
}

func TestPossibleFollowsTheRow(t *testing.T) {
	f := mustLoad(t, goodHead+unitRow+
		row("file", "prom", "match: /t/a.prom\ncadence: 1d\nproduced_by: x")+
		row("file", "other", "match: /b/LATEST\ncadence: 1d\nproduced_by: x")+
		row("series", "s", "match: s\nform: timestamp\ncadence: 1d\nproduced_by: x")+
		row("series", "p", "match: s\nform: present\nmax_silence: 1h\nproduced_by: x")+
		row("series", "o", "match: s\nform: over\nover: s > 1\nmax_silence: 5m\nproduced_by: x")+
		row("log-source", "any", "match: \"*\"\nmax_silence: 30m")+
		row("job", "one", "match: one\ncadence: 1d\nseries: s")+
		row("job", "any", "match: \"*\"\nseries: s\nrefused: r\nurl: http://127.0.0.1:1/metrics\nmax_silence: 14d")+
		row("ready", "gauge", "match: cmd/a\njob: a\nservice: a")+
		row("ready", "asked", "match: cmd/b\nurl: http://127.0.0.1:1/ready")+
		row("file", "night", "match: /t/night.prom\ncadence: 1d\nmax_silence: 3d\nclock: host-up\nproduced_by: x"))
	for s, want := range map[string][]string{
		// A time that counts only hours up is the warden's: no rule of its own.
		"west/file/night":       {"TestProvoke_File"},
		"west/file/prom":        {"ExpectedSeriesStale", "TestProvoke_File"},
		"west/file/other":       {"TestProvoke_File"},
		"west/series/s":         {"ExpectedSeriesStale"},
		"west/series/p":         {"ExpectedSeriesAbsent"},
		"west/series/o":         {"ExpectedSeriesOver"},
		"west/job/one":          {"ExpectedJobLate"},
		"west/log-source/any":   {"ExpectedLogSourceSilent"},
		"west/job/any":          {"TestProvoke_Job"},
		"west/ready/gauge":      {"ServiceNotReady"},
		"west/ready/asked":      {"TestProvoke_Ready"},
		"west/log-source/app":   {"ExpectedLogSourceSilent"},
		"pihole/log-source/dns": {"ExpectedLogSourceSilent", "TestProvoke_LogSource"},
	} {
		r, _ := f.Row(s)
		var got []string
		for _, e := range f.possible(r) {
			got = append(got, e.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
		// The warden asks this to know its own rows.
		if mine := slices.ContainsFunc(want, func(n string) bool { return strings.HasPrefix(n, "TestProvoke_") }); f.ForWarden(r) != mine {
			t.Errorf("%s: ForWarden is %v, want %v", s, f.ForWarden(r), mine)
		}
	}
}

// What was planned or waived is named again after defaults.review_after, and a
// row that a person starts is counted, never silent.
func TestReviewAndByHand(t *testing.T) {
	f := mustLoad(t, goodHead+unitRow+manualRow+
		row("unit", "old", "match: old.service\nstatus: \"planned: installed some day\"\nsince: \"2026-09-01\"")+
		row("unit", "older", "match: older.service\nstatus: \"waived: an example, never started\"\nsince: \"2026-08-01\"")+
		row("unit", "new", "match: new.service\nstatus: \"planned: installed some day\"\nsince: \"2026-12-01\"")+
		row("ready", "r", "match: cmd/app\nurl: https://127.0.0.1:20000/ready\ndepends_on: west/unit/byhand")+
		row("page", "p", "match: cmd/app\nurl: https://127.0.0.1:20000/\nbehind: west/unit/byhand"))
	f.Defaults.GapMaxAge = "7d" // review has an age of its own
	names := func(rows []Row) (out []string) {
		for _, r := range rows {
			out = append(out, r.Signal)
		}
		return out
	}
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	if got, want := names(f.ToReview(now)), []string{"west/unit/older", "west/unit/old"}; !slices.Equal(got, want) {
		t.Errorf("ToReview = %v, want %v", got, want)
	}
	if got, want := names(f.ByHand()), []string{"west/unit/byhand", "west/ready/r", "west/page/p"}; !slices.Equal(got, want) {
		t.Errorf("ByHand = %v, want %v", got, want)
	}
	// What the beat counts as waiting hangs on the unit that Hand names.
	for _, r := range f.ByHand() {
		if r.Hand() != "west/unit/byhand" {
			t.Errorf("%s waits for %q", r.Signal, r.Hand())
		}
	}
	if r, _ := f.Row("west/unit/app"); r.Hand() != "" {
		t.Errorf("a unit of the boot waits for %q", r.Hand())
	}
	if r, _ := f.Row("west/page/p"); !r.Owed() {
		t.Error("a page with a hand-started unit behind it is not owed")
	}
	if r, _ := f.Row("west/log-source/app"); r.Clock != ClockHostUp {
		t.Errorf("a log source counts by %q: its host may be off", r.Clock)
	}
	if r, _ := f.Row("west/unit/app"); r.Clock != ClockWall {
		t.Errorf("clock left out reads %q", r.Clock)
	}
}

// A source that ships and that no window fits is judged by nothing: it is
// looked at again like any other waiver.
func TestUnjudgedSourceIsReviewed(t *testing.T) {
	f := mustLoad(t, goodHead+unitRow)
	now := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	if got := f.ToReview(now); len(got) != 1 || got[0].Signal != "west/log-source/quiet" {
		t.Errorf("ToReview = %+v, want the source with max_silence n/a", got)
	}
}

// A file row may name the account that writes its file, by name or by
// number; a timer may be an instance of a template.
func TestAccountAndTimerInstance(t *testing.T) {
	f := mustLoad(t, goodHead+unitRow+
		row("file", "byname", "match: /t/a.prom\ncadence: 1d\nproduced_by: x\naccount: unheaded-baseline")+
		row("file", "bynumber", "match: /t/b.prom\ncadence: 1d\nproduced_by: x\naccount: \"1000\"")+
		row("file", "anyones", "match: /t/c.prom\ncadence: 1d\nproduced_by: x")+
		row("timer", "inst", "match: x@1.timer\ncadence: 1d"))
	for signal, want := range map[string]string{"west/file/byname": "unheaded-baseline", "west/file/bynumber": "1000", "west/file/anyones": ""} {
		if r, _ := f.Row(signal); r.Account != want {
			t.Errorf("%s: account %q, want %q", signal, r.Account, want)
		}
	}
	if _, ok := f.Row("west/timer/inst"); !ok {
		t.Error("an instance of a template timer is no row")
	}
}

// A row whose rule is held back is expected and judged by no rule: it counts as
// unwatched however built the alert is, no rule is owed for it, and it is named
// again like a planned row. A row that is not held owes the rules of its kind.
func TestRuleHeld(t *testing.T) {
	text := goodHead + unitRow +
		row("series", "held", "match: s\nform: timestamp\ncadence: 1d\nproduced_by: x\nrule_held: its series is not on the host yet\nrule_held_since: \"2026-09-01\"") +
		row("series", "new", "match: n\nform: timestamp\ncadence: 1d\nproduced_by: x\nrule_held: its series is not on the host yet\nrule_held_since: \"2026-12-20\"") +
		row("series", "free", "match: t\nform: timestamp\ncadence: 1d\nproduced_by: x") +
		row("ready", "both", "match: cmd/a\njob: a\nservice: a\nurl: http://127.0.0.1:1/ready\nrule_held: its binary has no gauge yet\nrule_held_since: \"2026-12-25\"") +
		row("series", "plan", "match: p\nform: timestamp\ncadence: 1d\nproduced_by: x\nstatus: \"planned: comes with the next phase\"") +
		row("heartbeat", "beat", "match: beat_seconds")
	text = strings.Replace(text, "timer_factor: 2", "timer_factor: 2\n  boot_grace: 45m", 1)
	f := mustLoad(t, text)
	if f.Defaults.BootGrace != "45m" {
		t.Errorf("boot_grace = %q", f.Defaults.BootGrace)
	}
	was := map[string][]Evaluator{}
	for _, k := range []string{KindSeries, KindReady} {
		was[k] = evaluators[k]
		built := slices.Clone(evaluators[k])
		for i := range built {
			built[i].Built = true
		}
		evaluators[k] = built
	}
	t.Cleanup(func() {
		for k, v := range was {
			evaluators[k] = v
		}
	})
	names := func(es []Evaluator) (out []string) {
		for _, e := range es {
			out = append(out, e.Name)
		}
		return out
	}
	row := func(s string) Row {
		r, ok := f.Row(s)
		if !ok {
			t.Fatalf("no row %s", s)
		}
		return r
	}
	for s, want := range map[string][]string{
		"west/series/held": nil, "west/series/free": {"ExpectedSeriesStale"}, "west/ready/both": nil, "west/series/plan": nil,
		"west/heartbeat/beat": nil, // HeartbeatMissing is written by hand: no rule is made for it
	} {
		if got := f.Rules(row(s)); !slices.Equal(got, want) {
			t.Errorf("Rules(%s) = %v, want %v", s, got, want)
		}
	}
	if got := names(f.Evaluators(row("west/series/held"))); got != nil {
		t.Errorf("a held row is evaluated by %v", got)
	}
	if got, want := names(f.Evaluators(row("west/series/free"))), []string{"ExpectedSeriesStale"}; !slices.Equal(got, want) {
		t.Errorf("a row that is not held is evaluated by %v, want %v", got, want)
	}
	if got, want := f.Counts()["west"][KindSeries], (Count{Covered: 1, Unwatched: 2, Planned: 1}); got != want {
		t.Errorf("series = %+v, want %+v", got, want)
	}
	// The warden still answers for a held row once it is live.
	live := mustLoad(t, strings.Replace(text, "west: {warden: planned}", "west: {warden: live}", 1))
	r, _ := live.Row("west/ready/both")
	if got, want := names(live.Evaluators(r)), []string{"TestProvoke_Ready"}; !slices.Equal(got, want) {
		t.Errorf("held, warden live: %v, want %v", got, want)
	}
	if got := len(f.RuleHeld()); got != 3 {
		t.Errorf("RuleHeld names %d rows, want 3", got)
	}
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	if got := f.ToReview(now); len(got) != 1 || got[0].Signal != "west/series/held" {
		t.Errorf("ToReview = %+v, want the row held since September", got)
	}
}

const gauged = "match: cmd/app\njob: app\nservice: app"

var store = row("scrape", "store", "match: store")

// A readiness row and a target name the scrape row of what they wait for, and
// a target the container that answers. A module's row may wait for one of the
// platform or of its own module.
func TestWaitsForAndProducedBy(t *testing.T) {
	f, err := loadText(t, goodHead+unitRow+store+
		row("container", "c", "match: u-c\nboot: enabled")+
		row("scrape", "page", "match: page\nproduced_by: u-c\nwaits_for: west/scrape/store")+
		row("scrape", "z", "match: z\nmodule: zhen")+
		row("ready", "b", gauged+"\nwaits_for: west/scrape/store")+
		row("ready", "m", "match: cmd/m\njob: m\nservice: m\nmodule: zhen\nwaits_for: west/scrape/z")+
		row("ready", "n", "match: cmd/n\njob: n\nservice: n\nmodule: zhen\nwaits_for: west/scrape/store"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		host, name string
		want       bool
	}{{"west", "u-c", true}, {"east", "u-c", false}, {"west", "c", false}, {"west", "", false}} {
		if _, ok := f.Container(c.host, c.name); ok != c.want {
			t.Errorf("container %q on %s: %v, want %v", c.name, c.host, ok, c.want)
		}
	}
}

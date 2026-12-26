// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/compliance/crosswalk"
)

const expNow = int64(1766650000)

// expEnv is a registry of five rows on west, three of them the warden's.
func expEnv() ProbeEnv {
	return ProbeEnv{Expected: &ExpectedSignals{
		MaxAge: 3 * time.Minute,
		Hosts: map[string]map[string]ExpectedSignal{
			"west": {
				"west/unit/app":    {Kind: "unit", Window: 5 * time.Minute, Absence: "the application is down and nobody can log in", Judged: true},
				"west/timer/night": {Kind: "timer", Window: 26 * time.Hour, Absence: "the night's backup did not run", Judged: true},
				"west/page/front":  {Kind: "page", Window: 5 * time.Minute, Absence: "the front stands and nothing is behind it", Judged: true},
				"west/series/x":    {Kind: "series", Window: time.Hour, Absence: "a rule's series is gone and the rule is blind"},
				"west/unit/later":  {Kind: "unit", Window: 5 * time.Minute, Absence: "the unit that is planned does not run yet"},
			},
		},
	}}
}

type expRow struct {
	signal, kind, state string
	since               int64
	reason              string
	module              string
}

// expStatus is the probe's output for a status file with these rows, as the
// warden marshals it and the probe's sed leaves it.
func expStatus(t *testing.T, ended int64, edit func(m map[string]any), rows ...expRow) string {
	t.Helper()
	var list []map[string]any
	for _, r := range rows {
		m := map[string]any{"signal": r.signal, "kind": r.kind, "state": r.state}
		if r.since != 0 {
			m["since"] = r.since
		}
		if r.reason != "" {
			m["reason"] = r.reason
		}
		if r.module != "" {
			m["module"] = r.module
		}
		list = append(list, m)
	}
	m := map[string]any{"host": "west", "boot_id": "b", "started": ended - 1, "ended": ended, "counts": map[string]int{},
		"state_refused": false, "state_found": true, "rows": list}
	if edit != nil {
		edit(m)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("now=%d\n%s\n", expNow, raw)
}

func allRows(app, night, front expRow) []expRow {
	return []expRow{app, night, front,
		{signal: "west/series/x", kind: "series", state: "elsewhere"},
		{signal: "west/unit/later", kind: "unit", state: "planned"}}
}

var (
	appOK   = expRow{signal: "west/unit/app", kind: "unit", state: "present"}
	nightOK = expRow{signal: "west/timer/night", kind: "timer", state: "present"}
	frontOK = expRow{signal: "west/page/front", kind: "page", state: "present"}
)

func TestExpectationsPresent(t *testing.T) {
	// ago: seconds before the end of the cycle the file tells of.
	missing := func(r expRow, ago int64) expRow {
		r.state, r.since = "missing", expNow-30-ago
		return r
	}
	for name, c := range map[string]struct {
		out     string
		verdict crosswalk.Verdict
		want    []string
		not     []string
	}{
		"all present": {expStatus(t, expNow-30, nil, allRows(appOK, nightOK, frontOK)...), crosswalk.VerdictPass,
			[]string{"3 signals looked at", "none missing past its window", "3 present"}, nil},
		"missing inside its window": {expStatus(t, expNow-30, nil, allRows(missing(appOK, 200), nightOK, frontOK)...), crosswalk.VerdictPass,
			[]string{"1 missing inside its window"}, []string{"west/unit/app"}},
		"missing at the window's end": {expStatus(t, expNow-30, nil, allRows(missing(appOK, 300), nightOK, frontOK)...), crosswalk.VerdictPass, nil, nil},
		"missing past its window": {expStatus(t, expNow-30, nil, allRows(missing(appOK, 301), nightOK, frontOK)...), crosswalk.VerdictFail,
			[]string{"1 of 3 expected signals missing past its window", "west/unit/app (since 2025-12-25T08:01:09Z, may be missing 5m0s)"}, nil},
		"each row by its own window": {expStatus(t, expNow-30, nil, allRows(missing(appOK, 3600), missing(nightOK, 3600), frontOK)...), crosswalk.VerdictFail,
			[]string{"1 of 3", "west/unit/app"}, []string{"west/timer/night"}},
		"two past, oldest first": {expStatus(t, expNow-30, nil, allRows(missing(appOK, 400), nightOK, missing(frontOK, 900))...), crosswalk.VerdictFail,
			[]string{"2 of 3 expected signals missing past their window: west/page/front (since", "; west/unit/app (since"}, nil},
		"waiting for a hand is no finding": {expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/app", kind: "unit", state: "manual"}, nightOK, frontOK)...), crosswalk.VerdictPass,
			[]string{"1 waiting for a manual start"}, nil},
		"unreadable is said": {expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/app", kind: "unit", state: "unknown"}, nightOK, frontOK)...), crosswalk.VerdictPass,
			[]string{"1 could not be read"}, nil},
		"a row of the registry the warden did not look at": {expStatus(t, expNow-30, nil, appOK, nightOK,
			expRow{signal: "west/series/x", kind: "series", state: "elsewhere"}, expRow{signal: "west/unit/later", kind: "unit", state: "planned"}), crosswalk.VerdictFail,
			[]string{"1 row of the registry not looked at by west's warden", "west/page/front"}, nil},
		"a row the warden leaves to somebody else, and the registry gives to it": {expStatus(t, expNow-30, nil,
			allRows(appOK, nightOK, expRow{signal: "west/page/front", kind: "page", state: "elsewhere"})...), crosswalk.VerdictFail,
			[]string{"not looked at", "west/page/front"}, nil},
		"a missing row the registry does not know has no window": {expStatus(t, expNow-30, nil,
			append(allRows(appOK, nightOK, frontOK), expRow{signal: "west/unit/gone", kind: "unit", state: "missing", since: expNow - 35})...), crosswalk.VerdictFail,
			[]string{"west/unit/gone (since", "not in the registry"}, nil},
		"a row field of a newer warden": {strings.Replace(expStatus(t, expNow-30, nil, allRows(missing(appOK, 400), nightOK, frontOK)...),
			`"state":"missing"`, `"state":"missing","note":"x"`, 1), "", []string{"a field this probe does not know"}, nil},

		// No record: nothing is known, and that is never a pass.
		"no status file":         {fmt.Sprintf("now=%d\n\n", expNow), "", []string{"no status file read"}, nil},
		"no output at all":       {"", "", []string{"no clock"}, nil},
		"stale":                  {expStatus(t, expNow-181, nil, allRows(appOK, nightOK, frontOK)...), "", []string{"is 3m1s old", "may be 3m0s"}, nil},
		"just fresh":             {expStatus(t, expNow-180, nil, allRows(appOK, nightOK, frontOK)...), crosswalk.VerdictPass, nil, nil},
		"from time to come":      {expStatus(t, expNow+301, nil, allRows(appOK, nightOK, frontOK)...), "", []string{"time to come"}, nil},
		"never finished a cycle": {expStatus(t, 0, nil, allRows(appOK, nightOK, frontOK)...), "", []string{"no finished cycle"}, nil},
		"another host's file":    {expStatus(t, expNow-30, func(m map[string]any) { m["host"] = "east" }, allRows(appOK, nightOK, frontOK)...), "", []string{"is east's"}, nil},
		"cut short":              {expStatus(t, expNow-30, nil, allRows(appOK, nightOK, frontOK)...)[:120], "", []string{"does not read"}, nil},
		"not JSON":               {fmt.Sprintf("now=%d\nPermission denied\n", expNow), "", []string{"does not read"}, nil},
		"two documents":          {expStatus(t, expNow-30, nil, allRows(appOK, nightOK, frontOK)...) + "{}\n", "", []string{"does not read"}, nil},
		"no rows":                {expStatus(t, expNow-30, nil), "", []string{"no rows"}, nil},
		"a reason left the host": {expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/app", kind: "unit", state: "missing", since: expNow - 400, reason: "said by a service"}, nightOK, frontOK)...), "",
			[]string{"a field this probe does not know"}, []string{"said by a service"}},
		"a signal that is none": {expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/a b\nc", kind: "unit", state: "missing", since: expNow - 400}, nightOK, frontOK)...), "",
			[]string{"is no signal"}, []string{"a b"}},
		"a state that is none": {expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/app", kind: "unit", state: "fine"}, nightOK, frontOK)...), "", []string{"is no state"}, nil},
		"a kind that is none":  {expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/app", kind: "rumour", state: "present"}, nightOK, frontOK)...), "", []string{"is no kind"}, nil},
		"a signal twice":       {expStatus(t, expNow-30, nil, allRows(appOK, appOK, frontOK)...), "", []string{"twice"}, nil},
		"missing with no first-seen time": {expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/app", kind: "unit", state: "missing"}, nightOK, frontOK)...), "",
			[]string{"no first-seen time"}, nil},
		"first seen in time to come": {expStatus(t, expNow-30, nil, allRows(missing(appOK, -400), nightOK, frontOK)...), "", []string{"time to come"}, nil},
		"first seen before any warden": {expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/app", kind: "unit", state: "missing", since: -5}, nightOK, frontOK)...), "",
			[]string{"no first-seen time"}, nil},

		// First-seen times that began anew: a young finding may be an old one.
		"state not found, nothing missing": {expStatus(t, expNow-30, func(m map[string]any) { m["state_found"] = false }, allRows(appOK, nightOK, frontOK)...), crosswalk.VerdictPass,
			[]string{"first-seen times began anew"}, nil},
		"state not found, a young finding": {expStatus(t, expNow-30, func(m map[string]any) { m["state_found"] = false }, allRows(missing(appOK, 100), nightOK, frontOK)...), "",
			[]string{"how long 1 missing signal has been missing is not known"}, nil},
		"state refused, a young finding": {expStatus(t, expNow-30, func(m map[string]any) { m["state_refused"] = true }, allRows(missing(appOK, 100), nightOK, frontOK)...), "",
			[]string{"is not known"}, nil},
		"state not found, a finding past its window all the same": {expStatus(t, expNow-30, func(m map[string]any) { m["state_found"] = false }, allRows(missing(appOK, 400), nightOK, frontOK)...), crosswalk.VerdictFail,
			[]string{"west/unit/app"}, nil},
	} {
		a := assessExpectations("west", c.out, expEnv())
		if a.Verdict != c.verdict {
			t.Errorf("%s: verdict %q, want %q (%s)", name, a.Verdict, c.verdict, a.Detail)
		}
		for _, w := range c.want {
			if !strings.Contains(a.Detail, w) {
				t.Errorf("%s: detail %q does not say %q", name, a.Detail, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(a.Detail, w) {
				t.Errorf("%s: detail %q says %q", name, a.Detail, w)
			}
		}
		if (a.Reading != nil) != (a.Verdict != "") {
			t.Errorf("%s: a reading without a verdict, or a verdict without one", name)
		}
	}
}

// With nobody's registry the strictest judgement holds: any finding is past
// its window, and the default age applies.
func TestExpectationsWithNoRegistry(t *testing.T) {
	young := expStatus(t, expNow-30, nil, expRow{signal: "west/unit/app", kind: "unit", state: "missing", since: expNow - 31}, nightOK)
	if a := assessExpectations("west", young, ProbeEnv{}); a.Verdict != crosswalk.VerdictFail || !strings.Contains(a.Detail, "west/unit/app") {
		t.Errorf("no registry, one finding: %q %s", a.Verdict, a.Detail)
	}
	if a := assessExpectations("west", expStatus(t, expNow-181, nil, appOK), ProbeEnv{}); a.Verdict != "" {
		t.Errorf("no registry, a stale file: %q %s", a.Verdict, a.Detail)
	}
	// The plain Judge, for a caller with no host and no settings: no record
	// is a fail there, never a pass.
	p := Probes["expectations-present"]
	if pass, _ := p.Judge(""); pass {
		t.Error("Judge passed on nothing")
	}
	if pass, detail := p.Judge(expStatus(t, expNow-30, nil, appOK, nightOK)); pass {
		t.Errorf("Judge passed with no registry to hold the rows against: %s", detail)
	}
	// A host the registry gives no warden.
	if a := assessExpectations("north", strings.Replace(expStatus(t, expNow-30, nil, appOK), `"host":"west"`, `"host":"north"`, 1), expEnv()); a.Verdict != "" || !strings.Contains(a.Detail, "no warden") {
		t.Errorf("a host with no warden: %q %s", a.Verdict, a.Detail)
	}
}

// The age a status file may have is the collector's setting, and a host name
// that is none never reaches a detail as the file wrote it.
func TestExpectationsSettingsAndHostNames(t *testing.T) {
	env := expEnv()
	fiveMinutes := expStatus(t, expNow-300, nil, allRows(appOK, nightOK, frontOK)...)
	if a := assessExpectations("west", fiveMinutes, env); a.Verdict != "" {
		t.Errorf("five minutes old, three allowed: %q %s", a.Verdict, a.Detail)
	}
	env.Expected.MaxAge = 10 * time.Minute
	if a := assessExpectations("west", fiveMinutes, env); a.Verdict != crosswalk.VerdictPass {
		t.Errorf("five minutes old, ten allowed: %q %s", a.Verdict, a.Detail)
	}
	for _, name := range []string{"East Wing\nline two", "x; rm -rf /", "<b>", ""} {
		out := expStatus(t, expNow-30, func(m map[string]any) { m["host"] = name }, allRows(appOK, nightOK, frontOK)...)
		a := assessExpectations("west", out, expEnv())
		if a.Verdict != "" || !strings.Contains(a.Detail, "another host's") || (name != "" && strings.Contains(a.Detail, name)) {
			t.Errorf("host %q in the file: %q %s", name, a.Verdict, a.Detail)
		}
	}
}

// What a record may hold: the registry's own words and the warden's times.
func TestExpectationsReading(t *testing.T) {
	out := expStatus(t, expNow-30, nil, allRows(
		expRow{signal: "west/unit/app", kind: "unit", state: "missing", since: expNow - 400},
		expRow{signal: "west/timer/night", kind: "timer", state: "missing", since: expNow - 400}, frontOK)...)
	// A finding is as old as the cycle says, not as the probe's clock does:
	// what a record holds must be true of the cycle it names.
	edge := expStatus(t, expNow-30, nil, allRows(expRow{signal: "west/unit/app", kind: "unit", state: "missing", since: expNow - 310}, nightOK, frontOK)...)
	if a := assessExpectations("west", edge, expEnv()); a.Verdict != crosswalk.VerdictPass {
		t.Errorf("280 s before the cycle's end, 310 before the probe, window 300: %q %s", a.Verdict, a.Detail)
	}
	a := assessExpectations("west", out, expEnv())
	r, ok := a.Reading.(*ExpectationsReading)
	if !ok {
		t.Fatalf("reading is %T", a.Reading)
	}
	if r.Host != "west" || !r.SeenAt.Equal(time.Unix(expNow-30, 0)) {
		t.Errorf("host %q, seen %s", r.Host, r.SeenAt)
	}
	want := []LastingFinding{{Signal: "west/unit/app", Kind: "unit", FirstSeen: time.Unix(expNow-400, 0).UTC(), Window: 5 * time.Minute,
		Absence: "the application is down and nobody can log in"}}
	if !slices.Equal(r.Lasting, want) {
		t.Errorf("lasting %+v, want %+v", r.Lasting, want)
	}
	if r.States["west/unit/app"] != "missing" || r.States["west/timer/night"] != "missing" || r.States["west/page/front"] != "present" || r.States["west/unit/later"] != "planned" {
		t.Errorf("states %v", r.States)
	}
	if !r.SinceKnown {
		t.Error("first-seen times were carried over, and the reading says they were not")
	}
}

// The states this probe knows are the warden's, all of them.
func TestWardenStatesAreTheWardens(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "cmd", "warden", "eval.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?m)^\tstate[A-Z][A-Za-z]* += "([a-z]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(found) < 9 {
		t.Fatalf("%d state constants found in cmd/warden/eval.go: this test reads its const block", len(found))
	}
	var theirs []string
	for _, m := range found {
		theirs = append(theirs, m[1])
	}
	var ours []string
	for s := range wardenStates {
		ours = append(ours, s)
	}
	slices.Sort(theirs)
	slices.Sort(ours)
	if !slices.Equal(theirs, ours) {
		t.Errorf("the warden's states are %v, this probe knows %v", theirs, ours)
	}
	// And the file is where the unit puts it.
	unit, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "deploy", "systemd", "unheaded-warden.service"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "StateDirectory=unheaded/warden\n") || wardenStatusFile != "/var/lib/unheaded/warden/status.json" {
		t.Errorf("the unit's state directory and %s do not agree", wardenStatusFile)
	}
	// The collector reads the file with no privilege: by the warden's group.
	// So the unit's account and group are the ones the probe asks for, the
	// directory lets the group in, and the file is written for the group.
	for _, line := range []string{"User=" + DefaultWardenAccount + "\n", "Group=" + DefaultWardenAccount + "\n", "StateDirectoryMode=0750\n"} {
		if !strings.Contains(string(unit), line) {
			t.Errorf("deploy/systemd/unheaded-warden.service has no line %q", strings.TrimSpace(line))
		}
	}
	out, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "cmd", "warden", "output.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `statefile.WriteFile(w.cfg.statusFile, append(raw, '\n'), 0o640)`) {
		t.Error("cmd/warden/output.go does not write the status file 0640: the collector's group could not read it, or everybody could")
	}
}

// Collect gives no record when the probe has no verdict, says why, and
// keeps the reading of a verdict for whoever records it.
func TestHostProbesTakeAnAssessment(t *testing.T) {
	src := crosswalk.Source{Kind: crosswalk.KindHostProbe, Ref: "west:expectations-present"}
	run := func(out string) (*HostProbes, []crosswalk.Record) {
		p := &HostProbes{Hostname: "west", Env: expEnv(), Now: func() time.Time { return time.Unix(expNow, 0) },
			Run: func(_ context.Context, _, script string) (string, error) {
				tag := regexp.MustCompile(`echo @@([0-9a-f]+) expectations-present`).FindStringSubmatch(script)
				if tag == nil {
					t.Fatalf("no section header in:\n%s", script)
				}
				return "@@" + tag[1] + " expectations-present\n" + out, nil
			}}
		recs, err := p.Collect(context.Background(), []crosswalk.Source{src})
		if err != nil {
			t.Fatal(err)
		}
		return p, recs
	}
	// The collector's settings reach the script that runs on the host.
	var script string
	withSettings := &HostProbes{Hostname: "west", Env: ProbeEnv{Expected: &ExpectedSignals{StatusFile: "/srv/warden/status.json", Account: "warden", Hosts: expEnv().Expected.Hosts}},
		Run: func(_ context.Context, _, s string) (string, error) { script = s; return "", nil }}
	if _, err := withSettings.Collect(context.Background(), []crosswalk.Source{src}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "f='/srv/warden/status.json'") || !strings.Contains(script, `"regular file "'warden'`) || strings.Contains(script, wardenStatusFile) {
		t.Errorf("the script does not ask for the collector's own path and account:\n%s", script)
	}
	p, recs := run(expStatus(t, expNow-30, nil, allRows(appOK, nightOK, frontOK)...))
	if len(recs) != 1 || recs[0].Verdict != crosswalk.VerdictPass || !strings.HasPrefix(recs[0].Detail, "west: 3 signals") {
		t.Fatalf("records %+v", recs)
	}
	if _, ok := p.Readings["west:expectations-present"].(*ExpectationsReading); !ok || len(p.NoVerdict) != 0 {
		t.Errorf("readings %v, no verdict %v", p.Readings, p.NoVerdict)
	}
	p, recs = run(expStatus(t, expNow-600, nil, allRows(appOK, nightOK, frontOK)...))
	if len(recs) != 0 {
		t.Errorf("a stale file gave a record: %+v", recs)
	}
	if len(p.NoVerdict) != 1 || !strings.Contains(p.NoVerdict[0], "west: expectations-present: ") || !strings.Contains(p.NoVerdict[0], "old") || len(p.Readings) != 0 {
		t.Errorf("no verdict %v, readings %v", p.NoVerdict, p.Readings)
	}
}

// Central only, and it asks for no privilege: the file is the warden's own,
// 0640, and the collector's account is in the warden's group.
func TestExpectationsProbeIsCentral(t *testing.T) {
	p, ok := Probes["expectations-present"]
	if !ok {
		t.Fatal("not registered")
	}
	if p.Baseline {
		t.Error("a Baseline probe: the host agent would judge a time-driven fact with no registry")
	}
	if p.Assess == nil || p.Judge == nil {
		t.Error("needs both: Assess for the collector, Judge for a caller with no settings")
	}
	if strings.Contains(p.Command, "UH_PRIV") || strings.Contains(p.Command, "sudo") {
		t.Errorf("the command asks for a privilege; the file is readable by the collector's group: %s", p.Command)
	}
	if !strings.Contains(p.Command, wardenStatusFile) || !strings.Contains(p.Command, DefaultWardenAccount) || p.CommandFor == nil {
		t.Errorf("command %s", p.Command)
	}
}

// A module that is switched off on the host is a choice of the host's, and
// the warden says so in the row: such rows are counted apart and are no
// finding. Off with no module named, with another's name, or on a row the
// registry gives no module is a row nobody looked at, as before.
func TestExpectationsModuleOff(t *testing.T) {
	env := expEnv()
	env.Expected.Hosts["west"]["west/unit/chat"] = ExpectedSignal{Kind: "unit", Window: 5 * time.Minute, Absence: "the chat does not answer and nobody can ask it anything", Judged: true, Module: "zhen"}
	env.Expected.Hosts["west"]["west/ready/chat"] = ExpectedSignal{Kind: "ready", Window: 5 * time.Minute, Absence: "the chat runs and says it cannot do its work", Judged: true, Module: "zhen"}
	chat := func(state, module string, since int64) []expRow {
		return append(allRows(appOK, nightOK, frontOK),
			expRow{signal: "west/unit/chat", kind: "unit", state: state, module: module, since: since},
			expRow{signal: "west/ready/chat", kind: "ready", state: state, module: module, since: since})
	}
	for name, c := range map[string]struct {
		rows    []expRow
		verdict crosswalk.Verdict
		want    []string
		not     []string
	}{
		"off, and the warden names the module": {chat("off", "zhen", 0), crosswalk.VerdictPass,
			[]string{"3 signals looked at", "2 off with their module (zhen)"}, []string{"not looked at"}},
		"on": {chat("present", "", 0), crosswalk.VerdictPass, []string{"5 signals looked at", "5 present"}, []string{" off "}},
		"a switch that cannot be read leaves the rows owed: unreadable": {chat("unknown", "", 0), crosswalk.VerdictPass,
			[]string{"2 could not be read"}, []string{" off "}},
		"a switch that cannot be read leaves the rows owed: missing past the window": {chat("missing", "", expNow-30-400), crosswalk.VerdictFail,
			[]string{"2 of 5 expected signals missing past their window", "west/unit/chat"}, nil},
		"off, and no module named (a warden from before the field)": {chat("off", "", 0), crosswalk.VerdictFail,
			[]string{"2 rows of the registry not looked at", "west/ready/chat, west/unit/chat"}, []string{"off with"}},
		"off, and another module named": {chat("off", "other", 0), crosswalk.VerdictFail, []string{"2 rows of the registry not looked at"}, nil},
		"off with a module, on a row the registry gives none": {append(allRows(expRow{signal: "west/unit/app", kind: "unit", state: "off", module: "zhen"}, nightOK, frontOK),
			expRow{signal: "west/unit/chat", kind: "unit", state: "present"}, expRow{signal: "west/ready/chat", kind: "ready", state: "present"}), crosswalk.VerdictFail,
			[]string{"1 row of the registry not looked at", "west/unit/app"}, nil},
		"a module named on a row that is not off": {chat("present", "zhen", 0), "", []string{"names a module and is not off"}, nil},
		"a module's name of no form":              {chat("off", "Zhen; rm -rf /", 0), "", []string{"is no module's name"}, []string{"rm -rf"}},
	} {
		a := assessExpectations("west", expStatus(t, expNow-30, nil, c.rows...), env)
		if a.Verdict != c.verdict {
			t.Errorf("%s: verdict %q, want %q (%s)", name, a.Verdict, c.verdict, a.Detail)
		}
		for _, w := range c.want {
			if !strings.Contains(a.Detail, w) {
				t.Errorf("%s: detail %q does not say %q", name, a.Detail, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(a.Detail, w) {
				t.Errorf("%s: detail %q says %q", name, a.Detail, w)
			}
		}
	}
}

// The probe's command, run by a real shell as an account with no privilege:
// it reads a regular file of the warden's account and nothing else, never
// waits for a file that is no file, and leaves the reasons on the host.
func TestExpectationsCommandReadsOnlyTheWardensOwnFile(t *testing.T) {
	for _, tool := range []string{"sed", "dd", "stat", "timeout", "mkfifo"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "status.json")
	type row struct {
		Signal string `json:"signal"`
		Kind   string `json:"kind"`
		State  string `json:"state"`
		Reason string `json:"reason,omitempty"`
		Since  int64  `json:"since,omitempty"`
		Module string `json:"module,omitempty"`
	}
	nasty := []string{
		`answered 503`,
		`a "quoted" word, and a \ backslash`,
		`","signal":"west/unit/forged","kind":"unit","state":"present"},{"signal":"x`,
		`ends in a backslash \`,
		"a tab\tand <html> & more",
		`"`,
	}
	doc := struct {
		Host  string `json:"host"`
		Ended int64  `json:"ended"`
		Found bool   `json:"state_found"`
		Rows  []row  `json:"rows"`
	}{Host: "west", Ended: 1766649970, Found: true}
	doc.Rows = append(doc.Rows, row{Signal: "west/unit/app", Kind: "unit", State: "present"},
		row{Signal: "west/unit/chat", Kind: "unit", State: "off", Reason: "the switch of module zhen is off", Module: "zhen"})
	for i, n := range nasty {
		doc.Rows = append(doc.Rows, row{Signal: fmt.Sprintf("west/unit/n%d", i), Kind: "unit", State: "missing", Reason: n, Since: 1766649000})
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(raw, '\n'), 0o640); err != nil {
		t.Fatal(err)
	}
	// run gives the command's output for a path and an account, and fails
	// the test when the command does not end by itself.
	run := func(path, account string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		started := time.Now()
		out, err := exec.CommandContext(ctx, "sh", "-c", "{ "+expectationsCommandFor(path, account)+"; } </dev/null 2>/dev/null").Output()
		if ctx.Err() != nil {
			t.Fatalf("the command on %s did not end in 20 s", path)
		}
		if err != nil {
			t.Fatalf("the command on %s: %v", path, err)
		}
		if d := time.Since(started); d > 5*time.Second {
			t.Errorf("the command on %s took %s: it waited for something", path, d)
		}
		return string(out)
	}

	// The warden's own file.
	out := run(file, me.Username)
	for _, n := range []string{"503", "quoted", "forged", "backslash", "html", "reason", "switch of module"} {
		if strings.Contains(out, n) {
			t.Errorf("the command's output still holds %q:\n%s", n, out)
		}
	}
	status, why := parseWardenStatus(out)
	if why != "" {
		t.Fatalf("the command's output does not read: %s\n%s", why, out)
	}
	if len(status.rows) != len(nasty)+2 {
		t.Errorf("%d rows, want %d", len(status.rows), len(nasty)+2)
	}
	for _, r := range status.rows {
		if r.signal == "west/unit/forged" {
			t.Error("a reason made a row")
		}
		if r.signal == "west/unit/chat" && r.module != "zhen" {
			t.Errorf("the module of the row that is off was not read: %+v", r)
		}
	}

	// What is no regular file of the warden's account is not opened at all,
	// and the probe says what stood there in words of its own.
	fifo := filepath.Join(dir, "fifo")
	if err := exec.Command("mkfifo", fifo).Run(); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ path, account, want string }{
		"a named pipe":              {fifo, me.Username, "is no regular file"},
		"a link to the file":        {link, me.Username, "is no regular file"},
		"a directory":               {sub, me.Username, "is no regular file"},
		"another account's file":    {file, "unheaded-nobody-such", "is not the warden's account's"},
		"no file":                   {filepath.Join(dir, "none.json"), me.Username, "no status file read"},
		"a path with a quote in it": {filepath.Join(dir, "it's"), me.Username, "no status file read"},
	} {
		out := run(c.path, c.account)
		if strings.Contains(out, "signal") {
			t.Errorf("%s: the command printed rows:\n%s", name, out)
		}
		a := assessExpectations("west", out, expEnv())
		if a.Verdict != "" || !strings.Contains(a.Detail, c.want) {
			t.Errorf("%s: %q %s\n%s", name, a.Verdict, a.Detail, out)
		}
	}
	// Between the look and the open the file may be changed for another. A
	// stat that says "the warden's own" of whatever stands there puts the
	// open to the proof by itself: it does not wait for a named pipe's writer
	// and does not follow a link.
	lying := t.TempDir()
	tool := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(lying, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { //nolint:gosec // a stub program of this test
			t.Fatal(err)
		}
	}
	tool("stat", "echo 'regular file "+me.Username+"'")
	path := os.Getenv("PATH")
	t.Setenv("PATH", lying+":"+path)
	for name, p := range map[string]string{"a named pipe": fifo, "a link": link, "a directory": sub} {
		if out := run(p, me.Username); strings.Contains(out, "signal") || !strings.HasPrefix(out, "now=") {
			t.Errorf("%s put there after the look was read:\n%s", name, out)
		}
	}
	if out := run(file, me.Username); !strings.Contains(out, "west/unit/app") {
		t.Errorf("the stub is not what stops the others: the file itself did not read:\n%s", out)
	}
	// A read that never ends is cut. The limit in the command is ten seconds;
	// one second here, with a dd that hangs.
	tool("dd", "sleep 60")
	whole := expectationsCommandFor(file, me.Username)
	limited := strings.Replace(whole, "timeout 10 dd ", "timeout 1 dd ", 1)
	if limited == whole {
		t.Fatalf("no limit of ten seconds on the read: %s", whole)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := time.Now()
	if err := exec.CommandContext(ctx, "sh", "-c", "{ "+limited+"; } </dev/null >/dev/null 2>&1").Run(); err != nil || time.Since(started) > 10*time.Second {
		t.Errorf("a read that hangs took %s: %v", time.Since(started), err)
	}
	t.Setenv("PATH", path)

	// What stat said is taken in stat's form alone.
	for _, said := range []string{"regular file x; <b>", "fifo", "a\nregular file me", "secret-9 words here And More"} {
		a := assessExpectations("west", fmt.Sprintf("now=%d\nfound=%s\n", expNow, said), expEnv())
		if a.Verdict != "" || !strings.Contains(a.Detail, "it was not opened") || strings.Contains(a.Detail, "<b>") || strings.Contains(a.Detail, "secret") {
			t.Errorf("stat said %q: %q %s", said, a.Verdict, a.Detail)
		}
	}
	// A file past the cap is cut by the command and refused by the reader.
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, append(bytes.Repeat([]byte(" "), wardenStatusBytes+4096), raw...), 0o640); err != nil {
		t.Fatal(err)
	}
	out = run(big, me.Username)
	if len(out) > wardenStatusBytes+70000 {
		t.Errorf("the command printed %d bytes of a file past the cap of %d", len(out), wardenStatusBytes)
	}
	if a := assessExpectations("west", out, expEnv()); a.Verdict != "" {
		t.Errorf("a file past the cap: %q %s", a.Verdict, a.Detail)
	}
	// The same refusal with no command in front of it: the reader's own bound.
	over := fmt.Sprintf("now=%d\n", expNow) + strings.Repeat(" ", wardenStatusBytes+1) + string(raw) + "\n"
	if a := assessExpectations("west", over, expEnv()); a.Verdict != "" || !strings.Contains(a.Detail, "larger than") {
		t.Errorf("more than the bound, handed to the reader: %q %s", a.Verdict, a.Detail)
	}
	// What the collector may set, and what it may not.
	if c := Probes["expectations-present"].CommandFor(ProbeEnv{Expected: &ExpectedSignals{StatusFile: "/srv/w/status.json", Account: "warden"}}); !strings.Contains(c, "'/srv/w/status.json'") || !strings.Contains(c, "'warden'") {
		t.Errorf("the settings are not in the command: %s", c)
	}
	if c := Probes["expectations-present"].CommandFor(ProbeEnv{}); c != Probes["expectations-present"].Command {
		t.Errorf("with no settings the command is not the default one: %s", c)
	}
}

// A signal the registry does not hold is the one text of the file that
// reaches a record: a reading carries a few of them and counts the rest, and
// for a signal the registry does hold the kind is the registry's.
func TestExpectationsUnknownSignalsAreBounded(t *testing.T) {
	rows := allRows(expRow{signal: "west/unit/app", kind: "timer", state: "missing", since: expNow - 30 - 400}, nightOK, frontOK)
	for i := 0; i < 25; i++ {
		rows = append(rows, expRow{signal: fmt.Sprintf("west/unit/Evil-Text.%02d", i), kind: "unit", state: "missing", since: expNow - 40})
	}
	a := assessExpectations("west", expStatus(t, expNow-30, nil, rows...), expEnv())
	r, ok := a.Reading.(*ExpectationsReading)
	if a.Verdict != crosswalk.VerdictFail || !ok {
		t.Fatalf("%q %s", a.Verdict, a.Detail)
	}
	known, unknown := 0, 0
	for _, l := range r.Lasting {
		if l.Signal == "west/unit/app" {
			known++
			if l.Kind != "unit" {
				t.Errorf("the kind of a signal the registry holds is the file's: %q", l.Kind)
			}
			continue
		}
		unknown++
	}
	if known != 1 || unknown != maxUnknownSignals || r.UnknownLeftOut != 25-maxUnknownSignals {
		t.Errorf("%d known, %d unknown carried, %d left out; want 1, %d, %d", known, unknown, r.UnknownLeftOut, maxUnknownSignals, 25-maxUnknownSignals)
	}
	if !strings.Contains(a.Detail, fmt.Sprintf("%d more that the registry does not hold are counted and not recorded", 25-maxUnknownSignals)) {
		t.Errorf("detail: %s", a.Detail)
	}
	if strings.Count(a.Detail, "Evil-Text") > maxUnknownSignals {
		t.Errorf("more than %d unknown signals are named: %s", maxUnknownSignals, a.Detail)
	}
}

// The clock the probe prints is the host's own, read a moment before the
// file: a cycle that ended after it is not believed beyond a few seconds,
// and no detail tells of a time below zero.
func TestExpectationsCycleAheadOfTheClock(t *testing.T) {
	if a := assessExpectations("west", expStatus(t, expNow+11, nil, allRows(appOK, nightOK, frontOK)...), expEnv()); a.Verdict != "" || !strings.Contains(a.Detail, "time to come") {
		t.Errorf("a cycle 11 s ahead: %q %s", a.Verdict, a.Detail)
	}
	a := assessExpectations("west", expStatus(t, expNow+5, nil, allRows(appOK, nightOK, frontOK)...), expEnv())
	if a.Verdict != crosswalk.VerdictPass || strings.Contains(a.Detail, "-") || !strings.Contains(a.Detail, "cycle ended 0s before") {
		t.Errorf("a cycle 5 s ahead: %q %s", a.Verdict, a.Detail)
	}
}

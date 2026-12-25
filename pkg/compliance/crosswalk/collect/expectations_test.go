// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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

// The probe's command, run by a real shell on a status file as the warden
// writes it: the reasons stay on the host, whatever they hold.
func TestExpectationsCommandCutsTheReasons(t *testing.T) {
	if _, err := exec.LookPath("sed"); err != nil {
		t.Skip("no sed")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "status.json")
	type row struct {
		Signal string `json:"signal"`
		Kind   string `json:"kind"`
		State  string `json:"state"`
		Reason string `json:"reason,omitempty"`
		Since  int64  `json:"since,omitempty"`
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
	doc.Rows = append(doc.Rows, row{Signal: "west/unit/app", Kind: "unit", State: "present"})
	for i, n := range nasty {
		doc.Rows = append(doc.Rows, row{Signal: fmt.Sprintf("west/unit/n%d", i), Kind: "unit", State: "missing", Reason: n, Since: 1766649000})
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "UH_PRIV=\n" + strings.ReplaceAll(Probes["expectations-present"].Command, wardenStatusFile, file)
	out, err := exec.CommandContext(context.Background(), "sh", "-c", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"503", "quoted", "forged", "backslash", "html", "reason"} {
		if strings.Contains(string(out), n) {
			t.Errorf("the command's output still holds %q:\n%s", n, out)
		}
	}
	status, why := parseWardenStatus(string(out))
	if why != "" {
		t.Fatalf("the command's output does not read: %s\n%s", why, out)
	}
	if len(status.rows) != len(nasty)+1 {
		t.Errorf("%d rows, want %d", len(status.rows), len(nasty)+1)
	}
	for _, r := range status.rows {
		if r.signal == "west/unit/forged" {
			t.Error("a reason made a row")
		}
	}
	// No file: a clock and nothing else.
	gone := "UH_PRIV=\n" + strings.ReplaceAll(Probes["expectations-present"].Command, wardenStatusFile, filepath.Join(dir, "none.json"))
	out, _ = exec.CommandContext(context.Background(), "sh", "-c", "{ "+gone+"; } 2>/dev/null").Output()
	if a := assessExpectations("west", string(out), expEnv()); a.Verdict != "" || !strings.Contains(a.Detail, "no status file read") {
		t.Errorf("no file: %q %s\n%s", a.Verdict, a.Detail, out)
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

// Central only, and it asks for the privilege: the file is the warden's own.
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
	if !strings.Contains(p.Command, "$UH_PRIV") || !strings.Contains(p.Command, wardenStatusFile) {
		t.Errorf("command %s", p.Command)
	}
}

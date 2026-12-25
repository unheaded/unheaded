// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// huginn's own check of a textfile line (cmd/huginn/textfile.go). The three
// patterns are copied, and TestHuginnsPatternsAreTheseStill holds the copy
// to the original.
const (
	huginnSample  = `^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{[^{}]*\})?[ \t]+([-+]?([0-9]*\.?[0-9]+([eE][-+]?[0-9]+)?|Inf|NaN))$`
	huginnComment = `^# (HELP|TYPE) [a-zA-Z_:][a-zA-Z0-9_:]*( .*)?$`
	huginnLabel   = `^[a-zA-Z_][a-zA-Z0-9_]*="([^"\\]|\\.)*"$`
)

func TestHuginnsPatternsAreTheseStill(t *testing.T) {
	src, err := os.ReadFile("../huginn/textfile.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{huginnSample, huginnComment, huginnLabel} {
		if !strings.Contains(string(src), "`"+p+"`") {
			t.Errorf("cmd/huginn/textfile.go no longer holds %s: copy its patterns here again", p)
		}
	}
	if !strings.Contains(string(src), "textfileMaxBytes = 64 << 10") {
		t.Error("huginn's bound of a textfile is no longer 64 KiB: --max-out-bytes has its default from it")
	}
}

// huginnTakes reports the first line of a textfile that huginn would drop.
func huginnTakes(text string) (ok bool, line string) {
	sample, comment, label := regexp.MustCompile(huginnSample), regexp.MustCompile(huginnComment), regexp.MustCompile(huginnLabel)
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if strings.HasPrefix(l, "#") {
			if !comment.MatchString(l) {
				return false, l
			}
			continue
		}
		m := sample.FindStringSubmatch(l)
		if m == nil {
			return false, l
		}
		if labels := strings.Trim(m[2], "{}"); labels != "" {
			for _, p := range strings.Split(labels, ",") {
				if !label.MatchString(p) {
					return false, l
				}
			}
		}
	}
	return true, ""
}

// Step 95: warden.prom is replaced atomically and holds the three series;
// every label value comes from the registry and passes huginn's check;
// status.json is 0640.
func TestWardenPromAndStatusFile(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	s.answer(503, "x\"} 1\nunheaded_expectation_missing{signal=\"injected\"} 0\n# \\")
	h.start(unitRow("app", "enabled")+unitRow("down", "enabled")+unitRow("chat", "manual")+readyRow("dash", s.URL, "")+
		row("series", "s", "match: s\nform: present\nmax_silence: 1h\nproduced_by: x")+
		row("unit", "later", "match: later.service\nboot: enabled\nstatus: \"planned: some day soon\""), "--not-ready-after", "1")
	h.units["app.service"], h.units["down.service"], h.units["chat.service"] = running, crashed, stopped
	h.write("textfile/warden.prom", "an older cycle\n", time.Hour)
	h.tick(7 * time.Second)
	h.finish()
	raw, err := os.ReadFile(h.path("textfile/warden.prom"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if ok, line := huginnTakes(text); !ok {
		t.Errorf("huginn would drop this line of warden.prom: %q", line)
	}
	for _, want := range []string{
		`unheaded_expectation_missing{signal="west/unit/app",kind="unit"} 0`,
		`unheaded_expectation_missing{signal="west/unit/down",kind="unit"} 1`,
		`unheaded_expectation_missing{signal="west/unit/chat",kind="unit"} 0`,
		`unheaded_expectation_missing{signal="west/ready/dash",kind="ready"} 1`,
		`unheaded_warden_signals{state="present"} 1`,
		`unheaded_warden_signals{state="missing"} 2`,
		`unheaded_warden_signals{state="manual"} 1`,
		`unheaded_warden_signals{state="unknown"} 1`, // the relay's source: no relay answers on the test host
		`unheaded_warden_signals{state="planned"} 1`,
		`unheaded_warden_signals{state="elsewhere"} 2`, // the series row, and the journal source a rule judges
		`unheaded_warden_signals{state="gap"} 1`,
		fmt.Sprintf("unheaded_warden_last_cycle_timestamp_seconds %d", h.now.Unix()),
		"unheaded_warden_textfile_rows_left_out 0",
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("warden.prom has no line %s", want)
		}
	}
	// Rows the warden does not look at have no line: nothing is claimed of them.
	for _, not := range []string{"west/series/s", "west/unit/later", "injected", "wotan", "exit-code", "503"} {
		if strings.Contains(text, not) {
			t.Errorf("warden.prom holds %q", not)
		}
	}
	// Every label value is a signal of the registry, a kind, or a state word.
	for _, m := range regexp.MustCompile(`(\w+)="([^"]*)"`).FindAllStringSubmatch(text, -1) {
		_, isRow := h.w.file.Row(m[2])
		switch {
		case m[1] == "signal" && isRow, m[1] == "kind" && expectations.ValidSignal("west/"+m[2]+"/x"), m[1] == "state" && strings.Contains(strings.Join(states, " "), m[2]):
		default:
			t.Errorf("a label that is not the registry's: %s", m[0])
		}
	}
	info, _ := os.Stat(h.path("textfile/warden.prom"))
	if info.Mode().Perm() != 0o644 {
		t.Errorf("warden.prom is %v, want 0644 like its neighbours", info.Mode())
	}
	left, _ := os.ReadDir(h.path("textfile"))
	for _, e := range left {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("a temporary file was left in the textfile directory: %s", e.Name())
		}
	}

	info, err = os.Stat(h.path("state/status.json"))
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("status.json: %v %v, want 0640", err, info.Mode())
	}
	raw, _ = os.ReadFile(h.path("state/status.json"))
	var snap snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("status.json: %v", err)
	}
	if snap.Host != "west" || snap.BootID != h.boot || snap.Ended != h.now.Unix() || len(snap.Rows) != len(h.w.plan) || snap.Counts[stateMissing] != 2 {
		t.Errorf("status.json: %+v", snap)
	}
	for _, o := range snap.Rows {
		if !reducedOnly.MatchString(o.Reason) || len(o.Reason) > maxReason {
			t.Errorf("status.json carries a reason that was not reduced: %q", o.Reason)
		}
		if o.Signal == "west/unit/down" && (o.State != stateMissing || o.Since != h.now.Unix() || !strings.Contains(o.Reason, "failed")) {
			t.Errorf("the missing unit in status.json: %+v", o)
		}
	}
	// The journal: one line of JSON a finding, and what a service said is in
	// it reduced, as everywhere.
	lines := strings.Split(strings.TrimSpace(h.logs.String()), "\n")
	if len(lines) != 2 {
		t.Errorf("%d lines in the journal for two findings:\n%s", len(lines), h.logs.String())
	}
	for _, l := range lines {
		var line struct{ Signal, Kind, Reason, Message string }
		if err := json.Unmarshal([]byte(l), &line); err != nil || line.Message != "finding opened" || !reducedOnly.MatchString(line.Reason) || line.Reason == "" {
			t.Errorf("a journal line that is not one finding, reduced: %v %q", err, l)
		}
	}
}

// A textfile that cannot be replaced leaves the old one: the last-cycle time
// stands still, and that is what a rule sees.
func TestWardenPromIsReplacedWholeOrNotAtAll(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled"))
	h.units["app.service"] = running
	h.finish()
	before, _ := os.ReadFile(h.path("textfile/warden.prom"))
	h.tick(time.Minute)
	h.w.cfg.textfileDir = h.path("textfile/gone")
	if err := h.w.finish(h.w.cycle(t.Context())); err == nil {
		t.Fatal("a textfile that could not be written gave no error")
	}
	after, _ := os.ReadFile(h.path("textfile/warden.prom"))
	if string(before) != string(after) || len(before) == 0 {
		t.Error("the old textfile did not stand")
	}
}

// huginn forwards 64 KiB of a file. A host with more rows than fit keeps its
// counts whole and its missing rows first, and says how many have no line.
func TestWardenPromIsBounded(t *testing.T) {
	s := snapshot{Host: "west", Ended: t0, Counts: map[string]int{statePresent: 1500, stateMissing: 500}}
	for i := range 2000 {
		o := outcome{Signal: fmt.Sprintf("west/unit/a-unit-with-a-rather-long-name-%04d", i), Kind: "unit", State: statePresent}
		if i%4 == 3 {
			o.State, o.Since = stateMissing, t0
		}
		s.Rows = append(s.Rows, o)
	}
	const limit = 61440
	text := string(renderProm(s, limit))
	if len(text) > limit {
		t.Fatalf("%d bytes, more than the bound %d", len(text), limit)
	}
	if ok, line := huginnTakes(text); !ok {
		t.Errorf("huginn would drop %q", line)
	}
	ones, zeros := strings.Count(text, "kind=\"unit\"} 1\n"), strings.Count(text, "kind=\"unit\"} 0\n")
	var left int
	if _, err := fmt.Sscanf(text[strings.LastIndex(text, "unheaded_warden_textfile_rows_left_out "):], "unheaded_warden_textfile_rows_left_out %d", &left); err != nil {
		t.Fatal(err)
	}
	if ones != 500 || zeros == 0 || left != 2000-ones-zeros || left == 0 {
		t.Errorf("%d missing lines, %d others, %d left out: want all 500 missing first, and the rest counted", ones, zeros, left)
	}
	if !strings.Contains(text, `unheaded_warden_signals{state="missing"} 500`) || !strings.Contains(text, fmt.Sprintf("unheaded_warden_last_cycle_timestamp_seconds %d", t0)) {
		t.Error("the counts or the last-cycle time were cut")
	}
	// A signal that is none never becomes a label, whatever made it.
	bad := snapshot{Counts: map[string]int{}, Rows: []outcome{{Signal: "west/unit/x\"} 1\nfake 1", Kind: "unit", State: stateMissing}, {Signal: "west/unit/ok", Kind: "no kind", State: stateMissing}}}
	if text := string(renderProm(bad, limit)); strings.Contains(text, "fake") || strings.Contains(text, "no kind") || !strings.Contains(text, "rows_left_out 2") {
		t.Errorf("a malformed signal or kind was written:\n%s", text)
	}
}

// What a cycle found, as the host will tell the mailers: the counts add up,
// what waits is named, and the longest missing come first. Phase 6 sends it.
func TestSnapshotAsABeat(t *testing.T) {
	h := newHost(t)
	rows := unitRow("chat", "manual") + row("unit", "later", "match: later.service\nboot: enabled\nstatus: \"planned: some day soon\"")
	for i := range 60 {
		rows += unitRow(fmt.Sprintf("u%02d", i), "enabled")
	}
	h.start(rows)
	h.units["chat.service"] = stopped
	h.units["u07.service"] = running
	h.cycle() // u07 alone is present; 59 are missing since now
	first := h.now.Unix()
	h.tick(time.Hour)
	h.units["u07.service"] = crashed
	snap := h.w.cycle(t.Context())
	b := snap.beat(1, expectations.AlertPath{State: expectations.PathUnknown})
	if _, err := b.Encode(); err != nil {
		t.Fatalf("the beat of a cycle does not hold: %v", err)
	}
	if b.Host != "west" || b.BootID != h.boot || b.Checked != 62 || b.Missing != 60 || b.Waiting != 1 || b.Unknown != 1 /* the relay of the test host does not answer */ {
		t.Errorf("counts: %+v", b)
	}
	if len(b.Findings) != expectations.MaxBeatFindings || len(b.Manual) != 1 || b.Manual[0] != "west/unit/chat" {
		t.Errorf("%d findings and manual %v", len(b.Findings), b.Manual)
	}
	for _, f := range b.Findings {
		if f.Since != first || f.Signal == "west/unit/u07" {
			t.Errorf("the longest missing do not come first: %+v", f)
		}
	}
}

// --dry-run's table names every row with one of the states.
func TestPrintSnapshot(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled") + unitRow("down", "enabled"))
	h.units["app.service"] = running
	var b strings.Builder
	printSnapshot(&b, h.w.cycle(t.Context()))
	for _, want := range []string{`(?m)^present\s+west/unit/app`, `(?m)^missing\s+west/unit/down\s+0m ago\s+not installed`, `(?m)^gap\s+pihole/log-source/web`, `(?m)^west: 5 rows, 3 checked: present 1, missing 1, unknown 1, manual 0, planned 0, waived 0, gap 1, off 0, elsewhere 1$`} {
		if !regexp.MustCompile(want).MatchString(b.String()) {
			t.Errorf("no line %s in:\n%s", want, b.String())
		}
	}
}

// sent keeps the beats a warden hands over.
type sent struct{ beats []expectations.Beat }

func (s *sent) Send(b expectations.Beat) error {
	s.beats = append(s.beats, b)
	return nil
}

// The sender, when Phase 6 puts one behind the interface, gets one beat a
// finished cycle, numbered from 1, also for a cycle that could not be
// written down; with none, nothing is called.
func TestEveryFinishedCycleIsHandedToTheSender(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled"))
	h.units["app.service"] = running
	h.finish() // no sender: nothing to call, nothing to crash
	out := &sent{}
	h.w.beats = out
	h.finish()
	h.w.cfg.stateDir = h.path("state/gone")
	_ = h.w.finish(h.w.cycle(t.Context()))
	if len(out.beats) != 2 || out.beats[0].Sequence != 1 || out.beats[1].Sequence != 2 || out.beats[1].Checked != 2 || out.beats[1].Host != "west" {
		t.Fatalf("beats handed over: %+v", out.beats)
	}
	for _, b := range out.beats {
		if _, err := b.Encode(); err != nil {
			t.Errorf("a beat that does not hold: %v", err)
		}
	}
}

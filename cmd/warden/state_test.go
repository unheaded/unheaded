// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// restart is what a restart of the unit does: a new warden over the same
// directories, which takes up the state file and nothing else.
func (h *host) restart(rows string, more ...string) {
	h.t.Helper()
	h.start(rows, more...)
	h.w.restore()
}

// finish is a cycle as the running warden does it: looked at, then written.
func (h *host) finish() map[string]outcome {
	h.t.Helper()
	snap := h.w.cycle(h.t.Context())
	if err := h.w.finish(snap); err != nil {
		h.t.Fatalf("the cycle could not be written down: %v", err)
	}
	out := map[string]outcome{}
	for _, o := range snap.Rows {
		out[o.Signal] = o
	}
	return out
}

// Step 95: a finding keeps its first-seen time across cycles and across a
// restart; it clears after two good cycles; the journal gets one line when
// it opens and one when it clears, none per cycle.
func TestFindingKeepsItsFirstSeenTimeAndClearsAfterTwoGoodCycles(t *testing.T) {
	h := newHost(t)
	rows := unitRow("app", "enabled") + unitRow("fine", "enabled")
	h.restart(rows)
	h.units["app.service"], h.units["fine.service"] = crashed, running
	opened := h.now.Unix()
	h.want(h.finish(), "west/unit/app", stateMissing)
	for range 5 {
		h.tick(time.Minute)
		if o := h.finish()["west/unit/app"]; o.State != stateMissing || o.Since != opened {
			t.Fatalf("a later cycle: %+v, want missing since %d", o, opened)
		}
	}
	h.restart(rows)
	h.tick(time.Minute)
	if o := h.finish()["west/unit/app"]; o.State != stateMissing || o.Since != opened {
		t.Errorf("after a restart: %+v, want missing since %d", o, opened)
	}
	if n := strings.Count(h.logs.String(), "finding opened"); n != 1 {
		t.Errorf("%d lines for one finding over seven cycles and a restart, want 1:\n%s", n, h.logs.String())
	}
	if !strings.Contains(h.logs.String(), `"signal":"west/unit/app"`) || !strings.Contains(h.logs.String(), `"kind":"unit"`) {
		t.Errorf("the line does not name the signal and its kind:\n%s", h.logs.String())
	}

	// One good look is not a recovery.
	h.units["app.service"] = running
	h.tick(time.Minute)
	if o := h.finish()["west/unit/app"]; o.State != stateMissing || o.Since != opened {
		t.Errorf("after one good cycle: %+v, want still missing", o)
	}
	h.units["app.service"] = crashed
	h.tick(time.Minute)
	h.finish()
	h.units["app.service"] = running
	h.tick(time.Minute)
	if o := h.finish()["west/unit/app"]; o.State != stateMissing || o.Since != opened {
		t.Errorf("one good, one bad, one good: %+v, want still missing since the first time", o)
	}
	if strings.Contains(h.logs.String(), "finding cleared") {
		t.Errorf("cleared before two good cycles in a row:\n%s", h.logs.String())
	}
	h.tick(time.Minute)
	if o := h.finish()["west/unit/app"]; o.State != statePresent || o.Since != 0 {
		t.Errorf("after two good cycles: %+v, want present", o)
	}
	h.tick(time.Minute)
	h.finish()
	if open, clear := strings.Count(h.logs.String(), "finding opened"), strings.Count(h.logs.String(), "finding cleared"); open != 1 || clear != 1 {
		t.Errorf("%d opened and %d cleared lines, want one of each:\n%s", open, clear, h.logs.String())
	}
	// Besides them, one line of the first start, which found no state.
	if n := strings.Count(h.logs.String(), "\n"); n != 3 || strings.Count(h.logs.String(), "no state file") != 1 {
		t.Errorf("%d lines in the journal for a first start and one finding that came and went, want 3:\n%s", n, h.logs.String())
	}
	// A new finding after that is a new one, with a new time.
	h.units["app.service"] = crashed
	h.tick(time.Minute)
	if o := h.finish()["west/unit/app"]; o.Since != h.now.Unix() {
		t.Errorf("a second finding: since %d, want now", o.Since)
	}
}

// A unit that was missing and is now stopped cleanly by a person waits for a
// hand: that closes the finding like a good cycle.
func TestWaitingForAHandClosesAFinding(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("chat", "manual"))
	h.units["chat.service"] = crashed
	h.want(h.cycle(), "west/unit/chat", stateMissing)
	h.units["chat.service"] = stopped // systemctl reset-failed
	h.cycle()
	h.want(h.cycle(), "west/unit/chat", stateManual)
}

// The /ready streak survives a restart too: a warden that is restarted every
// two minutes must still find a service that is not ready.
func TestStreakSurvivesARestart(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	s.answer(503, "")
	rows := readyRow("dash", s.URL, "")
	h.restart(rows)
	h.want(h.finish(), "west/ready/dash", stateUnknown, "1 of 3")
	h.restart(rows)
	h.want(h.finish(), "west/ready/dash", stateUnknown, "2 of 3")
	h.restart(rows)
	h.want(h.finish(), "west/ready/dash", stateMissing)
}

// The state file is the warden's memory, and somebody else's file is not.
// One that is torn, from another host, of another schema or from a time to
// come is refused whole, put aside, and said: in the journal and on the
// textfile.
func TestStateFileIsRefusedNotTrusted(t *testing.T) {
	good := func(h *host) stateDoc {
		return stateDoc{Schema: stateSchema, Host: "west", Written: h.now.Unix() - 60, Signals: map[string]*record{"west/unit/app": {Since: h.now.Unix() - 3600}}}
	}
	for name, c := range map[string]struct {
		change func(h *host, d *stateDoc) string // returns raw text to write in place of d, or ""
		words  string
	}{
		"torn":                  {func(h *host, d *stateDoc) string { b, _ := json.Marshal(d); return string(b[:len(b)/2]) }, "not whole"},
		"empty":                 {func(*host, *stateDoc) string { return " " }, "not whole"},
		"another host":          {func(_ *host, d *stateDoc) string { d.Host = "east"; return "" }, "another host"},
		"another schema":        {func(_ *host, d *stateDoc) string { d.Schema = "unheaded.warden.state/v0"; return "" }, "schema"},
		"written in the future": {func(h *host, d *stateDoc) string { d.Written = h.now.Unix() + 3600; return "" }, "in time to come"},
		"a finding from the future": {func(h *host, d *stateDoc) string {
			d.Signals["west/unit/app"].Since = h.now.Unix() + 3600
			return ""
		}, "a time that is none"},
		"a negative time": {func(_ *host, d *stateDoc) string { d.Signals["west/unit/app"].Since = -5; return "" }, "a time that is none"},
		"an empty record": {func(_ *host, d *stateDoc) string { d.Signals["west/unit/x"] = nil; return "" }, "a record is empty"},
		"an unknown field": {func(h *host, d *stateDoc) string {
			b, _ := json.Marshal(d)
			return strings.Replace(string(b), `{"schema"`, `{"trust":true,"schema"`, 1)
		}, "not whole"},
		"two documents": {func(h *host, d *stateDoc) string { b, _ := json.Marshal(d); return string(b) + string(b) }, "something follows"},
		"too large":     {func(*host, *stateDoc) string { return `{"schema":"` + strings.Repeat("x", maxState) + `"}` }, "larger than its bound"},
	} {
		h := newHost(t)
		d := good(h)
		raw := c.change(h, &d)
		if raw == "" {
			b, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			raw = string(b)
		}
		h.write("state/state.json", raw, time.Minute)
		h.restart(unitRow("app", "enabled"))
		if len(h.w.records) != 0 || !h.w.stateRefused {
			t.Errorf("%s: trusted: %d records, refused %v", name, len(h.w.records), h.w.stateRefused)
		}
		if !strings.Contains(h.logs.String(), "state file refused") || !strings.Contains(h.logs.String(), c.words) {
			t.Errorf("%s: the journal does not say %q:\n%s", name, c.words, h.logs.String())
		}
		if _, err := os.Stat(h.path("state/state.json.refused")); err != nil {
			t.Errorf("%s: the refused file was not put aside: %v", name, err)
		}
		h.units["app.service"] = crashed
		rows := h.finish()
		if rows["west/unit/app"].Since != h.now.Unix() {
			t.Errorf("%s: a time of the refused file was used: since %d", name, rows["west/unit/app"].Since)
		}
		prom, _ := os.ReadFile(h.path("textfile/warden.prom"))
		if !strings.Contains(string(prom), "unheaded_warden_state_refused 1\n") {
			t.Errorf("%s: the textfile does not say that the state was refused", name)
		}
		// The next start reads the warden's own new file and is content.
		h.restart(unitRow("app", "enabled"))
		if h.w.stateRefused || h.w.records["west/unit/app"] == nil {
			t.Errorf("%s: the file the warden wrote itself was refused at the next start", name)
		}
	}
	// A good file is taken, and the textfile says 0.
	h := newHost(t)
	b, _ := json.Marshal(good(h))
	h.write("state/state.json", string(b), time.Minute)
	h.restart(unitRow("app", "enabled"))
	h.units["app.service"] = crashed
	if o := h.finish()["west/unit/app"]; h.w.stateRefused || o.Since != h.now.Unix()-3600 {
		t.Errorf("a good state file: refused %v, since %d", h.w.stateRefused, o.Since)
	}
	prom, _ := os.ReadFile(h.path("textfile/warden.prom"))
	if !strings.Contains(string(prom), "unheaded_warden_state_refused 0\n") {
		t.Error("the textfile does not say that the state was taken")
	}
	// No file at all is a first start, not a refusal.
	h = newHost(t)
	h.restart(unitRow("app", "enabled"))
	if h.w.stateRefused || h.w.stateFound || strings.Contains(h.logs.String(), "refused") {
		t.Errorf("a first start: refused %v, found %v, journal %q", h.w.stateRefused, h.w.stateFound, h.logs.String())
	}
}

// The state file is written whole or not at all, is the warden's alone, and
// holds a record for a row of the plan only: it cannot grow past the plan.
func TestStateFileIsAtomicBoundedAndPrivate(t *testing.T) {
	h := newHost(t)
	b, _ := json.Marshal(stateDoc{Schema: stateSchema, Host: "west", Written: h.now.Unix() - 60, Signals: map[string]*record{
		"west/unit/app":       {Since: h.now.Unix() - 3600},
		"west/unit/long-gone": {Since: h.now.Unix() - 7200},
		"west/series/s":       {Since: h.now.Unix() - 7200}, // a row the warden does not judge
	}})
	h.write("state/state.json", string(b), time.Minute)
	rows := unitRow("app", "enabled") + row("series", "s", "match: s\nform: present\nmax_silence: 1h\nproduced_by: x")
	h.restart(rows)
	if len(h.w.records) != 1 || h.w.records["west/unit/app"] == nil {
		t.Errorf("records taken up: %v, want the one row of the plan that is judged", h.w.records)
	}
	h.units["app.service"] = crashed
	h.finish()
	info, err := os.Stat(h.path("state/state.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state.json: %v %v, want 0600", err, info.Mode())
	}
	raw, _ := os.ReadFile(h.path("state/state.json"))
	var d stateDoc
	// Two rows are judged: the unit, and the relay's source of the test's sources.
	if err := json.Unmarshal(raw, &d); err != nil || len(d.Signals) != 2 || d.Signals["west/unit/app"] == nil || d.Signals["pihole/log-source/dns"] == nil || d.Host != "west" || d.Written != h.now.Unix() {
		t.Errorf("state.json after a cycle: %v %s", err, raw)
	}
	left, _ := os.ReadDir(h.path("state"))
	for _, e := range left {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("a temporary file was left behind: %s", e.Name())
		}
	}
	// A directory that cannot be written is an error of the cycle, said once
	// when it begins and once when it ends.
	h.logs.Reset()
	h.w.cfg.stateDir = h.path("state/gone")
	for range 3 {
		if err := h.w.finish(h.w.cycle(t.Context())); err == nil {
			t.Fatal("a state that could not be written gave no error")
		}
	}
	h.w.cfg.stateDir = h.path("state")
	if err := h.w.finish(h.w.cycle(t.Context())); err != nil {
		t.Fatal(err)
	}
	if bad, good := strings.Count(h.logs.String(), "could not be written down"), strings.Count(h.logs.String(), "written down again"); bad != 1 || good != 1 {
		t.Errorf("%d and %d lines for three failed cycles and one good, want one of each:\n%s", bad, good, h.logs.String())
	}
}

// Whatever an evaluator hands over as its reason, the journal and the status
// file get it reduced: settle and the cycle are the two ways out.
func TestReasonsAreReducedOnTheWayOut(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled") + row("unit", "later", "match: later.service\nboot: enabled\nstatus: \"planned: Wait for the NEW host; see ADR-150 (answer 3)\""))
	r, _ := h.w.file.Row("west/unit/app")
	hostile := "Bad\"} 1\nforged_line 1 \x1b[31m <b>" + strings.Repeat("long ", 100)
	state, reason, since := h.w.settle(r, &record{}, verdict{stateMissing, hostile}, t0)
	if state != stateMissing || since != t0 || !reducedOnly.MatchString(reason) || len(reason) > maxReason || !strings.HasPrefix(reason, "bad 1 forged_line 1") {
		t.Errorf("settle gave %q", reason)
	}
	var line struct{ Reason string }
	if err := json.Unmarshal(h.logs.Bytes(), &line); err != nil || line.Reason != reason {
		t.Errorf("the journal line: %v %s", err, h.logs.String())
	}
	for _, o := range h.w.cycle(t.Context()).Rows {
		if !reducedOnly.MatchString(o.Reason) {
			t.Errorf("%s: the reason %q left the cycle unreduced", o.Signal, o.Reason)
		}
		if o.Signal == "west/unit/later" && o.Reason != "wait for the new host see adr-150 answer 3" {
			t.Errorf("a planned row's reason: %q", o.Reason)
		}
	}
}

// A warden that is told to stop in the middle of a cycle judges nothing and
// writes nothing: a request that was cancelled says nothing about the host,
// and must not open a finding for every page on the way down.
func TestStoppedInTheMiddleOfACycleNothingIsWritten(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	rows := unitRow("app", "enabled") + pageRow("dash", s.URL, "") + readyRow("dash", s.URL, "")
	h.restart(rows)
	h.units["app.service"] = running
	h.finish()
	before, _ := os.ReadFile(h.path("state/state.json"))
	h.logs.Reset()

	ctx, cancel := context.WithCancel(t.Context())
	fake := h.w.systemctl
	h.w.systemctl = func(c context.Context, argv []string) ([]byte, error) {
		cancel() // SIGTERM arrives while the cycle reads
		return fake(c, argv)
	}
	h.tick(time.Minute)
	snap := h.w.cycle(ctx)
	if !snap.aborted || len(snap.Rows) != 0 {
		t.Errorf("the cycle went on after the stop: aborted %v, %d rows", snap.aborted, len(snap.Rows))
	}
	if h.logs.Len() != 0 {
		t.Errorf("a stop opened findings:\n%s", h.logs.String())
	}
	if rec := h.w.records["west/ready/dash"]; rec == nil || rec.Streak != 0 || h.w.records["west/page/dash"].Since != 0 {
		t.Errorf("a stop left its mark on the records: %+v", rec)
	}
	// Through the loop: it stops with nothing new on disk.
	h.w.cfg.once = true
	stopped, stop := context.WithCancel(t.Context())
	h.w.systemctl = func(c context.Context, argv []string) ([]byte, error) {
		stop()
		return fake(c, argv)
	}
	if code := h.w.run(stopped, io.Discard); code != 1 {
		t.Errorf("exit %d for a cycle that was cut short, want 1", code)
	}
	after, _ := os.ReadFile(h.path("state/state.json"))
	if string(before) != string(after) {
		t.Error("the state file changed in a cycle that was cut short")
	}
	// A cycle that merely ran out of its own time is judged: slowness is a finding.
	slow, done := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer done()
	h.w.systemctl = fake
	if snap := h.w.cycle(slow); snap.aborted || len(snap.Rows) == 0 {
		t.Error("a cycle past its budget was thrown away")
	}
}

// A state larger than the next start would read is not written: the file
// that can be read stays.
func TestAStateNobodyCouldReadIsNotWritten(t *testing.T) {
	dir := t.TempDir()
	if err := saveState(dir, "west", t0, map[string]*record{"west/unit/app": {Since: t0}}); err != nil {
		t.Fatal(err)
	}
	if err := saveState(dir, "west", t0, map[string]*record{strings.Repeat("x", maxState): {}}); err == nil {
		t.Error("written")
	}
	plan := []item{{row: expectations.Row{Signal: "west/unit/app"}, via: viaUnit}}
	if records, _, why := loadState(dir, "west", t0, time.Minute, plan); why != "" || records["west/unit/app"] == nil {
		t.Errorf("the state that was there: %q %+v", why, records)
	}
}

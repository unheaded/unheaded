// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

// Step 90, 1: active is present; anything else is missing, with the state as
// the reason.
func TestUnitActiveIsPresentAndAnythingElseMissing(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled") + unitRow("down", "enabled") + unitRow("starting", "enabled") + unitRow("gone", "enabled") + unitRow("slice", "enabled"))
	h.units["app.service"] = running
	h.units["down.service"] = crashed
	h.units["starting.service"] = fakeUnit{load: "loaded", active: "activating", sub: "auto-restart", file: "enabled", result: "exit-code"}
	h.units["slice.service"] = fakeUnit{load: "loaded", active: "active", sub: "active", file: "static", result: "success", requiredBy: "app.service"}
	rows := h.cycle()
	h.want(rows, "west/unit/app", statePresent)
	h.want(rows, "west/unit/down", stateMissing, "failed", "exit-code")
	h.want(rows, "west/unit/starting", stateMissing, "activating auto-restart")
	h.want(rows, "west/unit/gone", stateMissing, "not installed", "not-found")
	h.want(rows, "west/unit/slice", statePresent) // nothing to enable: a static unit comes back with what requires it
}

// Step 90, 2, case (g): a unit that runs and is not enabled will not come
// back after a boot. That is a finding before the boot.
func TestUnitNotEnabledIsMissingWhileActive(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("hop", "enabled") + unitRow("runtime", "enabled"))
	h.units["hop.service"] = fakeUnit{load: "loaded", active: "active", sub: "running", file: "disabled", result: "success"}
	h.units["runtime.service"] = fakeUnit{load: "loaded", active: "active", sub: "running", file: "enabled-runtime", result: "success"}
	rows := h.cycle()
	h.want(rows, "west/unit/hop", stateMissing, "active", "disabled", "will not come back after a boot")
	h.want(rows, "west/unit/runtime", stateMissing, "enabled-runtime")
}

// Step 90, 3, as amended on 2026-12-25: a unit started by hand waits only
// while it is cleanly inactive. One that failed was started and is missing.
// One that is not installed cannot be started, and systemd calls it inactive
// with result success too.
func TestManualUnitWaitsOnlyWhileCleanlyInactive(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("chat", "manual") + unitRow("llama", "manual") + unitRow("lab", "manual") + unitRow("ghost", "manual") + unitRow("killed", "manual"))
	h.units["chat.service"] = stopped
	h.units["llama.service"] = crashed
	h.units["lab.service"] = fakeUnit{load: "loaded", active: "active", sub: "exited", file: "disabled", result: "success"}
	h.units["killed.service"] = fakeUnit{load: "loaded", active: "inactive", sub: "dead", file: "disabled", result: "oom-kill"}
	rows := h.cycle()
	h.want(rows, "west/unit/chat", stateManual, "started by hand")
	h.want(rows, "west/unit/llama", stateMissing, "failed")
	h.want(rows, "west/unit/lab", statePresent) // disabled is how a manual unit is meant to be
	h.want(rows, "west/unit/ghost", stateMissing, "not installed")
	h.want(rows, "west/unit/killed", stateMissing, "oom-kill")
}

// Step 90, 4: the argv is exactly the one the plan names, and the names
// follow "--".
func TestSystemctlArgvIsExact(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("b", "enabled") + unitRow("a", "enabled"))
	h.cycle()
	want := []string{"show", "--no-pager", "--property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,NRestarts", "--", "a.service", "b.service"}
	if len(h.calls) != 1 || !slices.Equal(h.calls[0], want) {
		t.Errorf("systemctl was run as %q, want once as %q", h.calls, want)
	}
	// Whatever a cycle asks of systemd is one of the four fixed lists, word for
	// word, with only unit names after it.
	h = newHost(t)
	h.start(unitRow("a", "enabled") + unitRow("s", "enabled") + timerRow("t", "cadence: 15m"))
	h.units["a.service"] = running
	h.units["s.service"] = fakeUnit{load: "loaded", active: "active", sub: "active", file: "static", result: "success", wantedBy: "multi-user.target"}
	h.timer("t", t0-60)
	h.cycle()
	fixed := [][]string{unitArgv, timerArgv, serviceArgv, pulledArgv}
	if len(h.calls) != 4 {
		t.Errorf("%d calls for units, a static unit, a timer and its service, want 4: %q", len(h.calls), h.calls)
	}
	for _, call := range h.calls {
		i := slices.Index(call, "--")
		if i < 0 || !slices.ContainsFunc(fixed, func(f []string) bool { return slices.Equal(f, call[:i+1]) }) {
			t.Errorf("systemctl was run with an argv that is none of the four: %q", call)
		}
		for _, name := range call[i+1:] {
			if !unitName.MatchString(name) {
				t.Errorf("%q follows -- and is no unit name", name)
			}
		}
	}
	for _, argv := range fixed {
		if argv[0] != "show" || argv[1] != "--no-pager" || argv[len(argv)-1] != "--" || len(asked(argv)) == 0 {
			t.Errorf("argv %q does not begin with show --no-pager and end with --", argv)
		}
		for _, a := range argv[2 : len(argv)-1] {
			if !strings.HasPrefix(a, "--property=") && a != "--timestamp=unix" {
				t.Errorf("argv %q holds %q: a property list and the form of a time are all it may hold", argv, a)
			}
		}
		for _, a := range argv {
			for _, verb := range []string{"start", "stop", "restart", "reload", "kill", "enable", "disable", "mask", "edit", "set-property", "daemon-reload", "isolate", "reset-failed"} {
				if a == verb {
					t.Errorf("argv %q holds %s: the warden changes nothing", argv, verb)
				}
			}
		}
	}
}

// Step 90, 4: a unit name outside the pattern is refused when the registry
// loads, and again where a name becomes an argument.
func TestUnitNameOutsideThePatternIsRefused(t *testing.T) {
	for _, name := range []string{"--now.service", "a b.service", "a;reboot.service", "a/b.service", "$(x).service", "-x.timer"} {
		h := newHost(t)
		h.write("registry.yaml", testHead+row("unit", "x", "match: \""+name+"\"\nboot: enabled"), 0)
		h.write("sources.yaml", testSources, 0)
		if _, err := expectations.Load(h.path("registry.yaml"), expectations.Options{LogSources: h.path("sources.yaml")}); err == nil {
			t.Errorf("the registry took the unit name %q", name)
		}
		if unitName.MatchString(name) {
			t.Errorf("unitName takes %q", name)
		}
		it := item{row: expectations.Row{Kind: expectations.KindUnit, Match: name, Scope: "system"}}
		if err := route(&it, h.config()); err == nil || !strings.Contains(err.Error(), "not a unit name") {
			t.Errorf("route(%q): %v, want a refusal", name, err)
		}
		// And should one arrive at the call all the same, nothing is run.
		h.w = &warden{systemctl: h.systemctl}
		if _, why := h.w.show(context.Background(), unitArgv, []string{name}); why == "" || len(h.calls) != 0 {
			t.Errorf("show(%q) ran systemctl %d times and said %q", name, len(h.calls), why)
		}
	}
}

// Step 90, 5: systemctl not answering is unknown, not present; unknown for
// longer than the row's window is missing.
func TestSystemctlSilentIsUnknownThenMissing(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled"))
	h.units["app.service"] = running
	h.want(h.cycle(), "west/unit/app", statePresent)
	h.slow = true
	h.tick(time.Minute)
	h.calls = nil
	h.want(h.cycle(), "west/unit/app", stateUnknown, "systemctl did not answer in 10s")
	if len(h.calls) != 1 {
		t.Errorf("after a call that did not answer in time, systemctl was run %d times: a unit at a time would take ten seconds each", len(h.calls))
	}
	h.tick(5 * time.Minute) // the window of a unit row
	h.want(h.cycle(), "west/unit/app", stateUnknown)
	h.tick(time.Second)
	rows := h.cycle()
	h.want(rows, "west/unit/app", stateMissing, "could not be read for longer than 5m")
	if rows["west/unit/app"].Since != h.now.Unix() {
		t.Errorf("since %d, want the cycle that found it missing, %d", rows["west/unit/app"].Since, h.now.Unix())
	}
	h.slow = false
	h.tick(time.Minute)
	h.cycle()
	h.tick(time.Minute)
	h.want(h.cycle(), "west/unit/app", statePresent)
	// After it came back and stayed, the count is over: one silent look much
	// later is not known, and not missing at once.
	h.tick(time.Hour)
	h.slow = true
	h.want(h.cycle(), "west/unit/app", stateUnknown)
}

// An answer that is not what was asked for is not read around: no state is
// taken from it.
func TestSystemctlAnswerIsReadStrictly(t *testing.T) {
	good := "Id=app.service\nLoadState=loaded\nActiveState=active\nSubState=running\nUnitFileState=enabled\nResult=success\nNRestarts=0\n"
	props, app := asked(unitArgv), []string{"app.service"}
	if s, err := parseShow([]byte(good), app, props); err != nil || s[0].active != "active" {
		t.Fatalf("the good answer: %v %+v", err, s)
	}
	for name, out := range map[string]string{
		"a block too few":        good,
		"a block too many":       good + "\n" + good + "\n" + good,
		"an unknown property":    good + "ExecStart=/bin/true\n\n" + good,
		"a property twice":       good + "ActiveState=inactive\n\n" + good,
		"a state with a newline": strings.Replace(good, "active\n", "active\x1b[31m\n", 1) + "\n" + good,
		"a state in capitals":    strings.Replace(good, "=active", "=ACTIVE", 1) + "\n" + good,
		"no ActiveState":         strings.Replace(good, "ActiveState=active\n", "", 1) + "\n" + good,
		"an Id that is no unit":  strings.Replace(good, "Id=app.service", "Id=--force", 1) + "\n" + good,
		"a line with no equals":  good + "Warning\n\n" + good,
		"nothing":                "",
		"a timer property":       good + "LastTriggerUSec=@5\n\n" + good,
		"restarts below zero":    strings.Replace(good, "NRestarts=0", "NRestarts=-1", 1) + "\n" + good,
		"restarts in words":      strings.Replace(good, "NRestarts=0", "NRestarts=many", 1) + "\n" + good,
	} {
		if s, err := parseShow([]byte(out), []string{"app.service", "app.service"}, props); err == nil {
			t.Errorf("%s: read as %+v", name, s)
		}
	}
	timer := "Id=a.timer\nLoadState=loaded\nActiveState=active\nSubState=waiting\nUnitFileState=enabled\nUnit=a.service\nLastTriggerUSec=@1798168559\nResult=success\n"
	if s, err := parseShow([]byte(timer), []string{"a.timer"}, asked(timerArgv)); err != nil || s[0].trigger != 1798168559 || s[0].unit != "a.service" {
		t.Errorf("the timer's answer: %v %+v", err, s)
	}
	for name, out := range map[string]string{
		"a time in words":        strings.Replace(timer, "@1798168559", "Fri 2026-12-25 03:16:00 UTC", 1),
		"a unit that is no unit": strings.Replace(timer, "Unit=a.service", "Unit=--now", 1),
	} {
		if s, err := parseShow([]byte(out), []string{"a.timer"}, asked(timerArgv)); err == nil {
			t.Errorf("%s: read as %+v", name, s)
		}
	}
	// What pulls a unit in: only whether the lists are empty is taken.
	pulls := "Id=s.slice\nRequiredBy=a.service dev-disk-by\\x2duuid.device\nWantedBy=\nBoundBy=\nUpheldBy=\nTriggeredBy=\n"
	if s, err := parseShow([]byte(pulls), []string{"s.slice"}, asked(pulledArgv)); err != nil || !s[0].pulled {
		t.Errorf("what pulls a slice in: %v %+v", err, s)
	}
	if s, err := parseShow([]byte(strings.Replace(pulls, "RequiredBy=a.service dev-disk-by\\x2duuid.device", "RequiredBy=", 1)), []string{"s.slice"}, asked(pulledArgv)); err != nil || s[0].pulled {
		t.Errorf("a unit nothing pulls in: %v %+v", err, s)
	}
	if s, err := parseShow([]byte(strings.Replace(pulls, "a.service", "a.service\x1b[31m", 1)), []string{"s.slice"}, asked(pulledArgv)); err == nil {
		t.Errorf("a list with a control character: read as %+v", s)
	}

	h := newHost(t)
	h.start(unitRow("app", "enabled"))
	h.units["app.service"] = running
	h.garbled = "Id=app.service\nLoadState=loaded\nActiveState=active\nExtra=1\n"
	h.want(h.cycle(), "west/unit/app", stateUnknown, "could not be read")
}

// One name that systemd refuses fails the whole call. The others are asked
// one by one, so the refusal costs its own row only.
func TestOneRefusedNameDoesNotBlindTheOthers(t *testing.T) {
	h := newHost(t)
	h.start(unitRow("app", "enabled") + unitRow("odd", "enabled") + unitRow("down", "enabled"))
	h.units["app.service"], h.units["down.service"] = running, crashed
	fake := h.systemctl
	h.w.systemctl = func(ctx context.Context, argv []string) ([]byte, error) {
		if slices.Contains(argv, "odd.service") {
			h.calls = append(h.calls, argv)
			return nil, errors.New("exit status 1")
		}
		return fake(ctx, argv)
	}
	rows := h.cycle()
	h.want(rows, "west/unit/app", statePresent)
	h.want(rows, "west/unit/down", stateMissing)
	h.want(rows, "west/unit/odd", stateUnknown, "does not take its name")
	if len(h.calls) != 4 {
		t.Errorf("%d calls, want the one for all and one a unit", len(h.calls))
	}
}

// The real runner: bounded in time and in what it reads, and a failed exit
// is an error, never an empty answer.
func TestRealSystemctlIsBounded(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := realSystemctl(self, 30*time.Second)
	out, err := run(context.Background(), append(slices.Clone(unitArgv), "a.service", "b.service"))
	if err != nil {
		t.Fatalf("the plain call: %v", err)
	}
	if s, err := parseShow(out, []string{"a.service", "b.service"}, asked(unitArgv)); err != nil || s[1].active != "active" {
		t.Errorf("the plain call's answer: %v %+v", err, s)
	}
	// At the timeout the child is killed and waited for: when the call comes
	// back, no process of that name is left, alive or as a zombie.
	hang := fmt.Sprintf("hang-%d-%d.service", os.Getpid(), time.Now().UnixNano())
	start := time.Now()
	if _, err := realSystemctl(self, 2*time.Second)(context.Background(), append(slices.Clone(unitArgv), hang)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a systemctl that hangs: %v, want the deadline", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("a systemctl that hangs held the warden for %s", d)
	}
	if left := processesNamed(t, hang); len(left) != 0 {
		t.Errorf("the child of a call that timed out is still there: pids %v", left)
		for _, pid := range left {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	// The child gets one variable and nothing of the warden's own environment.
	t.Setenv("WARDEN_TEST_SECRET", "not for systemctl")
	if _, err := run(context.Background(), append(slices.Clone(unitArgv), "env.service")); err != nil {
		t.Errorf("systemctl was given more than LC_ALL=C: %v", err)
	}
	if _, err := realSystemctl(self, 20*time.Second)(context.Background(), append(slices.Clone(unitArgv), "big.service")); !errors.Is(err, errTooLarge) {
		t.Errorf("an answer without end: %v, want it refused as too large", err)
	}
	if out, err := run(context.Background(), append(slices.Clone(unitArgv), "refused.service")); err == nil {
		t.Errorf("a failed exit gave %q and no error", out)
	}
	if _, err := realSystemctl(self+".gone", time.Second)(context.Background(), unitArgv); err == nil {
		t.Error("a systemctl that is not there gave no error")
	}
}

func timerRow(name, rest string) string {
	return row("timer", name, "match: "+name+".timer\n"+rest)
}

func (h *host) timer(name string, trigger int64) {
	h.units[name+".timer"] = fakeUnit{load: "loaded", active: "active", sub: "waiting", file: "enabled", result: "success", unit: name + ".service", trigger: trigger}
	h.units[name+".service"] = fakeUnit{load: "loaded", active: "inactive", sub: "dead", file: "static", result: "success"}
}

// Step 90, 6: the timer not active or not enabled; its service's result not
// success; the last trigger older than the window.
func TestTimer(t *testing.T) {
	h := newHost(t)
	h.start(timerRow("ok", "cadence: 15m") + timerRow("off", "cadence: 15m") + timerRow("disabled", "cadence: 15m") +
		timerRow("failing", "cadence: 15m") + timerRow("old", "cadence: 15m") + timerRow("gone", "cadence: 15m") + timerRow("lost", "cadence: 15m"))
	for _, n := range []string{"ok", "off", "disabled", "failing", "lost"} {
		h.timer(n, t0-60)
	}
	h.timer("old", t0-31*60) // the window is twice the cadence
	u := h.units["off.timer"]
	u.active, u.sub = "inactive", "dead"
	h.units["off.timer"] = u
	u = h.units["disabled.timer"]
	u.file = "disabled"
	h.units["disabled.timer"] = u
	h.units["failing.service"] = fakeUnit{load: "loaded", active: "failed", sub: "failed", file: "static", result: "exit-code"}
	delete(h.units, "lost.service")
	rows := h.cycle()
	h.want(rows, "west/timer/ok", statePresent)
	h.want(rows, "west/timer/off", stateMissing, "the timer is inactive")
	h.want(rows, "west/timer/disabled", stateMissing, "will not fire after a boot")
	h.want(rows, "west/timer/failing", stateMissing, "its last run failed", "exit-code")
	h.want(rows, "west/timer/old", stateMissing, "no run for 31m", "30m")
	h.want(rows, "west/timer/gone", stateMissing, "not installed")
	h.want(rows, "west/timer/lost", stateMissing, "its service is not installed")
	// Two calls for timers: the timers with their own argv, then their services.
	if len(h.calls) != 2 || !slices.Equal(h.calls[0][:len(timerArgv)], timerArgv) || !slices.Equal(h.calls[1][:len(serviceArgv)], serviceArgv) {
		t.Errorf("calls: %q", h.calls)
	}
}

// Step 90, 6: inside the boot grace a timer that has not fired since the
// boot is not missing, however old its last run; after it, it is.
func TestTimerBootGrace(t *testing.T) {
	h := newHost(t)
	h.start(timerRow("often", "cadence: 15m"))
	h.timer("often", t0-60)
	h.want(h.cycle(), "west/timer/often", statePresent)
	h.tick(8 * time.Hour) // a night off
	h.boot, h.booted = "99999999-2222-3333-4444-555555555555", h.now.Unix()-5*60
	h.timer("often", 0) // systemd names no last run after a boot
	h.want(h.cycle(), "west/timer/often", statePresent, "inside the boot grace")
	h.tick(24 * time.Minute)
	h.want(h.cycle(), "west/timer/often", statePresent, "inside the boot grace")
	h.tick(time.Minute) // 30 minutes after the boot
	h.want(h.cycle(), "west/timer/often", stateMissing, "no run for 8h")
	// With no run on record at all, the count begins at the first look.
	h = newHost(t)
	h.start(timerRow("never", "cadence: 15m"))
	h.booted = t0 - 3600
	h.timer("never", 0)
	h.want(h.cycle(), "west/timer/never", stateUnknown, "never seen running") // not present: nobody has seen it run
	h.tick(30 * time.Minute)
	h.want(h.cycle(), "west/timer/never", stateUnknown, "never seen running")
	h.tick(time.Minute)
	h.want(h.cycle(), "west/timer/never", stateMissing, "never seen running", "no run for 31m")
}

// A timer with Persistent= off, on a host that is off every night: systemd
// forgets its last run at each boot. The warden keeps it, counts the hours
// up across boots and restarts, and ends the window by the wall clock.
func TestTimerHostUpAcrossBootsAndRestarts(t *testing.T) {
	h := newHost(t)
	rows := timerRow("night", "cadence: 1d\nmax_silence: 3d\nclock: host-up")
	h.start(rows)
	h.timer("night", t0-3600)
	h.want(h.cycle(), "west/timer/night", statePresent)
	if err := saveState(h.w.cfg.stateDir, "west", h.now.Unix(), h.w.records); err != nil {
		t.Fatal(err)
	}
	// Eight boots of ten hours up, fourteen off; the timer never fires again.
	up := time.Duration(0)
	for boot := 0; boot < 8; boot++ {
		h.tick(14 * time.Hour)
		h.boot, h.booted = strings.Replace(h.boot, "1", string(rune('a'+boot)), 1), h.now.Unix()
		h.timer("night", 0)
		// The warden starts anew with the boot: only the state file carries over.
		h.start(rows)
		h.w.restore()
		for i := 0; i < 10; i++ {
			h.tick(time.Hour)
			up += time.Hour
			o := h.cycle()["west/timer/night"]
			if err := saveState(h.w.cfg.stateDir, "west", h.now.Unix(), h.w.records); err != nil {
				t.Fatal(err)
			}
			if o.State == stateMissing {
				// One hour was up before the first look.
				if up < 71*time.Hour || up > 72*time.Hour {
					t.Errorf("missing after %s of host up since the first look, want three days less the hour before it", up)
				}
				if !strings.Contains(o.Reason, "of host up") {
					t.Errorf("reason %q", o.Reason)
				}
				return
			}
		}
	}
	t.Errorf("a timer that never fired again was not missing after %s of host up over eight boots", up)
}

// The hard end: a host that is up for an hour a day would hide a dead timer
// for months by hours alone.
func TestTimerHostUpHasAHardEndByTheWallClock(t *testing.T) {
	h := newHost(t)
	h.start(timerRow("night", "cadence: 1d\nmax_silence: 3d\nclock: host-up"))
	h.timer("night", t0-3600)
	h.want(h.cycle(), "west/timer/night", statePresent)
	h.tick(14*24*time.Hour + 2*time.Hour) // off for a fortnight: no hour of it counted
	h.boot, h.booted = "99999999-2222-3333-4444-555555555555", h.now.Unix()-45*60
	h.timer("night", 0)
	h.want(h.cycle(), "west/timer/night", stateMissing, "by the clock")
}

// processesNamed returns the processes of this host whose command line holds
// a word, a zombie among them (its entry stays until it is waited for).
func processesNamed(t *testing.T, word string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		cmdline, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		stat, _ := os.ReadFile("/proc/" + e.Name() + "/stat")
		// A zombie has no command line left; its parent is the fourth field of stat.
		if strings.Contains(string(cmdline), word) || (len(cmdline) == 0 && strings.Contains(string(stat), fmt.Sprintf(") Z %d ", os.Getpid()))) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// The cap on systemctl's answer bounds what is kept, not only the verdict.
func TestCappedKeepsNoMoreThanItsCap(t *testing.T) {
	c := &capped{max: 100}
	for range 1000 {
		if n, err := c.Write(make([]byte, 64)); n != 64 || err != nil {
			t.Fatalf("Write: %d %v", n, err)
		}
	}
	if c.buf.Len() != 100 || !c.over {
		t.Errorf("%d bytes kept of 64000 under a cap of 100, over %v", c.buf.Len(), c.over)
	}
	exact := &capped{max: 64}
	_, _ = exact.Write(make([]byte, 64))
	if exact.over || exact.buf.Len() != 64 {
		t.Errorf("an answer of exactly the cap: over %v, %d kept", exact.over, exact.buf.Len())
	}
}
